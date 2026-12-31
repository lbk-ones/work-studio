package dbnative

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	p "work-studio/pkg/agentprotocol"
)

const (
	middlewareBodyLimit = 2 << 20
	middlewarePageLimit = 100
	middlewareItemLimit = 4096
)

var (
	errMiddlewareFormat = errors.New("管理接口返回格式不匹配，请确认服务类型和版本")
	errMiddlewareLimit  = errors.New("管理接口结果超过上限，请缩小范围或减少每页条数")
	errMiddlewareDenied = errors.New("管理接口拒绝访问，请检查认证信息及读取权限")
	errMiddlewareArgs   = errors.New("不支持的中间件查询或参数")
)

// No proxy discovery, redirects, cookies or user-supplied request URLs.
// Transport and decoding errors are never wrapped: they may contain headers,
// request URLs, arbitrary server messages, credentials or configuration data.
type middlewareHTTP struct {
	base                   string
	client                 *http.Client
	basic, token, password string
}

func newMiddlewareHTTP(addr string, cfg *tls.Config) (*middlewareHTTP, error) {
	host, port, err := net.SplitHostPort(addr)
	n, parse := strconv.Atoi(port)
	if err != nil || parse != nil || n < 1 || n > 65535 || host == "" || strings.ContainsAny(host, "/\\?#@%\r\n\t ") {
		return nil, errMiddlewareArgs
	}
	scheme := "http"
	if cfg != nil {
		scheme = "https"
	}
	transport := &http.Transport{
		DialContext:     (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig: cfg, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 8 * time.Second,
		MaxResponseHeaderBytes: 32 << 10, IdleConnTimeout: 30 * time.Second, MaxIdleConns: 1, MaxConnsPerHost: 1,
	}
	return &middlewareHTTP{base: scheme + "://" + net.JoinHostPort(host, port), client: &http.Client{
		Transport: transport, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (h *middlewareHTTP) close() { h.client.CloseIdleConnections() }

// Login is the sole allowed POST. Credentials are form-encoded in its body.
// All other paths originate in adapter code and are GET requests only.
func (h *middlewareHTTP) read(ctx context.Context, path string, values url.Values, target any) error {
	method := http.MethodGet
	var body io.Reader
	if path == "/nacos/v3/auth/user/login" {
		method = http.MethodPost
		body = strings.NewReader(values.Encode())
	} else if len(values) > 0 {
		path += "?" + values.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, body)
	if err != nil {
		return errMiddlewareArgs
	}
	req.Header.Set("Accept", "application/json")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else if h.basic != "" {
		req.Header.Set("Authorization", "Basic "+h.basic)
	} else if h.token != "" {
		req.Header.Set("accessToken", h.token)
	}
	res, err := h.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New("请求管理接口超时")
		}
		return errors.New("无法连接管理接口，请检查网络、端口、TLS 和证书")
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == 401 || res.StatusCode == 403:
		return errMiddlewareDenied
	case res.StatusCode == 404:
		return errors.New("管理接口或目标对象不存在，请检查版本、端口和范围")
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return errors.New("管理接口要求跳转，请直接填写目标服务地址")
	case res.StatusCode < 200 || res.StatusCode >= 300:
		return fmt.Errorf("管理接口请求失败，HTTP %d", res.StatusCode)
	case res.ContentLength > middlewareBodyLimit:
		return errMiddlewareLimit
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, middlewareBodyLimit+1))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.New("管理接口响应中断或超时")
	}
	if len(raw) > middlewareBodyLimit {
		return errMiddlewareLimit
	}
	if err = json.Unmarshal(raw, target); err != nil {
		if errors.Is(err, errMiddlewareLimit) {
			return errMiddlewareLimit
		}
		return errMiddlewareFormat
	}
	return ctx.Err()
}

