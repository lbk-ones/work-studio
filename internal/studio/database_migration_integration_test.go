package studio

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

func migrationTestStudio(t *testing.T, hosts []string) (*Studio, string) {
	t.Helper()
	s, node, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, FileAccess: true, MaxSessions: 8, AllowedHosts: hosts})
	return s, node
}

func TestDatabaseMigrationEmbedded(t *testing.T) {
	if os.Getenv("WORK_STUDIO_DATABASE_E2E") != "1" {
		t.Skip("set WORK_STUDIO_DATABASE_E2E=1 for H2/SQLite migration")
	}
	s, node := migrationTestStudio(t, nil)
	local := agentruntime.LocalDatabaseID
	h2 := databaseServerSpec{Engine: "h2", User: "sa", Password: p.ID()}
	sqlite := databaseServerSpec{Engine: "sqlite"}
	t.Run("H2-SQLite", func(t *testing.T) { testMigrationPair(t, s, local, node, h2, sqlite, "success") })
	t.Run("SQLite-H2", func(t *testing.T) { testMigrationPair(t, s, node, local, sqlite, h2, "success") })
	t.Run("SQLite-conflict", func(t *testing.T) { testMigrationPair(t, s, node, local, h2, sqlite, "conflict") })
	t.Run("H2-cancel", func(t *testing.T) { testMigrationPair(t, s, local, node, h2, h2, "cancel") })
	t.Run("H2-late-precision-loss", func(t *testing.T) { testMigrationPair(t, s, node, local, h2, h2, "precision") })
}

