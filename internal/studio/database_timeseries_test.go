package studio

import (
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

// Explicit disposable fixture only. Both engines use append-style writes;
// the probe creates and drops only its own unique test relations.
func TestDatabaseTimeSeriesServer(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	td := cfg.Engine == "tdengine"
	if (!td && cfg.Engine != "iotdb") || cfg.ReadOnly || cfg.Database == "" || cfg.Probe != "" {
		t.Skip("writable TDengine or IoTDB table fixture required")
	}
	host := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	s, remote, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, MaxSessions: 3, AllowedHosts: []string{host}})
	for _, route := range []string{agentruntime.LocalDatabaseID, remote} {
		t.Run(route, func(t *testing.T) {
			ctx := t.Context()
			profile, conn := connectTestDatabase(t, s, route, cfg)
			id := conn.SessionID
			if !strings.EqualFold(conn.Product, cfg.Engine) || conn.Catalog != cfg.Database {
				t.Fatalf("bad product or catalog %s %s", conn.Product, conn.Catalog)
			}
			call := func(r p.DBRequest) p.DBResponse {
				t.Helper()
				r.Timeout = 12
				v, err := s.DatabaseRun(ctx, id, r)
				if err != nil || v.Error != "" {
					t.Fatalf("%s %s: %v %s", r.Action, r.SQL, err, v.Error)
				}
				return v
			}
			query := func(sql string) p.DBResponse {
				t.Helper()
				return call(p.DBRequest{Action: "query", SQL: sql, Limit: 10})
			}
			if _, err := s.DatabaseRun(ctx, id, p.DBRequest{Action: "begin"}); err == nil {
				t.Fatal("unsupported transaction accepted")
			}
			if !slices.ContainsFunc(call(p.DBRequest{Action: "catalogs", Search: cfg.Database}).Objects, func(o p.DBObject) bool { return o.Name == cfg.Database }) {
				t.Fatal("missing database")
			}
			call(p.DBRequest{Action: "setScope", Catalog: cfg.Database})
			if len(call(p.DBRequest{Action: "objects", ObjectType: "NODE", Limit: 5}).Objects) == 0 {
				t.Fatal("no data nodes")
			}
			call(p.DBRequest{Action: "objects", ObjectType: "FUNCTION", Limit: 5})
			name := "ws_m_" + strings.ToLower(p.ID()[:9])
			kind, ts := "TABLE", "time"
			if td {
				kind, ts = "SUPER TABLE", "ts"
				query("CREATE STABLE " + name + "(ts TIMESTAMP, pressure DOUBLE) TAGS(location VARCHAR(20))")
				defer query("DROP STABLE " + name)
				query("CREATE TABLE " + name + "_d USING " + name + " TAGS ('test')")
			} else {
				query("CREATE TABLE " + name + "(location STRING TAG, pressure DOUBLE FIELD)")
				defer query("DROP TABLE " + name)
			}
			if td {
				query("INSERT INTO " + name + "_d VALUES (1798704000000, 1.5)(1798704001000, 3)(1798704002000, 5.5)")
			} else {
				query("INSERT INTO " + name + "(time,location,pressure) VALUES (1798704000000,'test',1.5),(1798704001000,'test',3),(1798704002000,'test',5.5)")
			}
			obj := p.DBRequest{Action: "tables", Catalog: cfg.Database, ObjectType: kind, Search: name, Limit: 1}
			list := call(obj)
			if len(list.Objects) != 1 || list.Objects[0].Name != name || list.Objects[0].Type != kind {
				t.Fatalf("missing relation %v", list.Objects)
			}
			if td {
				obj.ObjectType = "TABLE"
				if child := call(obj); len(child.Objects) != 1 || child.Objects[0].Name != name+"_d" {
					t.Fatal("missing child table", child.Objects)
				}
				obj.ObjectType = ""
				if first := call(obj); len(first.Objects) != 1 || first.Objects[0].Name != name || !first.More {
					t.Fatal("mixed page one", first.Objects)
				}
				obj.Offset = 1
				if second := call(obj); len(second.Objects) != 1 || second.Objects[0].Name != name+"_d" || second.More {
					t.Fatal("mixed page two", second.Objects)
				}
				obj.Offset = 0
				obj.ObjectType = kind
			}
			obj.Action, obj.Table, obj.Search = "describe", name, ""
			columns := call(obj).Columns
			if len(columns) != 3 || columns[0].Name != ts || columns[0].PrimaryKey || columns[0].Comment != "TIME" ||
				!slices.ContainsFunc(columns, func(c p.DBColumn) bool { return c.Name == "location" && c.Comment == "TAG" }) {
				t.Fatalf("missing time or tag %v", columns)
			}
			obj.Action = "ddl"
			if ddl := call(obj); !ddl.NativeDDL || !strings.Contains(ddl.DDL, name) {
				t.Fatal("no native DDL", ddl.DDL)
			}
			sql := "SELECT " + ts + ",pressure FROM " + name + " WHERE " + ts + " >= 1798704000000 AND " + ts + " < 1798704002000 ORDER BY " + ts
			page := call(p.DBRequest{Action: "query", SQL: sql, Limit: 1})
			if len(page.Rows) != 1 || page.Cursor == "" || cellAt(page, 0, 1) != "1.5" {
				t.Fatal("first page", len(page.Rows), page.Cursor, cellAt(page, 0, 1))
			}
			tail := call(p.DBRequest{Action: "fetch", Cursor: page.Cursor, Limit: 3})
			if len(tail.Rows) != 1 || tail.Cursor != "" || !strings.HasPrefix(cellAt(tail, 0, 1), "3") {
				t.Fatal("second page", len(tail.Rows))
			}
			read, err := s.DatabaseInspect(ctx, profile.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer s.DatabaseClose(ctx, read.SessionID)
			if r, err := s.DatabaseRun(ctx, read.SessionID, p.DBRequest{Action: "query", SQL: sql}); err != nil || len(r.Rows) != 2 {
				t.Fatal("read-only range", err, r.Error)
			}
			chart := "SELECT CAST(\"time\" AS INT64), \"pressure\", \"location\" FROM \"" + cfg.Database + "\".\"" + name +
				"\" WHERE \"time\" >= 2026-12-31T08:00:00.000+00:00 AND \"time\" < 2026-12-31T08:00:02.000+00:00 ORDER BY \"time\" DESC LIMIT 601"
			tag := "test"
			if td {
				tag = name + "_d"
				chart = "SELECT CAST(`ts` AS BIGINT), `pressure`, tbname FROM `" + cfg.Database + "`.`" + name +
					"` WHERE `ts` >= '2026-12-31T08:00:00.000Z' AND `ts` < '2026-12-31T08:00:02.000Z' ORDER BY `ts` DESC LIMIT 601"
			}
			if r, err := s.DatabaseRun(ctx, read.SessionID, p.DBRequest{Action: "query", SQL: chart, Limit: 601}); err != nil || len(r.Rows) != 2 || cellAt(r, 0, 0) != "1798704001000" || cellAt(r, 1, 2) != tag {
				t.Fatal("read-only chart", err, r.Error, len(r.Rows), cellAt(r, 0, 0), cellAt(r, 1, 2))
			}
			if !td {
				if v, e := s.DatabaseRun(ctx, read.SessionID, p.DBRequest{Action: "query", SQL: "SHOW CREATE TABLE " + name}); e != nil || len(v.Rows) < 1 {
					t.Fatal("read-only show create", e, v.Error)
				}
			}
			quote := "\""
			if td {
				quote = "`"
			}
			obj.SQL = "SELECT * FROM " + quote + cfg.Database + quote + "." + quote + name + quote
			obj.Action, obj.Limit = "browse", 2
			r := call(obj)
			if len(r.Rows) != 2 || !r.More || r.Cursor == "" {
				t.Fatal("browse", len(r.Rows), r.More)
			}
			if rest := call(p.DBRequest{Action: "fetch", Cursor: r.Cursor, Limit: 2}); len(rest.Rows) != 1 || rest.More {
				t.Fatal("browse tail", len(rest.Rows))
			}
			if _, err := s.DatabaseRun(ctx, read.SessionID, p.DBRequest{Action: "query", SQL: "CREATE DATABASE ws_denied_" + name}); err == nil {
				t.Fatal("read-only accepted DDL")
			}
			t.Log("catalogs, objects, tags, native DDL, half-open time range, pages and read-only checks passed")
		})
	}
}
