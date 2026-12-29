package studio

import (
	"strings"
	"testing"
	"time"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

func TestRefreshAgentMetrics(t *testing.T) {
	s, online, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{})
	offline := p.ID()
	if _, err := s.AddAgent(AgentNodeRequest{
		ID: offline, Name: "offline", MaxConcurrency: 1, Address: "https://127.0.0.1:1",
		Password: s.GenerateAgentPassword(), Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if failures, err := s.RefreshAgentMetrics(offline); err != nil || !strings.Contains(failures[offline], "离线") {
		t.Fatalf("missing offline error: %v, %v", failures, err)
	}
	for _, target := range []string{online, ""} {
		since := time.Now().UnixMilli()
		if failures, err := s.RefreshAgentMetrics(target); err != nil || len(failures) != 0 {
			t.Fatalf("unexpected refresh error: %v, %v", failures, err)
		}
		points, err := s.AgentMonitorHistory(online, since)
		if err != nil || len(points) == 0 || points[len(points)-1].At < since {
			t.Fatalf("returned before sample was saved: %+v, %v", points, err)
		}
	}
	if err := s.TestAgent(t.Context(), online); err != nil {
		t.Fatalf("connection test after refresh: %v", err)
	}
}

func TestRefreshLegacyAgent(t *testing.T) {
	g := newAgentConnections(&Studio{})
	defer g.close()
	id := p.ID()
	req := &metricRefresh{id: p.ID(), done: make(chan struct{})}
	session := &agentSession{refresh: req}
	g.sessions[id] = session
	pong := func(correlation string) {
		t.Helper()
		msg, err := p.Message(p.Pong, correlation, struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		if err := g.handle(t.Context(), id, session, msg); err != nil {
			t.Fatal(err)
		}
	}
	pong(p.ID())
	select {
	case <-req.done:
		t.Fatal("unrelated pong completed the refresh")
	default:
	}
	pong(req.id)
	select {
	case <-req.done:
		if req.err == nil || !strings.Contains(req.err.Error(), "升级") || session.refresh != nil {
			t.Fatalf("legacy response not handled: %+v", req)
		}
	default:
		t.Fatal("legacy response did not complete the refresh")
	}
}
