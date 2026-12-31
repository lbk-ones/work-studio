package studio

import (
	"encoding/json"
	"net"
	"strconv"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

func TestDatabaseInspectionSession(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if cfg.Engine != "mysql" && cfg.Engine != "postgresql" && cfg.Engine != "cockroachdb" && cfg.Engine != "selectdb" {
		t.Skip("SQL inspection fixture required")
	}
	host := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	s, node, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, MaxSessions: 4, AllowedHosts: []string{host}})
	for _, route := range []string{agentruntime.LocalDatabaseID, node} {
		t.Run(route, func(t *testing.T) {
			ctx := t.Context()
			profile, editor := connectTestDatabase(t, s, route, cfg)
			if want := map[string]string{"cockroachdb": "CockroachDB", "selectdb": "SelectDB"}[cfg.Engine]; want != "" && editor.Product != want {
				t.Fatalf("expected %s server, got %s %s", want, editor.Product, editor.Version)
			}
			if _, err := s.databaseInspectionEngine(editor.SessionID); err == nil {
				t.Fatal("editor handle accepted as an inspection")
			}
			session, err := s.DatabaseInspect(ctx, profile.ID)
			if err != nil {
				t.Fatal(err)
			}
			if session.SessionID == editor.SessionID || !session.ReadOnly {
				t.Fatal("inspection leaked editor session")
			}
			if engine, err := s.databaseInspectionEngine(session.SessionID); err != nil || engine != cfg.Engine {
				t.Fatal(engine, err)
			}
			if _, err := s.DatabaseRun(ctx, session.SessionID, p.DBRequest{Action: "query", SQL: "CREATE TEMPORARY TABLE ws_reject(id INTEGER)"}); err == nil {
				t.Fatal("inspection accepted write")
			}
			query := p.DBRequest{Action: "query", SQL: "SELECT 1", Limit: 2, Timeout: 5}
			if result, err := s.DatabaseRun(ctx, session.SessionID, query); err != nil || cellAt(result, 0, 0) != "1" {
				t.Fatal("read failed", err)
			}
			d := &nativeDatabase{t, s, editor, session}
			switch cfg.Engine {
			case "mysql":
				d.denied("SELECT GET_LOCK('ws_" + p.ID() + "', 0)")
				d.check("SELECT 1 AS get_lock", "1")
			case "postgresql":
				d.denied("SELECT pg_catalog.\"set_config\"('application_name', 'ws_inspect', false)")
				d.check("SELECT 1 AS set_config", "1")
			case "cockroachdb":
				t.Run("custom-types", func(t *testing.T) { checkCockroachTypes(t, s, editor, session) })
				t.Run("visible-key", func(t *testing.T) { checkCockroachBrowse(t, s, editor, session, " PRIMARY KEY") })
				t.Run("hidden-key", func(t *testing.T) { checkCockroachBrowse(t, s, editor, session, "") })
			}
			if cfg.Engine == "mysql" || cfg.Engine == "postgresql" {
				for _, format := range []bool{false, true} {
					plan := p.DBRequest{Action: "explain", SQL: "SELECT 1", Timeout: 8, ExplainJSON: format}
					result, err := s.DatabaseRun(ctx, session.SessionID, plan)
					if err != nil || len(result.Rows) == 0 || format && !json.Valid([]byte(cellAt(result, 0, 0))) {
						t.Fatalf("explain (json=%v) failed: %v %s", format, err, result.Error)
					}
					plan.SQL = "EXPLAIN ANALYZE SELECT 1"
					if _, err = s.DatabaseRun(ctx, session.SessionID, plan); err == nil {
						t.Fatal("plan accepted nested ANALYZE")
					}
				}
			}
			if err := s.DatabaseClose(ctx, session.SessionID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.databaseInspectionEngine(session.SessionID); err == nil {
				t.Fatal("inspection handle survived close")
			}
			if result, err := s.DatabaseRun(ctx, editor.SessionID, query); err != nil || cellAt(result, 0, 0) != "1" {
				t.Fatal("editor disturbed", err)
			}
		})
	}
}

