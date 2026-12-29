package studio

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestAgentTestTarget(t *testing.T) {
	for input, want := range map[string]string{
		"https://agent.example":        "agent.example:443",
		"https://agent.example:18765/": "agent.example:18765",
		"https://[2001:db8::2]:9443":   "[2001:db8::2]:9443",
	} {
		if got, err := agentTestTarget(input); err != nil || got != want {
			t.Fatalf("target %s = %q, %v", input, got, err)
		}
	}
	for _, address := range []string{"https://user:secret@example.org", "https://example.org/?secret"} {
		if target, err := agentTestTarget(address); target != "" || err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("invalid endpoint exposed")
		}
	}
}

func TestAgentConnectionIssue(t *testing.T) {
	for _, tc := range []struct {
		problem, want string
		retry         bool
	}{
		{"connect: connection refused", "连接被拒绝", true},
		{"connectex: No connection could be made because the target machine actively refused it.", "连接被拒绝", true},
		{"connectex: 由于目标计算机积极拒绝，无法连接。", "连接被拒绝", true},
		{"dial tcp: i/o timeout", "端口可能未开放", false},
		{"dial tcp 192.0.2.10:10061: i/o timeout", "端口可能未开放", false},
		{"dial tcp: lookup example: no such host", "解析失败", false},
		{"Agent 拒绝认证，请检查客户端证书对应的节点 ID 和连接口令", "认证失败", false},
		{"Agent 节点 ID 或协议版本无效", "协议版本", false},
		{"remote error: tls: bad certificate", "客户端证书", false},
		{"Agent 未请求客户端证书，请升级并配置双向 TLS", "双向 TLS", false},
		{"本机尚未登记客户端证书", "尚未登记客户端证书", false},
		{"tls: failed to verify certificate: x509: certificate signed by unknown authority", "服务器证书", false},
		{"Agent WebSocket 握手失败 (HTTP 404)", "WebSocket", false},
		{"read: unexpected EOF", "握手期间中断", true},
	} {
		got, retry := agentConnectionIssue(tc.problem + " secret")
		if !strings.Contains(got, tc.want) || strings.Contains(got, "secret") || retry != tc.retry {
			t.Errorf("diagnosis for %q: %q retry=%v", tc.problem, got, retry)
		}
	}
}

func TestWaitAgentReady(t *testing.T) {
	const id, target = "node", "agent.example:18765"
	for _, tc := range []struct {
		name, problem, want string
		after               time.Duration
	}{
		{"pending", "", "防火墙", 5 * time.Second},
		{"refused", "dial tcp: connection refused secret", "连接被拒绝", 5 * time.Second},
		{"authentication", "Agent 拒绝认证 secret", "认证失败", 0},
		{"untrusted", "x509: secret", "服务器证书", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := newAgentConnections(nil)
				defer g.cancel()
				g.links[id] = &agentLink{problem: tc.problem}
				start := time.Now()
				err := g.waitAgentReady(t.Context(), id, target, func(stage string) {
					if strings.Contains(stage, "secret") || !strings.Contains(stage, target) {
						t.Fatal("unsafe or ambiguous stage", stage)
					}
				})
				if err == nil || !strings.Contains(err.Error(), target) || !strings.Contains(err.Error(), tc.want) ||
					strings.Contains(err.Error(), "secret") || time.Since(start) != tc.after {
					t.Fatalf("after %s: %v", time.Since(start), err)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		g := newAgentConnections(nil)
		defer g.cancel()
		g.links[id] = &agentLink{problem: "connection refused"}
		time.AfterFunc(3*time.Second, func() {
			g.mu.Lock()
			g.sessions[id] = &agentSession{ready: true}
			g.mu.Unlock()
		})
		var stages []string
		err := g.waitAgentReady(t.Context(), id, target, func(stage string) { stages = append(stages, stage) })
		if err != nil || len(stages) != 2 || !strings.Contains(stages[1], "重试") {
			t.Fatalf("recovered: %v, %v", stages, err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		g := newAgentConnections(nil)
		defer g.cancel()
		g.links[id] = &agentLink{}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		if err := g.waitAgentReady(ctx, id, target, func(string) {}); !errors.Is(err, context.Canceled) {
			t.Fatal("unexpected cancellation error", err)
		}
	})
}
