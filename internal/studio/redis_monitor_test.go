package studio

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

// Minimal RESP fixture. Exercise the actual Go Redis client, including
// authenticated Agent forwarding, without requiring any external service.
func monitorRedisServer(t *testing.T, onInfo func()) DatabaseProfile {
	t.Helper()
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	go func() {
		for {
			conn, err := server.Accept()
			if err != nil {
				return
			}
			go serveRedisMonitor(conn, onInfo)
		}
	}()
	return DatabaseProfile{
		Name: "monitor", AgentID: agentruntime.LocalDatabaseID, Engine: "redis", DriverID: "redis@builtin",
		Host: "127.0.0.1", Port: server.Addr().(*net.TCPAddr).Port, Database: "0",
	}
}

func serveRedisMonitor(conn net.Conn, onInfo func()) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	for {
		var count int
		if _, err := fmt.Fscanf(reader, "*%d\r\n", &count); err != nil || count < 1 || count > 32 {
			return
		}
		var cmd string
		for i := range count {
			var size int
			if _, err := fmt.Fscanf(reader, "$%d\r\n", &size); err != nil || size < 0 || size > 1024 {
				return
			}
			data := make([]byte, size+2)
			if _, err := io.ReadFull(reader, data); err != nil {
				return
			}
			if i == 0 {
				cmd = strings.ToUpper(string(data[:size]))
			}
		}
		switch cmd {
		case "HELLO":
			io.WriteString(conn, "-ERR unknown command 'hello'\r\n")
		case "PING":
			io.WriteString(conn, "+PONG\r\n")
		case "INFO":
			if count == 1 && onInfo != nil {
				onInfo()
			}
			info := "redis_version:7.4\r\nused_memory:1024\r\nconnected_clients:3\r\ndb0:keys=5,expires=2\r\n"
			fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(info), info)
		default:
			io.WriteString(conn, "+OK\r\n")
		}
	}
}

func TestRedisMonitorStartsWithDesktop(t *testing.T) {
	probing, release := make(chan struct{}, 1), make(chan struct{})
	profile := monitorRedisServer(t, func() {
		select {
		case probing <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-t.Context().Done():
		}
	})
	root := t.TempDir()
	s, err := Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	profile, err = s.DatabaseSave(t.Context(), DatabaseSettings{Profile: profile})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	s, err = Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	select {
	case <-probing:
	case <-ctx.Done():
		t.Fatal("opening the desktop did not issue INFO")
	}
	if s.Busy() {
		t.Fatal("a background request prevented closing or updating")
	}
	close(release)
	waitAgent(t, ctx, func() bool {
		samples, err := readMetrics[RedisSample](s, "redis", redisMetricTarget(profile, agentruntime.LocalDatabaseID), 0, 1)
		return err == nil && len(samples) == 1 && samples[0].Nodes[0]["used_memory"] == "1024"
	})
	initial, err := s.RedisMonitorHistory(ctx, profile.ID, 2880, 0, false)
	if err != nil || len(initial.Samples) != 1 || initial.Problem != "" {
		t.Fatalf("unexpected initial history: %+v, %v", initial, err)
	}
	latest, err := s.RedisMonitorHistory(ctx, profile.ID, 5, initial.Samples[0].Time+1, true)
	if err != nil || len(latest.Samples) != 1 || latest.Problem != "" || latest.Samples[0].Nodes[0]["keys"] != "5" {
		t.Fatalf("manual refresh did not bypass the timer: %+v, %v", latest, err)
	}
	profile.Name = "renamed"
	if _, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: profile}); err != nil {
		t.Fatal(err)
	}
	history, err := s.RedisMonitorHistory(ctx, profile.ID, 5, 0, false)
	if err != nil || len(history.Samples) != 2 {
		t.Fatal("renaming lost the history", err)
	}
	profile.Database = "1"
	if _, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: profile}); err != nil {
		t.Fatal(err)
	}
	history, err = s.RedisMonitorHistory(ctx, profile.ID, 5, 0, false)
	if err != nil || len(history.Samples) != 0 {
		t.Fatal("history leaked into a different database", err)
	}
}

