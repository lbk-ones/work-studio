package studio

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

// This fixture must point to an isolated Nacos 3 or RabbitMQ management
// endpoint. It only reads pre-seeded objects. Both transports must support
// paging, detail queries and explicit rejection of arbitrary commands.
func TestDatabaseHTTPMiddlewareServer(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if cfg.Engine != "nacos" && cfg.Engine != "rabbitmq" || cfg.Probe != "" {
		t.Skip("requires a seeded disposable Nacos or RabbitMQ instance")
	}
	cfg.ReadOnly = true
	for _, route := range []string{"local", "agent"} {
		t.Run(route, func(t *testing.T) {
			var s *Studio
			id := agentruntime.LocalDatabaseID
			if route == "local" {
				var err error
				s, err = Open(t.TempDir(), nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(s.Close)
			} else {
				s, id, _ = databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, MaxSessions: 4})
			}
			_, conn := connectTestDatabase(t, s, id, cfg)
			if !conn.ReadOnly || conn.InTransaction || conn.Product == "" || conn.Version == "" {
				t.Fatal("expected a verified read-only management session")
			}
			read := func(q p.DBRequest) p.DBResponse {
				t.Helper()
				q.Action, q.OperationID, q.Timeout = "nativeRead", p.ID(), 8
				if q.Limit == 0 {
					q.Limit = 20
				}
				res, err := s.DatabaseRun(t.Context(), conn.SessionID, q)
				if err != nil {
					t.Fatalf("%s: %v", q.SQL, err)
				}
				if res.Cursor != "" || res.InTransaction || !res.ReadOnly || len(res.Columns) < 2 || len(res.Rows) == 0 || len(res.Rows) > q.Limit {
					t.Fatalf("%s: %d rows, %d fields, more=%t, missing or invalid result", q.SQL, len(res.Rows), len(res.Columns), res.More)
				}
				encoded, _ := json.Marshal(res)
				if cfg.Password != "" && strings.Contains(string(encoded), cfg.Password) {
					t.Fatal("credential appeared in response")
				}
				for _, row := range res.Rows {
					if len(row) != len(res.Columns) || row[0] == nil || *row[0] == "" {
						t.Fatalf("%s: invalid row", q.SQL)
					}
				}
				t.Logf("%s: %d rows, %d fields, more=%t, %dms", q.SQL, len(res.Rows), len(res.Columns), res.More, res.ElapsedMS)
				return res
			}
			noMatches := func(q p.DBRequest) {
				t.Helper()
				q.Action, q.OperationID, q.Timeout, q.Limit = "nativeRead", p.ID(), 8, 5
				res, err := s.DatabaseRun(t.Context(), conn.SessionID, q)
				if err != nil || len(res.Rows) != 0 || res.More || res.Cursor != "" || len(res.Columns) == 0 {
					t.Fatalf("%s: expected empty filtered page, got %d rows, more=%t, %v", q.SQL, len(res.Rows), res.More, err)
				}
			}
			partial := func(name string) string {
				chars := []rune(name)
				if len(chars) <= 2 {
					return name
				}
				return string(chars[1 : len(chars)-1])
			}
			summary := read(p.DBRequest{SQL: "summary"})
			if cfg.Engine == "nacos" {
				if summary.Rows[0][2] == nil || summary.Rows[0][3] == nil {
					t.Fatal("missing Nacos counts")
				}
				configs := read(p.DBRequest{SQL: "configs", Schema: "DEFAULT_GROUP", Limit: 1})
				services := read(p.DBRequest{SQL: "services", Schema: "DEFAULT_GROUP", Limit: 1})
				for _, pair := range []struct {
					kind  string
					first []*string
				}{{"configs", configs.Rows[0]}, {"services", services.Rows[0]}} {
					name := *pair.first[0]
					filtered := read(p.DBRequest{SQL: pair.kind, Schema: *pair.first[1], Search: partial(name)})
					if !slices.ContainsFunc(filtered.Rows, func(r []*string) bool { return *r[0] == name }) {
						t.Fatalf("missing substring %s result", pair.kind)
					}
					noMatches(p.DBRequest{SQL: pair.kind, Search: "ws_missing_" + p.ID()})
					noMatches(p.DBRequest{SQL: pair.kind, Schema: "WS_MISSING_" + p.ID()})
				}
				instances := read(p.DBRequest{SQL: "instances", Schema: *services.Rows[0][1], Table: *services.Rows[0][0]})
				if instances.Rows[0][1] == nil || instances.Rows[0][3] == nil {
					t.Fatal("missing Nacos instance status")
				}
				noMatches(p.DBRequest{SQL: "instances", Schema: *services.Rows[0][1], Table: *services.Rows[0][0], Search: "__missing__"})
			} else {
				queues := read(p.DBRequest{SQL: "queues", Limit: 1})
				name := *queues.Rows[0][0]
				read(p.DBRequest{SQL: "queues", Search: partial(name)})
				noMatches(p.DBRequest{SQL: "queues", Search: "ws_missing_" + p.ID()})
				noMatches(p.DBRequest{SQL: "exchanges", Search: "ws_missing_" + p.ID()})
				noMatches(p.DBRequest{SQL: "nodes", Search: "ws_missing_" + p.ID()})
				detail := read(p.DBRequest{SQL: "queue", Table: name})
				if *detail.Rows[0][0] != name {
					t.Fatal("queue mismatch")
				}
				first := read(p.DBRequest{SQL: "exchanges", Limit: 1})
				next := read(p.DBRequest{SQL: "exchanges", Offset: 1, Limit: 1})
				if !first.More || *first.Rows[0][0] == *next.Rows[0][0] {
					t.Fatal("RabbitMQ server pagination failed")
				}
				read(p.DBRequest{SQL: "nodes"})
			}
			for _, bad := range []p.DBRequest{
				{Action: "nativeRead", SQL: "/api/overview"},
				{Action: "query", SQL: "summary"},
				{Action: "nativeRead", SQL: "summary", Catalog: "elsewhere"},
				{Action: "nativeRead", SQL: "summary", Table: "unexpected"},
			} {
				if _, err := s.DatabaseRun(t.Context(), conn.SessionID, bad); err == nil {
					t.Fatal("unsupported middleware command was accepted")
				}
			}
		})
	}
}
