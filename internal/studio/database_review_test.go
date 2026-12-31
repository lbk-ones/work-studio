package studio

import (
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

func TestProductionProfileFlag(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	settings := DatabaseSettings{Profile: DatabaseProfile{Name: "dev", AgentID: agentruntime.LocalDatabaseID, Engine: "mysql", DriverID: "mysql@9.7.0", Host: "127.0.0.1", Port: 3306, Database: "orders"}, Password: "test-only"}
	saved, err := s.DatabaseSave(t.Context(), settings)
	if err != nil || saved.Production || !saved.HasPassword {
		t.Fatal(saved, err)
	}
	saved.Production = true
	saved, err = s.DatabaseSave(t.Context(), DatabaseSettings{Profile: saved})
	if err != nil || !saved.Production || !saved.HasPassword {
		t.Fatal(saved, err)
	}
	if _, err = s.DatabaseRename(t.Context(), saved.ID, "orders", "east"); err != nil {
		t.Fatal(err)
	}
	list, err := s.DatabaseProfiles()
	if err != nil || len(list) != 1 || !list[0].Production || !list[0].HasPassword {
		t.Fatal(list, err)
	}
}

// Only run on a disposable server. One generated table per route. Check the
// grid wire format, preview scope, savepoint recovery and conflict rollback
// across real JDBC clients. The default suite uses no external database.
func TestDatabaseReviewedWrites(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if (cfg.Engine != "mysql" && cfg.Engine != "postgresql") || cfg.Probe != "" || cfg.ReadOnly {
		t.Skip("writable MySQL or PostgreSQL fixture required")
	}
	host := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	s, node, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, AllowedHosts: []string{host}})
	for _, route := range []string{agentruntime.LocalDatabaseID, node} {
		t.Run(route, func(t *testing.T) {
			_, conn := connectTestDatabase(t, s, route, cfg)
			if conn.Metadata == nil || !conn.Metadata.GridEdits {
				t.Fatal("connection did not advertise atomic grid edits")
			}
			call := func(req p.DBRequest) p.DBResponse {
				t.Helper()
				result, err := s.DatabaseRun(t.Context(), conn.SessionID, req)
				if err != nil || result.Error != "" {
					t.Fatal(req.Action, err, result.Error)
				}
				return result
			}
			query := func(sql string) p.DBResponse {
				t.Helper()
				return call(p.DBRequest{Action: "query", SQL: sql, Limit: 11, Timeout: 10})
			}
			table := "ws_grid_" + strings.ToLower(p.ID()[:9])
			target := "\"" + table + "\""
			if cfg.Engine == "mysql" {
				target = "`" + table + "`"
			}
			query("CREATE TABLE " + target + " (id INTEGER PRIMARY KEY, label VARCHAR(64))")
			defer query("DROP TABLE " + target)
			text := func(s string) *string { return &s }
			insert := p.DBGridEdit{SQL: "INSERT INTO " + target + " (id,label) VALUES (?,?)", ParamTypes: []string{"INTEGER", "VARCHAR"}}
			for i := 1; i <= 100; i++ {
				insert.Rows = append(insert.Rows, []*string{text(strconv.Itoa(i)), text("old")})
			}
			req := p.DBRequest{Action: "editRows", Table: table, Edits: []p.DBGridEdit{insert}}
			start := time.Now()
			if r := call(req); r.Affected != 100 || r.InTransaction {
				t.Fatal("bad auto commit", r.Affected)
			}
			t.Logf("100 inserts in one edit request took %s", time.Since(start).Round(time.Millisecond))
			count := func(label string) string {
				return cellAt(query("SELECT COUNT(*) FROM (SELECT 1 FROM "+target+" WHERE label = '"+label+"' LIMIT 10001) ws_match"), 0, 0)
			}
			call(p.DBRequest{Action: "begin"})
			query("UPDATE " + target + " SET label='pending' WHERE id=1")
			if count("pending") != "1" || len(query("SELECT * FROM "+target+" WHERE id > 1 LIMIT 11").Rows) != 11 {
				t.Fatal("writer context not preserved")
			}
			change := p.DBGridEdit{SQL: "UPDATE " + target + " SET label = ? WHERE id = ? AND label = ?", ParamTypes: []string{"VARCHAR", "INTEGER", "VARCHAR"}, Rows: [][]*string{{text("new"), text("2"), text("old")}, {text("new"), text("3"), text("stale")}}}
			req.Edits = []p.DBGridEdit{change}
			req.ExpectTransaction = true
			if result, err := s.DatabaseRun(t.Context(), conn.SessionID, req); err == nil && result.Error == "" {
				t.Fatal("stale edit accepted")
			}
			if count("old") != "99" || count("pending") != "1" {
				t.Fatal("invalid savepoint rollback")
			}
			change.Rows[1][2] = text("old")
			if r := call(req); r.Affected != 2 || !r.InTransaction || count("new") != "2" {
				t.Fatal("transaction not preserved")
			}
			call(p.DBRequest{Action: "rollback"})
			if count("old") != "100" {
				t.Fatal("rollback did not restore original rows")
			}
		})
	}
}
