package studio

import (
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

// The fixture must designate a disposable writable MySQL 8.0.13+ database.
// The regular describe and DDL paths must not acquire the new dependencies.
func TestDatabaseMySQLViewSourcesServer(t *testing.T) {
	cfg := databaseServerFixture(t, "mysql")
	for _, mode := range []string{"local", "agent"} {
		t.Run(mode, func(t *testing.T) {
			var s *Studio
			id := agentruntime.LocalDatabaseID
			if mode == "local" {
				s, _ = localJDBCStudio(t)
			} else {
				s, id, _ = databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, FileAccess: true})
			}
			_, conn := connectTestDatabase(t, s, id, cfg)
			if conn.Metadata == nil || !conn.Metadata.ViewSources || conn.Catalog == "" {
				t.Fatalf("expected MySQL view sources, version=%s", conn.Version)
			}
			run := func(q p.DBRequest) p.DBResponse {
				t.Helper()
				q.OperationID = p.ID()
				r, err := s.DatabaseRun(t.Context(), conn.SessionID, q)
				if err != nil || r.Error != "" {
					t.Fatalf("%s: %v %s", q.Action, err, r.Error)
				}
				return r
			}
			query := func(sql string) { t.Helper(); run(p.DBRequest{Action: "query", SQL: sql}) }
			prefix := "ws_lineage_" + strings.ToLower(p.ID()[:12])
			src, view, nested := prefix+"_src", prefix+"_v", prefix+"_nested"
			quote := func(name string) string { return "`" + strings.ReplaceAll(name, "`", "``") + "`" }
			query("CREATE TABLE " + quote(src) + " (id INT PRIMARY KEY, owner_id INT)")
			defer query("DROP TABLE " + quote(src))
			query("CREATE VIEW " + quote(view) + " AS SELECT x.owner_id AS owner FROM " + quote(src) + " x")
			defer query("DROP VIEW " + quote(view))
			query("CREATE VIEW " + quote(nested) + " AS SELECT owner FROM " + quote(view))
			defer query("DROP VIEW " + quote(nested))

			req := p.DBRequest{Action: "describe", Table: view, ObjectType: "VIEW", Catalog: conn.Catalog, Lane: "meta"}
			if r := run(req); len(r.Columns) != 1 || r.Columns[0].Name != "owner" || len(r.Dependencies) != 0 {
				t.Fatalf("ordinary describe changed: %d columns, %d dependencies", len(r.Columns), len(r.Dependencies))
			}
			req.Action = "ddl"
			if r := run(req); !r.NativeDDL || !strings.Contains(r.DDL, "owner_id") || len(r.Dependencies) != 0 {
				t.Fatal("ordinary DDL changed")
			}
			req.Action = "viewSources"
			for _, tc := range []struct{ name, source, kind string }{{view, src, "BASE TABLE"}, {nested, view, "VIEW"}} {
				req.Table = tc.name
				r := run(req)
				if len(r.Dependencies) != 1 || r.Dependencies[0].Catalog != conn.Catalog ||
					r.Dependencies[0].Schema != "" || r.Dependencies[0].Name != tc.source || r.Dependencies[0].Type != tc.kind ||
					len(r.Columns)+len(r.Rows) > 0 || r.DDL != "" || r.Cursor != "" || r.More || r.Truncated {
					t.Fatalf("incorrect dependency for %s: %+v", tc.name, r.Dependencies)
				}
				t.Logf("%s -> %s, %s, %dms", tc.name, tc.source, tc.kind, r.ElapsedMS)
			}
			req.Table = view + "'quoted_%"
			if r := run(req); len(r.Dependencies) > 0 {
				t.Fatal("nonexistent identifier matched a view")
			}
			req.Table, req.SQL = view, "SELECT 1"
			if _, err := s.DatabaseRun(t.Context(), conn.SessionID, req); err == nil {
				t.Fatal("arbitrary SQL should be rejected")
			}
			req.SQL, req.Lane = "", ""
			run(p.DBRequest{Action: "begin"})
			if r, err := s.DatabaseRun(t.Context(), conn.SessionID, req); err == nil && r.Error == "" {
				t.Fatal("view sources must not enter an open transaction")
			}
			if r := run(p.DBRequest{Action: "query", SQL: "SELECT 1"}); !r.InTransaction || len(r.Rows) != 1 {
				t.Fatal("open transaction changed")
			}
			run(p.DBRequest{Action: "rollback"})
		})
	}
}
