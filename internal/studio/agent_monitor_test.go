package studio

import (
	"testing"
	"time"

	p "work-studio/pkg/agentprotocol"
)

func TestAgentMonitorHistory(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := p.ID()
	now := time.Now().Truncate(time.Minute)
	old := now.Add(-47 * time.Hour)
	for _, at := range []time.Time{now.Add(-49 * time.Hour), old, old.Add(time.Second), now} {
		sample := AgentSample{At: at.UnixMilli(), Health: p.Health{
			Resources: p.Resources{CPUCount: 8}, RunningTasks: 2, MaxConcurrency: 3,
			Host: &p.HostMetrics{Processes: 42, Network: &p.Throughput{Out: 551}, Interfaces: []p.NetworkInterface{{Name: "eth0", Drops: 3}}},
		}}
		if err := s.appendMetric(hostMetricKind, id, sample.At, sample); err != nil {
			s.Close()
			t.Fatal(err)
		}
	}
	if err := s.appendMetric("other", id, now.UnixMilli(), "not a host"); err != nil {
		s.Close()
		t.Fatal(err)
	}
	points, err := s.AgentMonitorHistory(id, 0)
	if err != nil || len(points) != 3 || points[0].At != old.UnixMilli() || points[2].At != now.UnixMilli() {
		s.Close()
		t.Fatalf("retention or ordering failed: %v %v", points, err)
	}
	s.Close()
	s, err = Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	points, err = s.AgentMonitorHistory(id, old.UnixMilli()+1)
	if err != nil || len(points) != 2 || points[0].RunningTasks != 2 || points[0].Host.Network.Out != 551 || points[0].Host.Interfaces[0].Drops != 3 {
		t.Fatalf("missing metrics after reopen: %v %v", points, err)
	}
	if got, err := s.AgentMonitorHistory(p.ID(), 0); err != nil || len(got) != 0 {
		t.Fatalf("invalid target isolation: %v %v", got, err)
	}
	if got, err := readMetrics[AgentSample](s, hostMetricKind, id, 0, 1); err != nil || len(got) != 1 || got[0].At != now.UnixMilli() {
		t.Fatalf("missing latest sample: %v %v", got, err)
	}
	if got, err := readMetricBuckets[AgentSample](s, hostMetricKind, id, 0, time.Minute.Milliseconds()); err != nil || len(got) != 2 || got[0].At != old.Add(time.Second).UnixMilli() || got[1].At != now.UnixMilli() {
		t.Fatalf("invalid buckets: %v %v", got, err)
	}
	if err := s.pruneMetrics(t.Context(), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if count, err := s.db.Model("metric_sample").Count(); err != nil || count != 4 {
		t.Fatalf("removed nonexpired samples: %d, %v", count, err)
	}
	if err := s.pruneMetrics(t.Context(), now.Add(49*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if count, err := s.db.Model("metric_sample").Count(); err != nil || count != 0 {
		t.Fatalf("failed to expire samples: %d, %v", count, err)
	}
}

func TestMonitorHeartbeat(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	node, err := s.AddAgent(AgentNodeRequest{ID: p.ID(), Name: "monitor", MaxConcurrency: 2, Enabled: true,
		Address: "https://127.0.0.1:1", Password: s.GenerateAgentPassword()})
	if err != nil {
		t.Fatal(err)
	}
	g := s.agents
	session := &agentSession{ready: true}
	g.mu.Lock()
	g.sessions[node.ID] = session
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.sessions, node.ID)
		g.mu.Unlock()
	}()
	send := func(kind string, payload any) {
		t.Helper()
		msg, err := p.Message(kind, "", payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := g.handle(t.Context(), node.ID, session, msg); err != nil {
			t.Fatal(err)
		}
	}
	res := p.Resources{CPUCount: 4, MemoryTotal: 1024, DiskTotal: 4096}
	send(p.Heartbeat, p.Health{Resources: res, Host: &p.HostMetrics{DiskIO: &p.Throughput{In: 24}, Processes: 12}})
	send(p.ToolReport, p.Capabilities{Resources: res})
	nodes, err := s.Agents()
	if err != nil || len(nodes) != 1 || nodes[0].Health.Host == nil || nodes[0].Health.Host.Processes != 12 {
		t.Fatalf("missing snapshot: %+v, %v", nodes, err)
	}
	if points, err := s.AgentMonitorHistory(node.ID, 0); err != nil || len(points) != 1 || points[0].Host.DiskIO.In != 24 || points[0].At != nodes[0].MetricAt {
		t.Fatalf("expected exactly one heartbeat: %+v", points)
	}
	send(p.Heartbeat, p.Health{Resources: res})
	nodes, err = s.Agents()
	if err != nil || nodes[0].Health.Host != nil {
		t.Fatalf("stale snapshot: %+v, %v", nodes, err)
	}
}
