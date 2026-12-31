package studio

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	errAssistantURL      = errors.New("请填写完整的 HTTPS 接口地址，以 /chat/completions 结尾，不能包含账号、参数或片段。本机回环地址可使用 HTTP")
	errAssistantNetwork  = errors.New("模型服务连接失败，请检查地址、网络和受信任的 TLS 证书")
	errAssistantResponse = errors.New("模型未返回完整的单条纯文本回复，请检查兼容接口和模型设置")
	errAssistantLarge    = errors.New("模型响应超过限制，请缩小任务后重试")
	assistantHostLabel   = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	assistantPath        = regexp.MustCompile(`^/[a-zA-Z0-9_./-]+$`)
)

// Require an explicit final URL. Never add a service default, infer a key,
// resolve a host during preview, or forward credentials to a redirect.
func assistantURL(raw string) (*url.URL, error) {
	if len(raw) > 1024 || strings.ContainsAny(raw, "?#%\\") || !assistantCleanText(raw) {
		return nil, errAssistantURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.RawPath != "" || u.String() != raw ||
		!assistantPath.MatchString(u.Path) || !strings.HasSuffix(u.Path, "/chat/completions") ||
		path.Clean(u.Path) != u.Path || assistantSensitive(u.Path) {
		return nil, errAssistantURL
	}
	host := u.Hostname()
	if host == "" || len(host) > 253 || strings.HasSuffix(u.Host, ":") || assistantSensitive(host) {
		return nil, errAssistantURL
	}
	if port := u.Port(); port != "" {
		parsed, err := strconv.ParseUint(port, 10, 16)
		if err != nil || parsed == 0 || strconv.FormatUint(parsed, 10) != port {
			return nil, errAssistantURL
		}
	}
	local := strings.EqualFold(host, "localhost")
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" || (!addr.IsLoopback() && !addr.IsGlobalUnicast()) {
			return nil, errAssistantURL
		}
		local = addr.IsLoopback()
	} else {
		if strings.HasPrefix(u.Host, "[") {
			return nil, errAssistantURL
		}
		for _, label := range strings.Split(host, ".") {
			if !assistantHostLabel.MatchString(label) {
				return nil, errAssistantURL
			}
		}
	}
	if u.Scheme != "https" && !(local && u.Scheme == "http") {
		return nil, errAssistantURL
	}
	return u, nil
}

// Loopback HTTP uses literal loopback addresses, even if a hosts file
// maps localhost elsewhere. For HTTPS, pin each validated DNS result for
// this one dial. The original host is still used for TLS verification.
func assistantDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errAssistantNetwork
	}
	dialCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var addresses []netip.Addr
	local := strings.EqualFold(host, "localhost")
	if local {
		addresses = []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.IPv6Loopback()}
	} else if literal, err := netip.ParseAddr(host); err == nil {
		addresses = []netip.Addr{literal}
		local = literal.IsLoopback()
	} else {
		addresses, err = net.DefaultResolver.LookupNetIP(dialCtx, "ip", host)
		if err != nil {
			return nil, errAssistantNetwork
		}
	}
	d := net.Dialer{KeepAlive: -1}
	for i, ip := range addresses {
		if i >= 8 || dialCtx.Err() != nil {
			break
		}
		if ip.Zone() != "" || local && !ip.IsLoopback() || !local && !ip.IsGlobalUnicast() {
			continue
		}
		conn, err := d.DialContext(dialCtx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, errAssistantNetwork
}

func (call assistantCall) complete() (string, error) {
	endpoint, err := assistantURL(call.settings.Endpoint)
	if err != nil {
		return "", errAssistantURL
	}
	req, err := http.NewRequestWithContext(call.ctx, http.MethodPost, endpoint.String(), bytes.NewReader(call.body))
	if err != nil {
		return "", errAssistantURL
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Work-Studio")
	if call.settings.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+call.settings.APIKey)
	}
	transport := &http.Transport{
		Proxy: nil, DialContext: assistantDial, DisableKeepAlives: true, DisableCompression: true,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 8 * time.Second, MaxResponseHeaderBytes: 32 << 10,
	}
	defer transport.CloseIdleConnections()
	client := http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		// Never relay URL, provider error bodies or request headers.
		if errors.Is(err, context.DeadlineExceeded) {
			return "", errAssistantTimeout
		}
		return "", errAssistantNetwork
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return "", errors.New("已拒绝重定向，请直接填写最终接口地址")
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return "", errors.New("模型服务拒绝授权，请核对密钥和模型访问权限")
	case res.StatusCode == http.StatusTooManyRequests:
		return "", errors.New("模型服务限流，请稍后重新预览并发送")
	case res.StatusCode != http.StatusOK:
		return "", errors.New("模型服务请求失败，请检查接口路径和模型设置")
	}
	kind, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" || res.Header.Get("Content-Encoding") != "" && res.Header.Get("Content-Encoding") != "identity" {
		return "", errAssistantResponse
	}
	if res.ContentLength > assistantReplyLimit {
		return "", errAssistantLarge
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, assistantReplyLimit+1))
	defer clear(raw)
	if err != nil {
		return "", errAssistantResponse
	}
	if len(raw) > assistantReplyLimit {
		return "", errAssistantLarge
	}
	return assistantReply(raw, call.settings.APIKey)
}

func assistantReply(raw []byte, key string) (string, error) {
	var result struct {
		Error   *json.RawMessage `json:"error"`
		Choices json.RawMessage  `json:"choices"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Error != nil {
		return "", errAssistantResponse
	}
	// Decode just one choice. A large array of tiny objects must not
	// allocate a separate full message structure for each element.
	var item struct {
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Role         string           `json:"role"`
			Content      string           `json:"content"`
			ToolCalls    *json.RawMessage `json:"tool_calls"`
			FunctionCall *json.RawMessage `json:"function_call"`
			Refusal      *string          `json:"refusal"`
		} `json:"message"`
	}
	choices := json.NewDecoder(bytes.NewReader(result.Choices))
	if start, err := choices.Token(); err != nil || start != json.Delim('[') || !choices.More() || choices.Decode(&item) != nil || choices.More() {
		return "", errAssistantResponse
	}
	msg := item.Message
	if item.FinishReason != "" && item.FinishReason != "stop" || msg.Role != "" && msg.Role != "assistant" ||
		msg.ToolCalls != nil && !bytes.Equal(*msg.ToolCalls, []byte("[]")) || msg.FunctionCall != nil || msg.Refusal != nil || strings.TrimSpace(msg.Content) == "" || !assistantCleanText(msg.Content) {
		return "", errAssistantResponse
	}
	if len(msg.Content) > assistantTextLimit {
		return "", errAssistantLarge
	}
	if key != "" && strings.Contains(msg.Content, key) || assistantSensitive(msg.Content) {
		return "", errAssistantResponse
	}
	return msg.Content, nil
}
