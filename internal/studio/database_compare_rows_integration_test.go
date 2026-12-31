package studio

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

func TestDatabaseCompareRowsH2(t *testing.T) {
	if os.Getenv("WORK_STUDIO_DATABASE_E2E") != "1" {
		t.Skip("set WORK_STUDIO_DATABASE_E2E=1 for isolated H2 row comparisons")
	}
	t.Run("local", func(t *testing.T) {
		s, _ := localJDBCStudio(t)
		testCompareRows(t, s, agentruntime.LocalDatabaseID, databaseServerSpec{Engine: "h2", User: "sa"})
	})
	t.Run("agent", func(t *testing.T) {
		s, id, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, FileAccess: true, MaxSessions: 4})
		testCompareRows(t, s, id, databaseServerSpec{Engine: "h2", User: "sa"})
	})
}

func TestDatabaseCompareRowsServer(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if cfg.Probe != "" || cfg.ReadOnly || cfg.Engine != "mysql" && cfg.Engine != "postgresql" {
		t.Skip("requires a disposable writable MySQL or PostgreSQL instance")
	}
	host := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	s, id, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, MaxSessions: 4, AllowedHosts: []string{host}})
	for _, route := range []string{agentruntime.LocalDatabaseID, id} {
		t.Run(route, func(t *testing.T) { testCompareRows(t, s, route, cfg) })
	}
}

