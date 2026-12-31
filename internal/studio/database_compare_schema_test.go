package studio

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

func TestSchemaCompareRequests(t *testing.T) {
	for _, engine := range []string{"mysql", "postgresql"} {
		for _, section := range []string{"tables", "columns", "indexes", "foreignKeys", "checks"} {
			req, err := schemaCompareRequest(engine, "db", "schema", section, []string{"x' OR 1=1 --", "s.t"})
			if err != nil || req.Action != "query" || req.Limit != 500 || req.Timeout != 30 ||
				strings.Contains(req.SQL, "OR 1=1") || !strings.Contains(req.SQL, " IN (?,?)") ||
				strings.Count(req.SQL, "?") != len(req.Params) || len(req.ParamTypes) != len(req.Params) ||
				*req.Params[len(req.Params)-2] != "x' OR 1=1 --" || !strings.Contains(req.SQL, " LIMIT ") {
				t.Fatal(engine, section, req, err)
			}
		}
		req, err := schemaCompareRequest(engine, "db", "schema", "tables", nil)
		if err != nil || !strings.HasSuffix(req.SQL, "LIMIT 4001") {
			t.Fatal(err, req)
		}
	}
	for _, c := range []struct {
		engine, catalog, schema, section string
		tables                           []string
	}{
		{"sqlite", "db", "schema", "tables", nil},
		{"mysql", "", "schema", "tables", nil},
		{"postgresql", "db", "", "tables", nil},
		{"mysql", "db", "", "columns", nil},
		{"mysql", "db", "", "columns", make([]string, 65)},
		{"postgresql", "db", "public", "indexes", []string{"invalid\x00name"}},
		{"postgresql", "db", "public", "table; DELETE", nil},
	} {
		if _, err := schemaCompareRequest(c.engine, c.catalog, c.schema, c.section, c.tables); err == nil {
			t.Fatalf("accepted bad scope %+v", c)
		}
	}
}

// Run only against the explicitly configured disposable server. Both routes
// check the exact catalog queries used in the UI, including a second page.
func TestDatabaseSchemaComparison(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if cfg.Probe != "" || cfg.ReadOnly || cfg.Engine != "mysql" && cfg.Engine != "postgresql" {
		t.Skip("requires disposable MySQL or PostgreSQL")
	}
	s, node, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, AllowedHosts: []string{net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))}})
	for _, route := range []string{agentruntime.LocalDatabaseID, node} {
		t.Run(route, func(t *testing.T) {
			ctx := t.Context()
			profile, writer := connectTestDatabase(t, s, route, cfg)
			if _, err := s.DatabaseSchemaPage(ctx, writer.SessionID, "db", "public", "tables", nil); err == nil {
				t.Fatal("accepted editor session")
			}
			inspection, err := s.DatabaseInspect(ctx, profile.ID)
			if err != nil || !inspection.ReadOnly || inspection.SessionID == writer.SessionID {
				t.Fatal("inspection session", err)
			}
			defer s.DatabaseClose(ctx, inspection.SessionID)
			catalog, schema := inspection.Catalog, inspection.Schema
			if catalog == "" {
				catalog = cfg.Database
			}
			if cfg.Engine == "postgresql" && schema == "" {
				schema = "public"
			}
			run := func(sql string) {
				t.Helper()
				result, err := s.DatabaseRun(ctx, writer.SessionID, p.DBRequest{Action: "query", SQL: sql})
				if err != nil || result.Error != "" {
					t.Fatal(result.Error, err)
				}
			}
			suffix := strings.ToLower(p.ID()[:10])
			parent, child := "ws_parent_"+suffix, "ws_child_"+suffix
			run("CREATE TABLE " + parent + " (a INT, b INT, PRIMARY KEY(b,a))")
			defer run("DROP TABLE " + parent)
			var fields strings.Builder
			for i := 0; i < 500; i++ {
				fmt.Fprintf(&fields, ", c%d INT", i)
			}
			run("CREATE TABLE " + child + " (id INT PRIMARY KEY, a INT, b INT, label VARCHAR(36) DEFAULT 'it''s', " +
				"copy_of_id INT GENERATED ALWAYS AS (id+1) STORED" + fields.String() +
				", CONSTRAINT fk_" + suffix + " FOREIGN KEY(b,a) REFERENCES " + parent + "(b,a) ON DELETE CASCADE, " +
				"CONSTRAINT positive_" + suffix + " CHECK (id>0))")
			defer run("DROP TABLE " + child)
			run("CREATE INDEX ix_" + suffix + " ON " + child + " (label DESC, id)")
			both := []string{parent, child}
			for _, spec := range []struct {
				name  string
				width int
			}{{"tables", 6}, {"columns", 12}, {"indexes", 12}, {"foreignKeys", 11}, {"checks", 4}} {
				result, err := s.DatabaseSchemaPage(ctx, inspection.SessionID, catalog, schema, spec.name, both)
				page, count := 0, 0
				matches := 0
				for {
					if err != nil || result.Error != "" || result.Truncated {
						t.Fatalf("%s failed %v %s", spec.name, err, result.Error)
					}
					page++
					count += len(result.Rows)
					for i, r := range result.Rows {
						at := func(j int) string { return cellAt(result, i, j) }
						if len(r) != spec.width || at(0) != parent && at(0) != child {
							t.Fatalf("%s bad shape or table %d %q", spec.name, len(r), at(0))
						}
						switch spec.name {
						case "tables":
							if at(1) == "table" {
								matches++
							}
						case "columns":
							if at(1) == "label" && strings.Contains(at(3), "36") && strings.Contains(at(5), "it") ||
								at(1) == "copy_of_id" && at(7) != "" {
								matches++
							}
						case "indexes":
							if at(0) == parent && at(3) == "primary" && at(2) == "1" && at(4) == "b" ||
								at(1) == "ix_"+suffix && at(2) == "1" && at(4) == "label" && at(6) == "DESC" {
								matches++
							}
						case "foreignKeys":
							if at(5) == parent && at(8) == "CASCADE" && at(3) == at(6) && (at(2) == "1" && at(3) == "b" || at(2) == "2" && at(3) == "a") {
								matches++
							}
						case "checks":
							if strings.Contains(at(2), "id") && at(3) == "YES" {
								matches++
							}
						}
					}
					if !result.More {
						break
					}
					if result.Cursor == "" || page > 10 {
						t.Fatalf("%s invalid pagination", spec.name)
					}
					result, err = s.DatabaseRun(ctx, inspection.SessionID, p.DBRequest{Action: "fetch", Cursor: result.Cursor, Limit: 500})
				}
				want := 2
				if spec.name == "checks" {
					want = 1
				}
				if matches != want || spec.name == "columns" && (count != 507 || page < 2) {
					t.Fatalf("%s matched=%d rows=%d pages=%d", spec.name, matches, count, page)
				}
				t.Logf("%s fetched %d rows in %d page(s)", spec.name, count, page)
			}
		})
	}
}