func checkCockroachTypes(t *testing.T, s *Studio, writer, reader p.DBResponse) {
	t.Helper()
	d := &nativeDatabase{t, s, writer, reader}
	table, req := postgresBrowseRequest(d, reader.Schema, "ws_types_"+p.ID()[:12], "TABLE", 1)
	kind := "ws_kind_" + p.ID()[:12]
	d.create("CREATE TYPE "+kind+" AS ENUM ('first','last')", "DROP TYPE "+kind)
	d.create("CREATE TABLE "+table+" (id INT PRIMARY KEY, tag "+kind+", cost DECIMAL(18,4), b BYTES, ref UUID, payload JSONB)", "DROP TABLE "+table)
	d.exec("INSERT INTO " + table + " VALUES (1, 'first', 1.5, b'AB', gen_random_uuid(), '{}'::JSONB), (2, 'last', 2.5, b'CD', gen_random_uuid(), '{}'::JSONB)")
	req.Action = "export"
	req.SQL += " WHERE NOT (payload ? 'absent?') /* ? */ ORDER BY id"
	page := d.call(reader.SessionID, req)
	if !page.More || cellAt(page, 0, 1) != "first" || cellAt(page, 0, 2) != "1.5000" || cellAt(page, 0, 3) == "" || cellAt(page, 0, 4) == "" || cellAt(page, 0, 5) != "{}" {
		t.Fatal("lost typed data in first page")
	}
	page = d.call(reader.SessionID, p.DBRequest{Action: "fetch", Cursor: page.Cursor, Limit: 1})
	if page.More || cellAt(page, 0, 1) != "last" || cellAt(page, 0, 2) != "2.5000" {
		t.Fatal("lost typed data in final page")
	}

	id := reader.SessionID
	d.call(id, p.DBRequest{Action: "begin"})
	defer d.call(id, p.DBRequest{Action: "rollback"})
	q := p.DBRequest{Action: "query", SQL: "SELECT n FROM generate_series(1,1024) AS t(n)", Limit: 1}
	page = d.call(id, q)
	if !page.More || page.Cursor == "" {
		t.Fatal("expected an active streaming result")
	}
	second := p.DBRequest{Action: "query", SQL: "SELECT tag FROM " + table + " WHERE id = 2"}
	if r, err := s.DatabaseRun(t.Context(), id, second); err == nil || r.SQLState != "24000" || !r.InTransaction {
		t.Fatalf("second query reached a busy portal: %v (%s)", err, r.SQLState)
	}
	page = d.call(id, p.DBRequest{Action: "fetch", Cursor: page.Cursor, Limit: 3})
	if len(page.Rows) != 3 || cellAt(page, 0, 0) != "2" || cellAt(page, 2, 0) != "4" {
		t.Fatal("interleaved read corrupted streaming result")
	}
	d.call(id, p.DBRequest{Action: "release", Cursor: page.Cursor})
	d.check(second.SQL, "last")
}

func checkCockroachBrowse(t *testing.T, s *Studio, writer, reader p.DBResponse, key string) {
	t.Helper()
	d := &nativeDatabase{t, s, writer, reader}
	table, req := postgresBrowseRequest(d, reader.Schema, "ws_browse_"+p.ID()[:12], "TABLE", 1)
	d.create("CREATE TABLE "+table+" (id INT"+key+", tag STRING)", "DROP TABLE "+table)
	d.exec("INSERT INTO " + table + " VALUES (3, 'x'), (1, 'x'), (2, 'x')")
	base := req.SQL
	for _, action := range []string{"export", "query", "browse", "ordered"} {
		t.Run(action, func(t *testing.T) {
			d := &nativeDatabase{t, s, writer, reader}
			request := req
			switch action {
			case "ordered":
				request.SQL = base + "\nORDER BY \"tag\""
			case "export", "query":
				request.Action = action
				if action == "query" {
					d.call(reader.SessionID, p.DBRequest{Action: "begin"})
					defer d.call(reader.SessionID, p.DBRequest{Action: "rollback"})
				}
			}
			page := d.call(reader.SessionID, request)
			seen := make(map[string]bool)
			for n := 1; n <= 3; n++ {
				id := cellAt(page, 0, 0)
				if len(page.Columns) != 2 || len(page.Rows) != 1 || id == "" || seen[id] ||
					page.More != (n < 3) || (page.Cursor != "") != page.More || page.InTransaction != (action == "query") {
					t.Fatalf("page %d: columns=%d rows=%d id=%s more=%v", n, len(page.Columns), len(page.Rows), id, page.More)
				}
				seen[id] = true
				if page.More {
					page = d.call(reader.SessionID, p.DBRequest{Action: "fetch", Cursor: page.Cursor, Limit: 1})
				}
			}
		})
	}
}

func TestDatabaseNewSQLLocal(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if cfg.Engine != "cockroachdb" && cfg.Engine != "selectdb" {
		t.Skip("new SQL engine fixture required")
	}
	s, _, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, FileAccess: true})
	testDatabaseServer(t, s, agentruntime.LocalDatabaseID, cfg)
}
