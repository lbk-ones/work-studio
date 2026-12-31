package studio

import (
	"net"
	"strconv"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

// Run only against the explicitly provisioned Kiri fixture. Even the denied
// requests use harmless text. No producer or consumer is needed.
func TestDatabaseMQServer(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if cfg.Engine != "kafka" && cfg.Engine != "rocketmq" {
		t.Skip("requires a Kafka broker or a RocketMQ NameServer")
	}
	topic := cfg.Probe
	if topic == "" {
		topic = "ws_mq_test"
	}
	allowed := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	s, agent, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, MaxSessions: 4, AllowedHosts: []string{allowed}})
	for _, route := range []string{agentruntime.LocalDatabaseID, agent} {
		label := "wss"
		if route == agentruntime.LocalDatabaseID {
			label = "local"
		}
		t.Run(label, func(t *testing.T) {
			_, session := connectTestDatabase(t, s, route, cfg)
			if !session.ReadOnly {
				t.Fatal("middleware must be read-only even when the profile flag is absent")
			}
			run := func(sql, table, search string, offset, limit int) p.DBResponse {
				t.Helper()
				res, err := s.DatabaseRun(t.Context(), session.SessionID, p.DBRequest{Action: "nativeRead", SQL: sql, Table: table, Search: search, Offset: offset, Limit: limit})
				if err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
				if res.Truncated || res.Cursor != "" || len(res.Rows) > limit {
					t.Fatalf("%s: unexpected truncation or cursor", sql)
				}
				return res
			}
			if result := run("summary", "", "", 0, 1); len(result.Rows) != 1 || cellAt(result, 0, 0) != allowed {
				t.Fatal("configured node summary missing")
			}
			if result := run("brokers", "", "", 0, 1); len(result.Rows) != 1 || cellAt(result, 0, 0) == "" {
				t.Fatal("broker not found")
			}
			topics := run("topics", "", strings.ToUpper(topic), 0, 1)
			if cellAt(topics, 0, 0) != topic {
				t.Fatal("topic missing from metadata")
			}
			if result := run("topics", "", strings.ToUpper(topic), 1, 1); cellAt(result, 0, 0) == topic {
				t.Fatal("offset ignored")
			}
			detail := run("topic", topic, "", 0, 1)
			if len(detail.Rows) != 1 {
				t.Fatal("topic details missing")
			}
			if cfg.Engine == "kafka" {
				if cellAt(topics, 0, 1) != "3" || cellAt(detail, 0, 0) != "0" || !detail.More {
					t.Fatal("expected three partitions")
				}
				if next := run("topic", topic, "", 1, 2); next.More || cellAt(next, 0, 0) != "1" || cellAt(next, 1, 0) != "2" {
					t.Fatal("partition pagination failed")
				}
				if groups := run("groups", "", "", 0, 10); !strings.Contains(groups.Message, "Broker") {
					t.Fatal("group scope missing")
				}
			} else {
				if cellAt(detail, 0, 2) != "3" || cellAt(detail, 0, 3) != "3" {
					t.Fatal("expected three read/write queues")
				}
			}
			for _, req := range []p.DBRequest{
				{Action: "query", SQL: "summary"},
				{Action: "nativeRead", SQL: "summary; topics"},
				{Action: "nativeRead", SQL: "topic", Table: topic + "\n"},
			} {
				if _, err := s.DatabaseRun(t.Context(), session.SessionID, req); err == nil {
					t.Fatalf("invalid %s request accepted", req.Action)
				}
			}
			run("summary", "", "", 0, 1)
		})
	}
}
