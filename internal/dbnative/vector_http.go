package dbnative

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"work-studio/internal/agentwire"
)

var (
	errVectorArgs   = errors.New("向量查询参数无效，当前仅支持集合、结构、浏览、详情和稠密向量检索")
	errVectorFormat = errors.New("向量服务返回格式异常，请检查服务版本、集合结构和读取权限")
	errVectorLimit  = errors.New("向量响应超出大小或条目上限，请缩小查询范围或减少每页条数")
	milvusName      = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]{0,254}$")
)

type vectorAdapter struct {
	transport                       *middlewareHTTP
	milvus                          bool
	database, secret, authorization string
}

func newQdrant(addr string, e agentwire.DatabaseEndpoint, cfg *tls.Config) (adapter, error) {
	if e.User != "" || e.Database != "" || !middlewareText(e.Password, 8192) || strings.TrimSpace(e.Password) != e.Password {
		return nil, errors.New("Qdrant 只接受密码栏中的 API Key，无需用户名或数据库名")
	}
	t, err := newMiddlewareHTTP(addr, cfg)
	if err != nil {
		return nil, errors.New("Qdrant 地址无效")
	}
	return &vectorAdapter{transport: t, secret: e.Password}, nil
}
func newMilvus(addr string, e agentwire.DatabaseEndpoint, cfg *tls.Config) (adapter, error) {
	if e.Database == "" {
		e.Database = "default"
	}
	if !milvusName.MatchString(e.Database) {
		return nil, errors.New("Milvus 数据库名称无效")
	}
	if (e.User == "") != (e.Password == "") || strings.Contains(e.User, ":") || !middlewareText(e.User, 256) || !middlewareText(e.Password, 8192) {
		return nil, errors.New("Milvus 需要同时填写用户名和密码，或同时留空")
	}
	t, err := newMiddlewareHTTP(addr, cfg)
	if err != nil {
		return nil, errors.New("Milvus 地址无效")
	}
	v := &vectorAdapter{transport: t, milvus: true, database: e.Database, secret: e.Password}
	if e.User != "" {
		v.authorization = "Bearer " + e.User + ":" + e.Password
	}
	return v, nil
}
func (v *vectorAdapter) close() { v.transport.close() }

// Both protocols use POST for searches. The API path and operation are set
// by the adapter. Never forward raw URLs, remote errors, or arbitrary bodies.
func (v *vectorAdapter) call(ctx context.Context, path string, args map[string]any, result any) error {
	var body io.Reader
	method := http.MethodGet
	if args != nil {
		if v.milvus {
			args["dbName"] = v.database
		}
		raw, err := json.Marshal(args)
		if err != nil || len(raw) > 1<<20 {
			return errVectorArgs
		}
		body = bytes.NewReader(raw)
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, v.transport.base+path, body)
	if err != nil {
		return errVectorArgs
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if v.milvus {
		req.Header.Set("Accept-Type-Allow-Int64", "true")
		if v.authorization != "" {
			req.Header.Set("Authorization", v.authorization)
		}
	} else if v.secret != "" {
		req.Header.Set("api-key", v.secret)
	}
	resp, err := v.transport.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New("向量服务请求超时")
		}
		return errors.New("无法连接向量服务，请检查地址、REST 端口和 TLS 证书")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return errors.New("向量服务拒绝访问，请检查凭据和读取权限")
	case resp.StatusCode == http.StatusNotFound:
		return errors.New("向量接口、集合或记录不存在，请检查 REST API 版本")
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return errors.New("向量服务不允许跳转，请直接填写目标地址")
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return fmt.Errorf("向量请求失败（HTTP %d），请检查集合、过滤条件和向量参数", resp.StatusCode)
	case resp.ContentLength > middlewareBodyLimit:
		return errVectorLimit
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, middlewareBodyLimit+1))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.New("读取向量服务响应中断或超时")
	}
	if len(raw) > middlewareBodyLimit {
		return errVectorLimit
	}
	if !boundedHTTPJSON(raw, 32, 120000) {
		return errVectorLimit
	}
	var envelope struct {
		Status json.RawMessage
		Result json.RawMessage
		Code   *int
		Data   json.RawMessage
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return errVectorFormat
	}
	payload := envelope.Result
	if v.milvus {
		if envelope.Code == nil {
			return errVectorFormat
		}
		if *envelope.Code != 0 {
			return fmt.Errorf("Milvus 查询失败（%d），请检查权限、集合加载状态和查询条件", *envelope.Code)
		}
		payload = envelope.Data
	} else if string(envelope.Status) != `"ok"` {
		return errVectorFormat
	}
	if len(payload) == 0 || bytes.Equal(payload, []byte("null")) {
		return errVectorFormat
	}
	if err = json.Unmarshal(payload, result); err != nil {
		if errors.Is(err, errMiddlewareLimit) {
			return errVectorLimit
		}
		return errVectorFormat
	}
	return ctx.Err()
}