func TestRedisMonitorAgentPolicyAndSlots(t *testing.T) {
	profile := monitorRedisServer(t, nil)
	s, agentID, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, MaxSessions: 1,
		AllowedHosts: []string{fmt.Sprintf("%s:%d", profile.Host, profile.Port)}})
	profile.AgentID = agentID
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	profile, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	s.scanRedisProfiles()
	waitAgent(t, ctx, func() bool {
		history, err := s.RedisMonitorHistory(ctx, profile.ID, 5, 0, false)
		return err == nil && len(history.Samples) == 1 && history.Samples[0].Nodes[0]["used_memory"] == "1024"
	})
	user, err := s.DatabaseOpen(ctx, profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	connection := func() p.DBConnectionInfo {
		t.Helper()
		info, err := s.DatabaseRun(ctx, user.SessionID, p.DBRequest{Action: "connections"})
		if err != nil || len(info.Connections) != 1 {
			t.Fatalf("foreground connection missing: %+v, %v", info, err)
		}
		return info.Connections[0]
	}
	before := connection()
	history, err := s.RedisMonitorHistory(ctx, profile.ID, 5, 0, true)
	if err != nil || history.Problem != "" || len(history.Samples) != 2 {
		t.Fatalf("unable to use an idle workspace: %+v, %v", history, err)
	}
	other := profile
	other.ID, other.Database = "", "1"
	other, err = s.DatabaseSave(ctx, DatabaseSettings{Profile: other})
	if err != nil {
		t.Fatal(err)
	}
	history, err = s.RedisMonitorHistory(ctx, other.ID, 5, 0, true)
	if err != nil || !strings.Contains(history.Problem, "上限") || len(history.Samples) != 0 {
		t.Fatalf("expected the user's physical connection to take priority: %+v, %v", history, err)
	}
	if after := connection(); before.WorkerID != after.WorkerID || before.LastActive != after.LastActive {
		t.Fatalf("idle timeout or physical connection changed: %+v, %+v", before, after)
	}
	if err := s.DatabaseClose(ctx, user.SessionID); err != nil {
		t.Fatal(err)
	}
	history, err = s.RedisMonitorHistory(ctx, other.ID, 5, 0, true)
	if err != nil || history.Problem != "" || len(history.Samples) != 1 {
		t.Fatalf("manual refresh ignored after a failure: %+v, %v", history, err)
	}
	profile.Port = profile.Port%65535 + 1
	if _, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: profile}); err != nil {
		t.Fatal(err)
	}
	history, err = s.RedisMonitorHistory(ctx, profile.ID, 5, 0, true)
	if err != nil || !strings.Contains(history.Problem, "allowedHosts") || len(history.Samples) != 0 {
		t.Fatalf("Agent policy was not enforced: %+v, %v", history, err)
	}
}

func TestRedisMonitorWhitelistsCompleteMetrics(t *testing.T) {
	node, memory, private := "primary", "1024", "private"
	resp := p.DBResponse{Columns: []p.DBColumn{{Name: "node"}, {Name: "used_memory"}, {Name: "debug"}}, Rows: [][]*string{{&node, &memory, &private}}}
	sample, err := redisSample(resp)
	if err != nil || len(sample.Nodes) != 1 || len(sample.Nodes[0]) != 2 || sample.Nodes[0]["debug"] != "" {
		t.Fatal(sample, err)
	}
	resp.More = true
	if _, err := redisSample(resp); err == nil {
		t.Fatal("accepted a partial cluster snapshot")
	}
	resp.More, resp.Rows[0][1] = false, nil
	if _, err := redisSample(resp); err == nil {
		t.Fatal("accepted missing monitoring data")
	}
}

func TestRedisMonitorRefreshPromotesQueuedProbe(t *testing.T) {
	profile := monitorRedisServer(t, nil)
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	profile, err = s.DatabaseSave(t.Context(), DatabaseSettings{Profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	for range cap(s.redisMonitor.slots) {
		s.redisMonitor.slots <- struct{}{}
	}
	s.scanRedisProfiles()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	history, err := s.RedisMonitorHistory(ctx, profile.ID, 5, 0, true)
	if err != nil || len(history.Samples) != 1 || history.Problem != "" {
		t.Fatalf("manual refresh stuck behind regular probes: %+v, %v", history, err)
	}
}
