package studio

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"work-studio/internal/agentwire"
)

func agentTestTarget(address string) (string, error) {
	normalized, err := agentwire.NormalizeAddress(address)
	if err != nil {
		return "", err
	}
	endpoint, _ := url.Parse(normalized)
	return net.JoinHostPort(endpoint.Hostname(), deployPort(normalized)), nil
}

func (s *Studio) testSetupConnection(ctx context.Context, id string, report func(string)) error {
	node, err := s.updateNode(id)
	if err != nil {
		return err
	}
	target, err := agentTestTarget(node.Address)
	if err != nil {
		return err
	}
	if err := s.agents.waitAgentReady(ctx, id, target, report); err != nil {
		return err
	}
	report("已连接 " + target + "，正在验证 Agent 响应")
	if err := s.TestAgent(ctx, id); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A reconnect may have failed between readiness and the Ping.
		if ready, _, problem := s.agents.agentWaitState(id); !ready && problem != "" {
			reason, _ := agentConnectionIssue(problem)
			return fmt.Errorf("Agent %s %s", target, reason)
		}
		return fmt.Errorf("Agent %s 已建立连接，但未通过心跳测试，请检查服务日志和网络稳定性", target)
	}
	return nil
}

func (g *agentConnections) agentWaitState(id string) (ready, enabled bool, problem string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if link := g.links[id]; link != nil {
		session := g.sessions[id]
		return session != nil && session.ready, true, link.problem
	}
	return false, false, ""
}

// connect 已经在后台按 1s、2s、4s 退避重连。这里观察同一条连接，
// 给刚启动的服务两次重试机会，不重复拨号，也不让认证错误等满三轮测试。
func (g *agentConnections) waitAgentReady(ctx context.Context, id, target string, notify func(string)) error {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	deadline := time.Now().Add(5 * time.Second)
	notify("等待 Agent " + target + " 建立双向 TLS 连接")
	var last string
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ready, enabled, problem := g.agentWaitState(id)
		if ready {
			return nil
		}
		if !enabled {
			return errors.New("请启用节点并配置 Agent 地址和口令")
		}
		reason, retry := agentConnectionIssue(problem)
		if !retry || !time.Now().Before(deadline) {
			return fmt.Errorf("Agent %s %s", target, reason)
		}
		if problem != "" && last != reason {
			notify("Agent " + target + " 暂未就绪，等待服务启动并自动重试")
			last = reason
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// link.problem 可能包含 HTTP 头、远端返回的 WebSocket 关闭原因或本地路径。
// 仅按已知特征分类，不把原文拼进任务记录或进度事件。
func agentConnectionIssue(problem string) (reason string, retry bool) {
	text := strings.ToLower(problem)
	has := func(parts ...string) bool {
		for _, part := range parts {
			if strings.Contains(text, part) {
				return true
			}
		}
		return false
	}
	switch {
	case has("拒绝认证", "http 401", "http 403", "连接口令", "agent 口令"):
		return "认证失败，请核对客户端证书对应的节点 ID 和连接口令", false
	case has("节点 id 或协议版本无效"):
		return "节点 ID 或协议版本不匹配，请核对节点配置和 Agent 版本", false
	case has("客户端证书已过期"):
		return "客户端证书已过期，请通过 SSH 一键更新中的「仅登记本机证书」恢复原身份", false
	case has("尚未登记客户端证书"):
		return "本机尚未登记客户端证书，请通过 SSH 一键更新自动登记，或在编辑节点中复制客户端证书并更新 Agent 配置", false
	case has("未请求客户端证书", "first record does not look like a tls handshake", "http response to https"):
		return "未能建立双向 TLS 连接，请确认该端口运行的是支持双向 TLS 的 HTTPS Agent", false
	case has("客户端证书", "client certificate", "remote error: tls: bad certificate", "remote error: tls: unknown certificate authority", "certificate required"):
		return "客户端证书验证失败，请核对 Agent 的 controllerCertificates 与本机证书，必要时通过 SSH 重新登记", false
	case has("x509:", "verify certificate", "证书"):
		return "服务器证书验证失败，请核对证书绑定的主机名、有效期和信任配置", false
	case has("no such host", "name resolution", "host not found", "不知道这样的主机", "找不到主机"):
		return "主机名解析失败，请核对节点地址和本机 DNS 配置", false
	case has("connection refused", "actively refused", "积极拒绝", "拒绝连接", "errno 10061", "wsaeconnrefused"):
		return "连接被拒绝，请确认 Agent 已启动并在该地址和端口监听，检查端口映射及防火墙规则", true
	case has("network is unreachable", "no route to host", "unreachable network", "无法访问的网络"):
		return "网络不可达，请核对主机地址和本机到该网络的路由", false
	case text == "", has("timeout", "timed out", "deadline exceeded", "超时", "未能正确答复", "没有正确答复", "errno 10060", "wsaetimedout"):
		return "连接超时，端口可能未开放。请确认 Agent 正在监听，并检查网络、防火墙和安全组是否允许本机访问该 TCP 端口", text == ""
	case has("websocket 握手失败"):
		return "WebSocket 握手失败，请确认服务端口和反向代理的 WebSocket 转发配置", false
	default:
		return "连接在握手期间中断，请检查 Agent 启动日志、HTTPS 端口和双向 TLS 配置", true
	}
}