// Only the explicitly supplied disposable server instances are used here.
// Tables have random names, and all fixtures are dropped after each test.
func TestDatabaseMigrationServer(t *testing.T) {
	var hosts []string
	load := func(engine string) databaseServerSpec {
		raw := os.Getenv("WORK_STUDIO_DATABASE_MIGRATION_" + strings.ToUpper(engine))
		if raw == "" {
			t.Skip("requires both disposable MySQL and PostgreSQL migration fixture settings")
		}
		var cfg databaseServerSpec
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatal(err)
		}
		if cfg.Engine != engine || cfg.ReadOnly || cfg.Probe != "" {
			t.Skip("requires writable disposable MySQL and PostgreSQL instances")
		}
		hosts = append(hosts, net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)))
		return cfg
	}
	mysql, pg := load("mysql"), load("postgresql")
	s, node := migrationTestStudio(t, hosts)
	local := agentruntime.LocalDatabaseID
	t.Run("mysql-repeated-hour", func(t *testing.T) {
		_, conn := connectTestDatabase(t, s, node, mysql)
		ctx := t.Context()
		defer s.DatabaseClose(ctx, conn.SessionID)
		run := func(q p.DBRequest) (p.DBResponse, error) {
			return s.DatabaseRun(ctx, conn.SessionID, q)
		}
		query := func(sql string) p.DBResponse {
			t.Helper()
			r, err := run(p.DBRequest{Action: "query", SQL: sql})
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		if cellAt(query("SELECT IF(CONVERT_TZ('2026-11-01 06:30:00','+00:00','America/New_York') IS NULL,'missing','available')"), 0, 0) != "available" {
			t.Skip("requires optional MySQL named time zones")
		}
		name := "ws_dst_" + p.ID()[:12]
		query("CREATE TEMPORARY TABLE " + name + " (stamp TIMESTAMP(6) NOT NULL) ENGINE=InnoDB")
		query("SET SESSION time_zone = 'America/New_York'")
		if _, err := run(p.DBRequest{Action: "begin"}); err != nil {
			t.Fatal(err)
		}
		insert := "INSERT INTO " + name + " VALUES (FROM_UNIXTIME(1793511000.123456)),(FROM_UNIXTIME(1793514600.123456))"
		count := "SELECT COUNT(DISTINCT UNIX_TIMESTAMP(stamp)) FROM " + name
		query(insert)
		if cellAt(query(count), 0, 0) != "1" {
			t.Fatal("fixture did not reproduce the repeated hour")
		}
		if err := mysqlPrivateWriterUTC(run); err != nil {
			t.Fatal(err)
		}
		query(insert)
		if r := query(count); !r.InTransaction || cellAt(r, 0, 0) != "2" {
			t.Fatal("private writer did not preserve both instants")
		}
		if _, err := run(p.DBRequest{Action: "rollback"}); err != nil || cellAt(query(count), 0, 0) != "0" {
			t.Fatal("session time zone change committed rows", err)
		}
	})
	t.Run("postgres-partition-trigger", func(t *testing.T) {
		_, conn := connectTestDatabase(t, s, local, pg)
		ctx := t.Context()
		defer s.DatabaseClose(ctx, conn.SessionID)
		run := func(q p.DBRequest) (p.DBResponse, error) {
			return s.DatabaseRun(ctx, conn.SessionID, q)
		}
		sql := func(statement string) p.DBResponse {
			t.Helper()
			result, err := run(p.DBRequest{Action: "query", SQL: statement})
			if err != nil {
				t.Fatal(err)
			}
			return result
		}
		// All objects are session-local and disappear on close.
		parent := "ws_routes_" + p.ID()[:12]
		child, leaf := parent+"_child", parent+"_leaf"
		sql("CREATE TEMP TABLE " + parent + " (id int, body text, vec tsvector) PARTITION BY RANGE(id)")
		sql("CREATE TEMP TABLE " + child + " PARTITION OF " + parent + " DEFAULT PARTITION BY RANGE(id)")
		sql("CREATE TEMP TABLE " + leaf + " PARTITION OF " + child + " DEFAULT")
		ns := sql("SELECT nspname FROM pg_catalog.pg_namespace WHERE oid=pg_catalog.pg_my_temp_schema()")
		table := DatabaseRowTable{Table: parent, Schema: cellAt(ns, 0, 0)}
		if _, err := migrationRelation(run, "postgresql", table, true, ""); err != nil {
			t.Fatal("plain partitioned table rejected", err)
		}
		sibling := parent + "_sibling"
		sql("CREATE TEMP TABLE " + sibling + " PARTITION OF " + parent + " FOR VALUES FROM (100) TO (200)")
		for _, pair := range []struct {
			from, to string
			overlap  bool
		}{
			{parent, leaf, true}, {leaf, parent, true}, {child, leaf, true}, {leaf, child, true},
			{leaf, leaf, true}, {leaf, sibling, false}, {sibling, child, false}, {child, sibling, false},
		} {
			table.Table = pair.from
			source, err := migrationRelation(run, "postgresql", table, false, "")
			if err != nil {
				t.Fatal(err)
			}
			table.Table = pair.to
			_, err = migrationRelation(run, "postgresql", table, true, source.ID)
			if (err != nil) != pair.overlap || err != nil && !strings.Contains(err.Error(), "分区包含") {
				t.Fatalf("%s to %s overlap=%v: %v", pair.from, pair.to, pair.overlap, err)
			}
			if _, err = migrationRelation(run, "postgresql", table, true, "other-db:"+source.ID); err != nil {
				t.Fatal("same oid in a different database rejected", err)
			}
		}
		table.Table = parent
		sql("CREATE TRIGGER ws_doc BEFORE INSERT ON " + leaf + " FOR EACH ROW EXECUTE FUNCTION pg_catalog.tsvector_update_trigger(vec,'pg_catalog.english',body)")
		if _, err := migrationRelation(run, "postgresql", table, true, ""); err == nil || !strings.Contains(err.Error(), "触发器") {
			t.Fatal("partition trigger not detected", err)
		}
		if _, err := migrationRelation(run, "postgresql", table, false, ""); err != nil {
			t.Fatal("read-only source rejected", err)
		}
		table.Table = parent + "_base"
		sql("CREATE TEMP TABLE " + table.Table + " (id int primary key)")
		sql("CREATE TEMP TABLE " + table.Table + "_child () INHERITS (" + table.Table + ")")
		if _, err := migrationRelation(run, "postgresql", table, false, ""); err == nil || !strings.Contains(err.Error(), "继承") {
			t.Fatal("source inheritance scope not checked", err)
		}
		if _, err := migrationRelation(run, "postgresql", table, true, ""); err != nil {
			t.Fatal("inserts into the ordinary parent should remain local", err)
		}
	})
	t.Run("local-MySQL-to-agent-Postgres", func(t *testing.T) { testMigrationPair(t, s, local, node, mysql, pg, "success") })
	t.Run("postgres-fixed-char", func(t *testing.T) { testMigrationPair(t, s, local, node, pg, pg, "success") })
	t.Run("agent-Postgres-to-local-MySQL", func(t *testing.T) { testMigrationPair(t, s, node, local, pg, mysql, "success") })
	t.Run("agent-MySQL-to-local-Postgres", func(t *testing.T) { testMigrationPair(t, s, node, local, mysql, pg, "conflict") })
	t.Run("local-Postgres-to-agent-MySQL", func(t *testing.T) { testMigrationPair(t, s, local, node, pg, mysql, "cancel") })
}