func middlewareText(value string, limit int) bool {
	return len(value) <= limit && utf8.ValidString(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}

func middlewareQuery(q p.DBRequest) (p.DBRequest, error) {
	if q.Action != "validate" && q.Action != "nativeRead" || q.Catalog != "" || q.ObjectType != "" || q.OwnerTable != "" ||
		q.SpecificName != "" || q.Cursor != "" || q.ExpectTransaction || q.ExplainJSON ||
		len(q.Params)+len(q.ParamTypes)+len(q.Edits)+len(q.Batch) != 0 ||
		q.Offset < 0 || q.Offset > 1000000 || q.Limit < 0 ||
		!middlewareText(q.Table, 512) || !middlewareText(q.Schema, 256) || !middlewareText(q.Search, 255) {
		return q, errMiddlewareArgs
	}
	if q.Action == "validate" && (q.SQL != "" || q.Table != "" || q.Schema != "" || q.Search != "" || q.Offset != 0) {
		return q, errMiddlewareArgs
	}
	if q.Limit == 0 {
		q.Limit = middlewarePageLimit
	}
	q.Limit = min(q.Limit, middlewarePageLimit)
	return q, nil
}

func (h *middlewareHTTP) safe(value string) string {
	if !middlewareText(value, 1024) {
		return "（已省略）"
	}
	for _, secret := range []string{h.password, h.token, h.basic} {
		if secret != "" && (value == secret || len(secret) >= 4 && strings.Contains(value, secret)) {
			return "（已隐藏）"
		}
	}
	return value
}

func (h *middlewareHTTP) result(columns []string, rows [][]any, more bool) p.DBResponse {
	for _, row := range rows {
		for i, v := range row {
			switch x := v.(type) {
			case string:
				row[i] = h.safe(x)
			case middlewareScalar:
				if x == "" {
					row[i] = nil
				} else {
					row[i] = h.safe(string(x))
				}
			}
		}
	}
	res := table(columns, rows)
	res.More = more
	return res
}

// Some management APIs encode counters as either numbers or strings. Only
// accept scalar values for selected columns. Never stringify nested metadata.
type middlewareScalar string

func (v *middlewareScalar) UnmarshalJSON(data []byte) error {
	if len(data) == 0 || data[0] == '{' || data[0] == '[' {
		return errMiddlewareFormat
	}
	if data[0] == '"' {
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		*v = middlewareScalar(value)
	} else if !bytes.Equal(data, []byte("null")) {
		*v = middlewareScalar(data)
	}
	return nil
}

// Bound element count independently of the byte limit. A small JSON array of
// empty objects must not cause unbounded allocation of wide result structs.
type middlewareItems[T any] []T

func (rows *middlewareItems[T]) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('[') {
		return errMiddlewareFormat
	}
	out := make([]T, 0)
	for decoder.More() {
		if len(out) >= middlewareItemLimit {
			return errMiddlewareLimit
		}
		var item T
		if err := decoder.Decode(&item); err != nil {
			return err
		}
		out = append(out, item)
	}
	if _, err = decoder.Token(); err != nil {
		return err
	}
	*rows = out
	return nil
}

// The desktop uses arbitrary zero-based offsets. Both servers use one-based
// page numbers, so an unaligned request may straddle two server pages.
type middlewareFetch func(page, size int) ([][]any, int, error)

func (h *middlewareHTTP) paged(q p.DBRequest, columns []string, fetch middlewareFetch) (p.DBResponse, error) {
	page, skip := q.Offset/q.Limit+1, q.Offset%q.Limit
	rows := make([][]any, 0, q.Limit)
	total := 0
	for n := 0; n < 2; n++ {
		batch, count, err := fetch(page+n, q.Limit)
		if err != nil {
			return p.DBResponse{}, err
		}
		if count < 0 || len(batch) > q.Limit {
			return p.DBResponse{}, errMiddlewareFormat
		}
		total = count
		take := min(len(batch)-skip, q.Limit-len(rows))
		if take > 0 {
			rows = append(rows, batch[skip:skip+take]...)
		}
		if len(batch) < q.Limit || len(rows) == q.Limit || q.Offset+len(rows) >= total {
			break
		}
		skip = 0
	}
	return h.result(columns, rows, len(rows) > 0 && q.Offset+len(rows) < total), nil
}

func (h *middlewareHTTP) filtered(q p.DBRequest, columns []string, rows [][]any) p.DBResponse {
	search := strings.ToLower(q.Search)
	filtered := make([][]any, 0, q.Limit)
	for _, row := range rows {
		key, _ := row[0].(string)
		if !strings.Contains(strings.ToLower(key), search) {
			continue
		}
		if q.Offset > 0 {
			q.Offset--
			continue
		}
		if len(filtered) >= q.Limit {
			return h.result(columns, filtered, true)
		}
		filtered = append(filtered, row)
	}
	return h.result(columns, filtered, false)
}

// Check nesting and aggregate entries before any map/slice expansion. JSON
// syntax is validated separately by encoding/json.
func boundedHTTPJSON(raw []byte, maxDepth, maxParts int) bool {
	if !utf8.Valid(raw) {
		return false
	}
	depth, parts := 0, 0
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			for i++; i < len(raw); i++ {
				if raw[i] == '\\' {
					i++
					continue
				}
				if raw[i] == '"' {
					break
				}
			}
		case '{', '[':
			depth++
			parts++
		case '}', ']':
			depth--
		case ',':
			parts++
		}
		if depth > maxDepth || parts > maxParts {
			return false
		}
	}
	return true
}
