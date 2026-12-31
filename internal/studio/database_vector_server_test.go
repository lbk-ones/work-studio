package studio

import (
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

// The Kiri fixture owns all setup. This suite neither creates nor loads
// collections, indexes or points and never prints vectors or payloads.
func TestDatabaseVectorServer(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if cfg.Engine != "qdrant" && cfg.Engine != "milvus" {
		t.Skip("requires a Qdrant or Milvus test collection")
	}
	collection := cfg.Probe
	if collection == "" {
		collection = "ws_documents"
	}
	allowed := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	s, node, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, MaxSessions: 4, AllowedHosts: []string{allowed}})
	for _, route := range []string{agentruntime.LocalDatabaseID, node} {
		label := "wss"
		if route == agentruntime.LocalDatabaseID {
			label = "local"
		}
		t.Run(label, func(t *testing.T) {
			_, session := connectTestDatabase(t, s, route, cfg)
			if !session.ReadOnly {
				t.Fatal("vector session must always be read-only")
			}
			run := func(op string, args map[string]any, offset, limit int) p.DBResponse {
				t.Helper()
				q := p.DBRequest{Action: "nativeRead", SQL: op, Table: collection, Offset: offset, Limit: limit}
				if op == "collections" {
					q.Table = ""
					q.Search = strings.ToUpper(collection)
				}
				if args != nil {
					data, err := json.Marshal(args)
					if err != nil {
						t.Fatal(err)
					}
					text := string(data)
					q.Params = []*string{&text}
				}
				r, err := s.DatabaseRun(t.Context(), session.SessionID, q)
				if err != nil {
					t.Fatalf("%s: %v", op, err)
				}
				if r.Cursor != "" || r.Truncated || len(r.Rows) > limit {
					t.Fatalf("%s: unexpectedly truncated or unbounded", op)
				}
				return r
			}
			if r := run("collections", nil, 0, 20); cellAt(r, 0, 0) != collection {
				t.Fatal("test collection missing")
			}
			meta := run("describe", nil, 0, 512)
			dense, tag, field, index := false, false, "", ""
			for i := range meta.Rows {
				if cellAt(meta, i, 0) == "dense" {
					field, index = cellAt(meta, i, 1), cellAt(meta, i, 5)
					dense = cellAt(meta, i, 3) == "4" && strings.EqualFold(cellAt(meta, i, 4), "cosine")
				}
				if cellAt(meta, i, 1) == "tag" {
					tag = true
				}
			}
			if !dense || !tag {
				t.Fatalf("schema mismatch: dense=%v tag=%v fields=%d", dense, tag, len(meta.Rows))
			}
			if cfg.Engine == "milvus" {
				if field != "embedding" || index == "" {
					t.Fatal("Milvus vector index missing")
				}
				if r := run("index", map[string]any{"id": index}, 0, 5); cellAt(r, 0, 0) != index || cellAt(r, 0, 2) == "" {
					t.Fatal("Milvus index details missing")
				}
			}
			first := run("browse", nil, 0, 2)
			if len(first.Rows) != 2 || !first.More {
				t.Fatal("expected first page of two entities")
			}
			var second p.DBResponse
			filter := `tag == "alpha"`
			if cfg.Engine == "qdrant" {
				filter = `{"must":[{"key":"tag","match":{"value":"alpha"}}]}`
				if len(first.Objects) != 1 || first.Objects[0].Type != "NEXT_POINT" {
					t.Fatal("Qdrant continuation missing")
				}
				second = run("browse", map[string]any{"after": first.Objects[0].Name}, 0, 2)
			} else {
				second = run("browse", nil, 2, 2)
			}
			if len(second.Rows) != 1 || second.More || cellAt(second, 0, 0) == cellAt(first, 0, 0) || cellAt(second, 0, 0) == cellAt(first, 1, 0) {
				t.Fatal("entity pagination failed")
			}
			if r := run("browse", map[string]any{"filter": filter}, 0, 10); len(r.Rows) != 2 || r.More {
				t.Fatal("browse filter ignored")
			}
			r := run("search", map[string]any{"field": field, "filter": filter, "vector": []float32{1, 0, 0, 0}}, 0, 3)
			score, err := strconv.ParseFloat(cellAt(r, 0, 1), 64)
			if err != nil || score < 0.999 || score > 1.001 || cellAt(r, 0, 0) != "1" || len(r.Rows) != 2 {
				t.Fatalf("unexpected filtered top match or score, %d rows", len(r.Rows))
			}
			detail := run("detail", map[string]any{"id": "1"}, 0, 1)
			var payload map[string]any
			if cellAt(detail, 0, 0) != "1" || json.Unmarshal([]byte(cellAt(detail, 0, 2)), &payload) != nil || payload["tag"] != "alpha" || payload["embedding"] != nil {
				t.Fatal("incorrect scalar metadata")
			}
			bad := `{"vector":[1,2],"field":"embedding"}`
			for _, q := range []p.DBRequest{
				{Action: "query", SQL: "collections"}, {Action: "nativeRead", SQL: "unknown"},
				{Action: "nativeRead", SQL: "search", Table: collection, Params: []*string{&bad}},
			} {
				if _, err := s.DatabaseRun(t.Context(), session.SessionID, q); err == nil {
					t.Fatalf("unexpectedly accepted %s action", q.Action)
				}
			}
			run("collections", nil, 0, 20)
		})
	}
}