func testMigrationPair(t *testing.T, s *Studio, leftRoute, rightRoute string, left, right databaseServerSpec, scenario string) {
	ctx := t.Context()
	const total = 1031
	const base = int64(9007199254740993)
	req := DatabaseMigrationRequest{Mode: "atomic", BatchSize: 128, Mapping: []DatabaseMigrationField{
		{"label", "txt"}, {"src_id", "dst_id"}, {"binary_col", "data_col"},
	}}
	fullTypes := left.Engine != "sqlite" && right.Engine != "sqlite"
	fixed := left.Engine == "postgresql" && right.Engine == "postgresql"
	zoned := left.Engine == "postgresql" && right.Engine == "mysql" || left.Engine == "mysql" && right.Engine == "postgresql"
	if fullTypes {
		req.Mapping = append(req.Mapping, DatabaseMigrationField{"amount", "price"}, DatabaseMigrationField{"created", "stamp"})
	}
	if zoned {
		req.Mapping = append(req.Mapping, DatabaseMigrationField{"observed", "event_time"})
	}
	if scenario == "conflict" {
		req.BatchSize = 4
	}
	run := func(id, sql string) p.DBResponse {
		t.Helper()
		r, err := s.DatabaseRun(ctx, id, p.DBRequest{Action: "query", SQL: sql, Timeout: 30})
		if err != nil {
			t.Fatalf("fixture %.90s: %v", sql, err)
		}
		return r
	}
	var targetName, editor string
	var tq func(string) string
	var sourceName, sourceEditor string
	for i, cfg := range []databaseServerSpec{left, right} {
		file := cfg.Engine == "sqlite" || cfg.Engine == "h2"
		if file {
			cfg.Database = "mig-" + p.ID()
		}
		route := []string{leftRoute, rightRoute}[i]
		profile, writer := connectTestDatabase(t, s, route, cfg)
		table := DatabaseRowTable{Catalog: writer.Catalog, Schema: writer.Schema, Table: "ws_mig_" + p.ID()[:12]}
		if cfg.Engine == "mysql" && table.Catalog == "" {
			table.Catalog = cfg.Database
		}
		if cfg.Engine == "postgresql" && table.Schema == "" {
			table.Schema = "public"
		}
		if cfg.Engine == "sqlite" {
			table.Catalog, table.Schema = "main", ""
		}
		if cfg.Engine == "h2" {
			table.Catalog, table.Schema = "", "PUBLIC"
		}
		name, q := databaseTargetName(cfg.Engine, "", table.object())
		keyType, blob, bytes, stamp := "BIGINT PRIMARY KEY", "VARBINARY(20)", "X'0001ff'", "TIMESTAMP(3)"
		if cfg.Engine == "postgresql" {
			blob, bytes = "BYTEA", "decode('0001ff','hex')"
		}
		if cfg.Engine == "mysql" {
			stamp = "DATETIME(3)"
		}
		if cfg.Engine == "sqlite" {
			keyType, blob = "INTEGER PRIMARY KEY ON CONFLICT REPLACE", "BLOB"
		}
		labelType := " VARCHAR(128)"
		if fixed {
			labelType = " CHAR(24)"
		}
		fields := []string{q("src_id") + " " + keyType, q("label") + labelType, q("binary_col") + " " + blob}
		if i == 1 {
			fields = []string{q("dst_id") + " " + keyType, q("data_col") + " " + blob, q("txt") + labelType, q("extra") + " INTEGER NOT NULL DEFAULT 7"}
		}
		if fullTypes {
			amount, created := "amount", "created"
			if i == 1 {
				amount, created = "price", "stamp"
			}
			amountType := " DECIMAL(24,6)"
			if i == 1 && scenario == "precision" {
				amountType = " DECIMAL(24,3)"
			}
			fields = append(fields, q(amount)+amountType, q(created)+" "+stamp)
		}
		if zoned {
			typ := "TIMESTAMPTZ(6)"
			if cfg.Engine == "mysql" {
				typ = "TIMESTAMP(6) NULL"
				run(writer.SessionID, "SET SESSION time_zone = '+00:00'")
			}
			fields = append(fields, q([]string{"observed", "event_time"}[i])+" "+typ)
		}
		partition := ""
		if i == 1 && fixed {
			partition = " PARTITION BY RANGE (" + q("dst_id") + ")"
		}
		run(writer.SessionID, "CREATE TABLE "+name+" ("+strings.Join(fields, ",")+")"+partition)
		if !file {
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				conn, err := s.DatabaseOpen(ctx, profile.ID)
				if err != nil {
					t.Error(err)
					return
				}
				defer s.DatabaseClose(ctx, conn.SessionID)
				if _, err = s.DatabaseRun(ctx, conn.SessionID, p.DBRequest{Action: "query", SQL: "DROP TABLE " + name}); err != nil {
					t.Error(err)
				}
			})
		}
		if partition != "" {
			run(writer.SessionID, "CREATE TABLE "+q(table.Schema)+"."+q(table.Table+"_leaf")+" PARTITION OF "+name+" DEFAULT")
		}
		if i == 0 {
			var rows []string
			for j := range total {
				label := "'O''Reilly 用户'"
				if j == 1 {
					label = "NULL"
				}
				if j == 2 {
					label = "''"
				}
				body := fmt.Sprintf("(%d,%s,%s", base+int64(j), label, bytes)
				if fullTypes {
					value := "9007199254740993.123456"
					if scenario == "precision" && j < 509 {
						value = "9007199254740993.123000"
					}
					body += "," + value + ",'2025-02-03 14:25:36.123'"
				}
				if zoned {
					epoch := []string{"1793511000.123456", "1793514600.123456"}[j%2]
					if cfg.Engine == "mysql" {
						body += ",FROM_UNIXTIME(" + epoch + ")"
					} else {
						body += ",pg_catalog.to_timestamp(" + epoch + ")"
					}
				}
				rows = append(rows, body+")")
			}
			run(writer.SessionID, "INSERT INTO "+name+" VALUES "+strings.Join(rows, ","))
			req.SourceProfileID, req.Source = profile.ID, table
			if !file {
				sourceEditor, sourceName = writer.SessionID, name
			}
		} else {
			targetName, tq = name, q
			rowID := int64(7)
			if scenario == "conflict" {
				rowID = base + 6
			}
			run(writer.SessionID, "INSERT INTO "+name+" ("+q("dst_id")+","+q("txt")+") VALUES ("+strconv.FormatInt(rowID, 10)+",'保留')")
			req.TargetProfileID, req.Target = profile.ID, table
		}
		if i == 1 || file {
			if err := s.DatabaseClose(ctx, writer.SessionID); err != nil {
				t.Fatal(err)
			}
		}
		if i == 1 {
			profile.Production = true
			var err error
			profile, err = s.DatabaseSave(ctx, DatabaseSettings{Profile: profile})
			if err != nil {
				t.Fatal(err)
			}
			if !file {
				opened, err := s.DatabaseOpen(ctx, profile.ID)
				if err != nil {
					t.Fatal(err)
				}
				editor = opened.SessionID
				defer s.DatabaseClose(ctx, editor)
				if zoned && right.Engine == "mysql" {
					run(editor, "SET SESSION time_zone = '+04:30'")
				}
				if _, err = s.DatabaseRun(ctx, editor, p.DBRequest{Action: "begin"}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	inspect := func(table *DatabaseRowTable, profile string) {
		conn, err := s.DatabaseInspect(ctx, profile)
		if err != nil {
			t.Fatal(err)
		}
		table.SessionID = conn.SessionID
		t.Cleanup(func() { _ = s.DatabaseClose(context.Background(), conn.SessionID) })
	}
	inspect(&req.Source, req.SourceProfileID)
	inspect(&req.Target, req.TargetProfileID)
	parentLocks := func() string {
		return cellAt(run(editor, "SELECT COUNT(*) FROM pg_catalog.pg_locks WHERE relation='"+targetName+"'::regclass AND mode='ShareUpdateExclusiveLock' AND granted"), 0, 0)
	}
	preview := func() {
		t.Helper()
		sample, err := s.DatabaseMigrationPreview(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if !sample.More || !sample.Production || len(sample.Rows) != 5 || *sample.Rows[0][1] != "9007199254740993" || sample.Rows[1][0] != nil || *sample.Rows[2][0] != "" || !strings.EqualFold(*sample.Rows[0][2], "0x0001ff") {
			t.Fatal("invalid preview", sample)
		}
		if zoned && right.Engine == "mysql" && !strings.Contains(strings.Join(sample.Warnings, " "), "UTC") {
			t.Fatal("missing UTC writer warning")
		}
		if fixed && (!strings.Contains(strings.Join(sample.Warnings, " "), "SHARE UPDATE EXCLUSIVE") || parentLocks() != "0") {
			t.Fatal("partition lock applied during preview or warning missing")
		}
		req.Confirmed, req.Token, req.ConfirmTable = true, sample.Token, req.Target.Table
	}
	reject := func(bad DatabaseMigrationRequest) {
		t.Helper()
		if r, err := s.DatabaseMigrate(ctx, bad, nil); err == nil || r.Committed != 0 || r.Rows != 0 || r.Status != "failed" {
			t.Fatal("unsafe migration", r, err)
		}
	}
	if scenario == "success" {
		wrong := req
		wrong.TargetProfileID = req.SourceProfileID
		if _, err := s.DatabaseMigrationPreview(ctx, wrong); err == nil {
			t.Fatal("substituted profile accepted")
		}
		preview()
		wrong = req
		wrong.ConfirmTable = "other"
		reject(wrong)
		reject(req)
		preview()
		wrong = req
		wrong.Mode = "batch"
		reject(wrong)
		if sourceEditor != "" {
			preview()
			run(sourceEditor, "ALTER TABLE "+sourceName+" ADD COLUMN newly_added_col INT")
			reject(req)
		}
	}
	preview()
	var events int
	parentChecked := false
	result, err := s.DatabaseMigrate(ctx, req, func(v DatabaseMigrationProgress) {
		if v.SessionID != req.Source.SessionID {
			t.Error("private writer ID exposed")
		}
		events++
		if fixed && !parentChecked && v.Rows > 0 && v.Status == "running" {
			if parentLocks() != "1" {
				t.Error("partition routing could change while inserting")
			}
			parentChecked = true
		}
		if scenario == "cancel" && v.Rows > 0 && v.Status == "running" {
			if v.TargetClosed {
				s.DatabaseStopTransfer(v.SessionID)
			} else {
				s.DatabaseStopTransfer(req.Target.SessionID)
			}
		}
	})
	if events < 3 {
		t.Fatal("missing transfer progress", result, err)
	}
	if fixed && (!parentChecked || parentLocks() != "0") {
		t.Fatal("partition lock was not checked or not released", result, err)
	}
	count := int64(1)
	switch scenario {
	case "success":
		if err != nil || result.Committed != total || result.Status != "completed" || result.Outcome != "committed" {
			t.Fatal(result, err)
		}
		count += total
		reject(req)
	case "conflict":
		if err == nil || result.Committed != 0 || result.Rows != 4 || result.Outcome != "rolledBack" {
			t.Fatal("atomic conflict", result, err)
		}
		if result.TargetClosed {
			inspect(&req.Target, req.TargetProfileID)
		}
		req.Mode = "batch"
		preview()
		result, err = s.DatabaseMigrate(ctx, req, nil)
		if err == nil || result.Committed != 4 || result.Outcome != "partial" {
			t.Fatal("batch conflict", result, err)
		}
		count += 4
	case "cancel":
		if err == nil || result.Rows < 1 || result.Committed != 0 || result.Status != "cancelled" || result.Outcome != "rolledBack" {
			t.Fatal("cancellation", result, err)
		}
	case "precision":
		if err == nil || !strings.Contains(err.Error(), "510 行") || result.Rows != 384 || result.Committed != 0 || result.Outcome != "rolledBack" {
			t.Fatal("late precision check", result, err)
		}
	}
	// The append worker has been closed and reservations released before
	// the UI can observe completion, even on failed/canceled batches.
	g := s.agents
	g.mu.Lock()
	_, sourceLink, _ := g.findDatabase(req.Source.SessionID)
	targetLink := g.sessions[rightRoute]
	if rightRoute == agentruntime.LocalDatabaseID {
		targetLink = g.localDB
	}
	for _, link := range []*agentSession{sourceLink, targetLink} {
		if link == nil {
			t.Error("missing transfer route")
			continue
		}
		for id, handle := range link.databases {
			if handle.profileID != req.SourceProfileID && handle.profileID != req.TargetProfileID {
				continue
			}
			if handle.transfer != nil || len(handle.active) != 0 || id != sourceEditor && id != editor && id != req.Source.SessionID && (id != req.Target.SessionID || result.TargetClosed) {
				t.Error("migration session or reservation leaked")
			}
		}
	}
	g.mu.Unlock()
	if editor != "" {
		if !run(editor, "SELECT 1").InTransaction {
			t.Fatal("editor transaction disturbed")
		}
		if zoned && right.Engine == "mysql" && cellAt(run(editor, "SELECT @@SESSION.time_zone"), 0, 0) != "+04:30" {
			t.Fatal("editor time zone changed")
		}
		if _, err = s.DatabaseRun(ctx, editor, p.DBRequest{Action: "rollback"}); err != nil {
			t.Fatal(err)
		}
	} else {
		writer, err := s.DatabaseOpen(ctx, req.TargetProfileID)
		if err != nil {
			t.Fatal(err)
		}
		defer s.DatabaseClose(ctx, writer.SessionID)
		editor = writer.SessionID
	}
	if got := cellAt(run(editor, "SELECT COUNT(*) FROM "+targetName), 0, 0); got != strconv.FormatInt(count, 10) {
		t.Fatal("target count", got, count)
	}
	if got := cellAt(run(editor, "SELECT COUNT(*) FROM "+targetName+" WHERE "+tq("txt")+"='保留'"), 0, 0); got != "1" {
		t.Fatal("existing row replaced")
	}
	if scenario == "success" {
		label := tq("txt")
		if fixed {
			label = "CAST(" + label + " AS text)"
		}
		cols := label + "," + tq("data_col") + "," + tq("extra")
		if fullTypes {
			cols += "," + tq("price") + "," + tq("stamp")
		}
		got := run(editor, "SELECT "+cols+" FROM "+targetName+" WHERE "+tq("dst_id")+"=9007199254740993")
		if cellAt(got, 0, 0) != "O'Reilly 用户" || !strings.EqualFold(cellAt(got, 0, 1), "0x0001ff") || cellAt(got, 0, 2) != "7" {
			t.Fatal("mapped values lost")
		}
		if fullTypes && (cellAt(got, 0, 3) != "9007199254740993.123456" || !strings.Contains(cellAt(got, 0, 4), "14:25:36.123")) {
			t.Fatal("lost precision", cellAt(got, 0, 3), cellAt(got, 0, 4))
		}
		if zoned {
			expr := "EXTRACT(EPOCH FROM " + tq("event_time") + ")"
			if right.Engine == "mysql" {
				expr = "UNIX_TIMESTAMP(" + tq("event_time") + ")"
			}
			got := run(editor, "SELECT COUNT(*) FROM "+targetName+" WHERE "+expr+"=1793514600.123456")
			if cellAt(got, 0, 0) != strconv.Itoa(total/2) {
				t.Fatal("lost distinct timestamps in a repeated hour", cellAt(got, 0, 0))
			}
		}
	}
}