// Generated SQL is only exercised here, by a separate writer against random
// test tables. The comparison itself must never change either table.
func testCompareRows(t *testing.T, s *Studio, route string, cfg databaseServerSpec) {
	t.Helper()
	ctx := t.Context()
	query := func(id, sql string) p.DBResponse {
		t.Helper()
		out, err := s.DatabaseRun(ctx, id, p.DBRequest{Action: "query", SQL: sql, Timeout: 20})
		if err != nil {
			t.Fatalf("fixture query %.100s: %v", sql, err)
		}
		return out
	}
	var profiles [2]DatabaseProfile
	var names [2]string
	var targetWriter string
	req := DatabaseRowComparison{Limit: 2000}
	var quote func(string) string
	const common = 1003
	for side, table := range []*DatabaseRowTable{&req.Source, &req.Target} {
		if cfg.Engine == "h2" {
			cfg.Database, cfg.Password = "compare-"+p.ID(), p.ID()
		}
		profile, writer := connectTestDatabase(t, s, route, cfg)
		profiles[side] = profile
		table.Catalog, table.Schema, table.Table = writer.Catalog, writer.Schema, "ws_diff_"+p.ID()[:12]
		if table.Catalog == "" {
			table.Catalog = cfg.Database
		}
		if cfg.Engine == "postgresql" && table.Schema == "" {
			table.Schema = "public"
		}
		if cfg.Engine == "h2" {
			table.Catalog, table.Schema = "", "PUBLIC"
		}
		names[side], quote = databaseTargetName(cfg.Engine, "", table.object())
		name := names[side]
		blobType, blob, stamp := "VARBINARY(12)", "X'00feff'", "TIMESTAMP(3)"
		if cfg.Engine == "postgresql" {
			blobType, blob, stamp = "BYTEA", "decode('00feff','hex')", "TIMESTAMPTZ(3)"
		}
		first, second := quote("tenant")+" VARCHAR(18) NOT NULL", quote("id")+" BIGINT NOT NULL"
		if cfg.Engine == "postgresql" {
			// A bpchar key comes back padded via JDBC, while casting it to
			// text for a byte predicate removes the padding.
			first = quote("tenant") + " CHAR(18) NOT NULL"
		}
		if side == 1 {
			first, second = second, first
		}
		defs := []string{first, second, quote("order") + " VARCHAR(90)", quote("price") + " DECIMAL(24,6)", quote("raw") + " " + blobType, quote("stamp") + " " + stamp, quote("business") + " VARCHAR(48) NOT NULL",
			"PRIMARY KEY (" + quote("tenant") + "," + quote("id") + ")", "UNIQUE (" + quote("id") + ")"}
		query(writer.SessionID, "CREATE TABLE "+name+" ("+strings.Join(defs, ",")+")")
		if cfg.Engine != "h2" {
			defer func() {
				if _, err := s.DatabaseRun(ctx, writer.SessionID, p.DBRequest{Action: "query", SQL: "DROP TABLE " + name}); err != nil {
					t.Error(err)
				}
			}()
		}
		if side == 1 {
			targetWriter = writer.SessionID
			idx := "CREATE UNIQUE INDEX " + quote("idx_"+table.Table) + " ON " + name + " (" + quote("business")
			switch cfg.Engine {
			case "postgresql":
				query(writer.SessionID, idx+") WHERE "+quote("id")+" >= 0")
			case "mysql":
				if strings.HasPrefix(writer.Version, "8.4.") {
					query(writer.SessionID, idx+", (ABS("+quote("id")+")))")
				}
			}
		}
		var values []string
		for i := 0; i <= common; i++ {
			key := int64(i) - 500
			label := "'原文'"
			if i == 0 {
				label = "NULL"
			}
			if i == 1 && side == 0 {
				label = "'O''Reilly; -- 新'"
			}
			if i == common {
				key = 9007199254740993 + int64(side)
			}
			tenant := []string{"a", "A", "客户", "z"}[i%4]
			values = append(values, fmt.Sprintf("('%s',%d,%s,9007199254740993.123456,%s,'2024-05-06 01:02:03.123','K%d')", tenant, key, label, blob, key))
		}
		var cols []string
		for _, col := range []string{"tenant", "id", "order", "price", "raw", "stamp", "business"} {
			cols = append(cols, quote(col))
		}
		query(writer.SessionID, "INSERT INTO "+name+" ("+strings.Join(cols, ",")+") VALUES "+strings.Join(values, ","))
		if cfg.Engine == "mysql" {
			// The second 01:30 in New York cannot be expressed by a local
			// DATETIME without losing an hour on conversion to TIMESTAMP.
			ids := "-499,9007199254740993"
			if side == 1 {
				ids = "9007199254740994"
			}
			query(writer.SessionID, "SET SESSION time_zone = '+00:00'")
			query(writer.SessionID, "UPDATE "+name+" SET "+quote("stamp")+"=FROM_UNIXTIME(1793514600.123) WHERE "+quote("id")+" IN ("+ids+")")
		}
		if cfg.Engine == "h2" {
			if err := s.DatabaseClose(ctx, writer.SessionID); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i, table := range []*DatabaseRowTable{&req.Source, &req.Target} {
		conn, err := s.DatabaseInspect(ctx, profiles[i].ID)
		if err != nil || !conn.ReadOnly {
			t.Fatal("inspection", err)
		}
		table.SessionID = conn.SessionID
		defer s.DatabaseClose(context.Background(), conn.SessionID)
	}
	compare := func(q DatabaseRowComparison) (DatabaseRowComparisonResult, error) {
		return s.DatabaseCompareRows(ctx, q, nil)
	}
	var progress []DatabaseRowProgress
	result, err := s.DatabaseCompareRows(ctx, req, func(v DatabaseRowProgress) { progress = append(progress, v) })
	if err != nil {
		t.Fatal(err)
	}
	if result.Equal != common-1 || result.Different != 1 || result.SourceOnly != 1 || result.TargetOnly != 1 || len(result.Preview) != 3 ||
		result.SourceRows != common+1 || result.TargetRows != common+1 || len(progress) < 3 || progress[len(progress)-1].Differences != 3 ||
		!strings.Contains(result.SQL, "9007199254740993") || !strings.Contains(result.Deletes, "9007199254740994") {
		t.Fatalf("unexpected comparison %+v", result)
	}
	if cfg.Engine == "postgresql" {
		func() {
			child := quote(req.Target.Schema) + "." + quote(req.Target.Table+"_child")
			query(targetWriter, "CREATE TABLE "+child+" () INHERITS ("+names[1]+")")
			defer query(targetWriter, "DROP TABLE "+child)
			r, err := compare(req)
			if err != nil || r.Different != 1 || r.SQL != "" || r.Deletes != "" || r.SQLDisabled == "" {
				t.Fatal("parent-only PK allowed writes into unconstrained child rows", err, r.SQLDisabled)
			}
		}()
	}
	filtered := req
	filtered.Keys = []string{"id"}
	filtered.Filters = []DatabaseRowFilter{{Column: "id", Operator: ">=", Value: "9007199254740993"}}
	if r, err := compare(filtered); err != nil || r.SourceRows != 1 || r.TargetRows != 1 || r.Different != 0 || r.SQL == "" {
		t.Fatal("numeric key filter", r, err)
	}
	filtered.Keys = []string{"tenant", "id"}
	filtered.Filters = []DatabaseRowFilter{{Column: "tenant", Operator: "=", Value: "A"}}
	if r, err := compare(filtered); err != nil || r.Different != 1 || r.SourceRows != 251 {
		t.Fatal("exact byte filter", r, err)
	}
	if cfg.Engine == "postgresql" {
		filtered.Filters[0].Value = "A   "
		if r, err := compare(filtered); err != nil || r.Different != 1 || r.SourceRows != 251 {
			t.Fatal("padded bpchar filter", r, err)
		}
	}
	unconstrained := req
	unconstrained.Keys = []string{"business"}
	if r, err := compare(unconstrained); err != nil || r.Different != 1 || r.SQL != "" || r.Deletes != "" || r.SQLDisabled == "" {
		t.Fatal("a partial or expression index was trusted as a global unique key", r, err)
	}
	for _, tc := range []struct {
		keys    []string
		limit   int
		problem string
	}{
		{[]string{"tenant"}, 2000, "重复键"}, {[]string{"id", "order"}, 2000, "为空"}, {nil, 500, "超过"},
	} {
		bad := req
		bad.Keys, bad.Limit = tc.keys, tc.limit
		r, err := compare(bad)
		if err == nil || !strings.Contains(err.Error(), tc.problem) || r.SQL != "" || len(r.Preview) > 0 {
			t.Fatal(tc.problem, r, err)
		}
	}
	canceled, err := s.DatabaseCompareRows(ctx, req, func(v DatabaseRowProgress) {
		if v.Stage == "打开只读游标" {
			s.DatabaseStopTransfer(req.Source.SessionID)
		}
	})
	if err == nil || canceled.SQL != "" {
		t.Fatal("cancel", err)
	}
	if _, err = s.DatabaseRun(ctx, req.Target.SessionID, p.DBRequest{Action: "begin"}); err != nil {
		t.Fatal(err)
	}
	if r, err := compare(req); err == nil || r.SQL != "" {
		t.Fatal("active transaction admitted", r, err)
	}
	if res := query(req.Target.SessionID, "SELECT 1"); !res.InTransaction {
		t.Fatal("inspection changed an existing transaction")
	}
	if _, err = s.DatabaseRun(ctx, req.Target.SessionID, p.DBRequest{Action: "rollback"}); err != nil {
		t.Fatal(err)
	}
	if r, err := compare(req); err != nil || r.Different != 1 {
		t.Fatal("cancel leaked reservation", r, err)
	}
	for _, side := range []DatabaseRowTable{req.Source, req.Target} {
		if err := s.DatabaseClose(ctx, side.SessionID); err != nil {
			t.Fatal(err)
		}
	}
	writer, err := s.DatabaseOpen(ctx, profiles[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DatabaseClose(ctx, writer.SessionID)
	exec := func(sql string) int64 { return query(writer.SessionID, sql).Affected }
	// Simulate a conflicting edit between generating and reviewing the SQL.
	setLabel := func(label string) {
		if n := exec("UPDATE " + names[1] + " SET " + quote("order") + " = '" + label + "' WHERE " + quote("id") + " IN (-499,9007199254740994)"); n != 2 {
			t.Fatalf("comparison mutated target, affected=%d", n)
		}
	}
	apply := func(sql string) int64 {
		var n int64
		for _, line := range strings.Split(sql, "\n") {
			if line != "" && !strings.HasPrefix(line, "--") {
				n += exec(line)
			}
		}
		return n
	}
	if cfg.Engine == "mysql" {
		// Named time zones require optional system tables on MySQL.
		if cellAt(query(writer.SessionID, "SELECT IF(CONVERT_TZ('2026-11-01 06:30:00','+00:00','America/New_York') IS NULL,'missing','available')"), 0, 0) == "available" {
			exec("SET SESSION time_zone = 'America/New_York'")
			if apply(result.SQL) != 0 || apply(result.Deletes) != 0 {
				t.Fatal("ambiguous TIMESTAMP allowed changes during DST fallback")
			}
			if got := cellAt(query(writer.SessionID, "SELECT @@SESSION.time_zone"), 0, 0); got != "America/New_York" {
				t.Fatal("generated SQL changed the editor session", got)
			}
			t.Log("ambiguous DST writes and deletes refused")
		}
		exec("SET SESSION time_zone = '+00:00'")
	}
	setLabel("并发写入")
	if apply(result.SQL) != 1 || apply(result.Deletes) != 0 {
		t.Fatal("stale-row guards failed")
	}
	setLabel("原文")
	if apply(result.SQL) != 1 || apply(result.Deletes) != 1 || apply(result.SQL) != 0 || apply(result.Deletes) != 0 {
		t.Fatal("sync SQL was not guarded")
	}
	if got := cellAt(query(writer.SessionID, "SELECT "+quote("order")+" FROM "+names[1]+" WHERE "+quote("id")+"=-499"), 0, 0); got != "O'Reilly; -- 新" {
		t.Fatal("literal round trip", got)
	}
	if cfg.Engine == "mysql" && cellAt(query(writer.SessionID, "SELECT count(*) FROM "+names[1]+" WHERE UNIX_TIMESTAMP("+quote("stamp")+")=1793514600.123"), 0, 0) != "2" {
		t.Fatal("UTC timestamp round trip failed")
	}
}
