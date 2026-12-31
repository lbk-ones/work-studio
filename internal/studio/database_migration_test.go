package studio

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"unicode/utf8"

	p "work-studio/pkg/agentprotocol"
)

func TestMigrationStopFromEitherSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, side := range []string{"source", "target"} {
			link := &agentSession{ctx: t.Context(), databases: map[string]*databaseHandle{"source": {}, "target": {}}}
			s := &Studio{agents: &agentConnections{localDB: link}}
			op := migrationOperation{studio: s, request: DatabaseMigrationRequest{
				Source: DatabaseRowTable{SessionID: "source"}, Target: DatabaseRowTable{SessionID: "target"}}}
			if err := op.reserve(t.Context()); err != nil {
				t.Fatal(err)
			}
			s.DatabaseStopTransfer(side)
			synctest.Wait()
			if op.sourceCursor.ctx.Err() == nil || op.targetCursor.ctx.Err() == nil {
				t.Errorf("stop from %s left a transfer active", side)
			}
			op.close()
			for _, h := range link.databases {
				if h.transfer != nil {
					t.Error("transfer still reserved")
				}
			}
		}
	})
}

func TestMigrationFieldConversions(t *testing.T) {
	two, three, six := 2, 3, 6
	numeric := p.DBColumn{Type: "NUMERIC", JDBCType: 2, Size: 21, Scale: &two}
	stamp := p.DBColumn{Type: "DATETIME", JDBCType: 93, Scale: &three}
	utc := p.DBColumn{Type: "TIMESTAMPTZ", JDBCType: 2014, Scale: &six}
	for _, tc := range []struct {
		engine, left, from string
		target             p.DBColumn
		input, output      string
	}{
		{"mysql", "postgresql", "bigint", p.DBColumn{Type: "BIGINT UNSIGNED"}, "18446744073709551615", "18446744073709551615"},
		{"mysql", "postgresql", "bigint", p.DBColumn{Type: "INT UNSIGNED"}, "-1", "!"},
		{"mysql", "postgresql", "bigint", p.DBColumn{Type: "BIGINT", AutoIncrement: true}, "0", "!"},
		{"postgresql", "mysql", "BIGINT UNSIGNED", p.DBColumn{Type: "int8"}, "18446744073709551615", "!"},
		{"postgresql", "mysql", "BIGINT UNSIGNED", p.DBColumn{Type: "int8"}, "9007199254740993", "9007199254740993"},
		{"postgresql", "mysql", "DECIMAL", numeric, "1234567890123456789.12000", "1234567890123456789.12000"},
		{"postgresql", "mysql", "DECIMAL", numeric, "1234567890123456789.12001", "!"},
		{"postgresql", "mysql", "DECIMAL", numeric, "12345678901234567891.1", "!"},
		{"postgresql", "mysql", "DECIMAL", p.DBColumn{Type: "int4"}, "-2147483648.000", "-2147483648"},
		{"postgresql", "mysql", "DECIMAL", p.DBColumn{Type: "int4"}, "1.100", "!"},
		{"postgresql", "mysql", "DECIMAL", p.DBColumn{Type: "int4"}, "1e6", "!"},
		{"postgresql", "mysql", "DECIMAL", p.DBColumn{Type: "int4"}, "1; DELETE", "!"},
		{"sqlite", "postgresql", "int8", p.DBColumn{Type: "INTEGER"}, "9223372036854775807", "9223372036854775807"},
		{"sqlite", "postgresql", "int8", p.DBColumn{Type: "INTEGER"}, "9223372036854775808", "!"},
		{"mysql", "postgresql", "varchar", p.DBColumn{Type: "VARCHAR", Size: 2}, "中😀", "中😀"},
		{"mysql", "postgresql", "varchar", p.DBColumn{Type: "VARCHAR", Size: 2}, "中😀文", "!"},
		{"postgresql", "sqlite", "TEXT", p.DBColumn{Type: "text"}, "a\x00b", "!"},
		{"postgresql", "mysql", "BINARY", p.DBColumn{Type: "bytea"}, "0011FF", "0x0011FF"},
		{"mysql", "postgresql", "bytea", p.DBColumn{Type: "BINARY", Size: 3}, "01", "!"},
		{"h2", "sqlite", "BLOB", p.DBColumn{Type: "BINARY VARYING", Size: 4}, "12z0", "!"},
		{"mysql", "postgresql", "TIMESTAMP", stamp, "2024-02-29 15:16:17.123000", "2024-02-29 15:16:17.123000"},
		{"mysql", "postgresql", "TIMESTAMP", stamp, "2024-02-29 15:16:17.123456", "!"},
		{"mysql", "postgresql", "TIMESTAMP", stamp, "2025-02-29 15:16:17", "!"},
		{"postgresql", "mysql", "TIMESTAMP", utc, "1704067200.123456", "2024-01-01T00:00:00.123456Z"},
		{"mysql", "postgresql", "TIMESTAMPTZ", p.DBColumn{Type: "TIMESTAMP", JDBCType: 93, Scale: &six}, "2024-01-01 00:00:00.123456", "1704067200.123456"},
		{"mysql", "postgresql", "TIMESTAMPTZ", p.DBColumn{Type: "TIMESTAMP", JDBCType: 93, Scale: &three}, "2024-01-01 00:00:00.123456", "!"},
		{"postgresql", "mysql", "tinyint", p.DBColumn{Type: "bool"}, "2", "!"},
		{"postgresql", "mysql", "TEXT", p.DBColumn{Type: "UUID"}, "not-a-uuid", "!"},
	} {
		f, err := planMigrationField(tc.left, tc.engine, p.DBColumn{Type: tc.from}, tc.target)
		if err != nil {
			t.Fatal(tc, err)
		}
		got, err := f.convert(&tc.input)
		if tc.output == "!" {
			if err == nil {
				t.Errorf("accepted invalid input %+v", tc)
			}
		} else if err != nil || got == nil || *got != tc.output {
			t.Errorf("failed conversion %+v: %v, %v", tc, got, err)
		}
	}
}

func TestMigrationPostgresFixedCharacter(t *testing.T) {
	const field = "\"label\""
	for _, from := range []string{"CHAR", "bpchar", "CHARACTER", "VARCHAR", "TEXT"} {
		f, err := planMigrationField("postgresql", "postgresql", p.DBColumn{Type: from}, p.DBColumn{Type: "CHAR", Size: 8})
		if err != nil {
			t.Fatal(err)
		}
		want := field
		if from != "VARCHAR" && from != "TEXT" {
			want = "CAST(" + field + " AS text)"
		}
		if got := migrationProjection("postgresql", f, field); got != want {
			t.Fatal(from, got)
		}
		if _, err := f.convert(new("a ")); err == nil {
			t.Fatal("target silently lost trailing space")
		}
	}
}

func TestMigrationPlan(t *testing.T) {
	req, meta := compareRowFixture()
	m := DatabaseMigrationRequest{Source: req.Source, Target: req.Target, BatchSize: 500, Mode: "atomic", Mapping: []DatabaseMigrationField{{"name", "name"}, {"ID", "ID"}}}
	src, dst := meta[0].Columns, meta[1].Columns
	m.Source.Table = "source ` table"
	m.Target.Table = "t\"x"
	plan, err := planDatabaseMigration(m, "mysql", "postgresql", src, dst)
	if err != nil || !strings.Contains(plan.sourceSQL, "source `` table") || !strings.Contains(plan.insert.SQL, `"t""x" ("name", "ID") VALUES (?, ?)`) ||
		plan.lockSQL != `LOCK TABLE "public"."t""x" IN ROW EXCLUSIVE MODE` ||
		plan.insert.Action != "batch" || !reflect.DeepEqual(plan.insert.ParamTypes, []string{"VARCHAR", "BIGINT"}) {
		t.Fatal(plan, err)
	}
	if _, err = plan.convertRow([]*string{nil, nil}, 9); err == nil || !strings.Contains(err.Error(), "第 9 行") {
		t.Error("NULL key", err)
	}
	for _, mapping := range [][]DatabaseMigrationField{nil, {{"name", "name"}}, {{"ID", "ID"}, {"name", "ID"}}, {{"ID", "ID"}, {"ID", "name"}}, {{"gone", "ID"}}} {
		bad := m
		bad.Mapping = mapping
		if _, err := planDatabaseMigration(bad, "mysql", "postgresql", src, dst); err == nil {
			t.Error(mapping)
		}
	}
	for _, mutate := range []func(*DatabaseMigrationRequest){
		func(q *DatabaseMigrationRequest) { q.BatchSize = 0 },
		func(q *DatabaseMigrationRequest) { q.BatchSize = 501 },
		func(q *DatabaseMigrationRequest) { q.Target.Schema = "" },
		func(q *DatabaseMigrationRequest) { q.Mode = "current" },
		func(q *DatabaseMigrationRequest) { q.Source.Table = "name\nDROP" },
	} {
		bad := m
		mutate(&bad)
		if _, err := planDatabaseMigration(bad, "mysql", "postgresql", src, dst); err == nil {
			t.Error("invalid migration", bad)
		}
	}
	generated := append([]p.DBColumn(nil), dst...)
	generated[0].Generated = true
	if _, err := planDatabaseMigration(m, "mysql", "postgresql", src, generated); err == nil {
		t.Error("generated target accepted")
	}
	sq, err := planDatabaseMigration(m, "sqlite", "sqlite", src, dst)
	if err != nil || !strings.HasPrefix(sq.insert.SQL, "INSERT OR ABORT INTO ") || !strings.Contains(sq.sourceSQL, "typeof(") {
		t.Fatal(sq, err)
	}
	if _, err = sq.convertRow([]*string{rowString("hi"), rowString("42"), rowString("text"), rowString("real")}, 3); err == nil {
		t.Error("SQLite storage class ignored")
	}
}

func TestMigrationPreviewFingerprintAndTruncation(t *testing.T) {
	req, meta := compareRowFixture()
	m := DatabaseMigrationRequest{Source: req.Source, Target: req.Target, Mode: "batch", BatchSize: 50, Mapping: []DatabaseMigrationField{{"ID", "ID"}, {"name", "name"}}}
	plan, err := planDatabaseMigration(m, "mysql", "postgresql", meta[0].Columns, meta[1].Columns)
	if err != nil {
		t.Fatal(err)
	}
	read := func(v string, truncated bool) (DatabaseMigrationPreview, string, error) {
		cursor := &compareCursor{ctx: t.Context(), table: m.Source, read: func(_ context.Context, id string, q p.DBRequest) (p.DBResponse, error) {
			if q.Action != "export" || !strings.HasSuffix(q.SQL, "LIMIT 6") {
				t.Fatal(q)
			}
			res := meta[0]
			res.Rows = [][]*string{{rowString("1"), &v}}
			res.Truncated = truncated
			return res, nil
		}}
		r := migrationReader{plan: plan, cursor: cursor}
		return r.sample(true)
	}
	prefix := strings.Repeat("用", 90)
	first, a, err := read(prefix+"A", false)
	if err != nil || !first.Clipped || !utf8.ValidString(*first.Rows[0][1]) {
		t.Fatal(first, err)
	}
	second, b, err := read(prefix+"B", false)
	if err != nil || a == b || !reflect.DeepEqual(first.Rows, second.Rows) {
		t.Fatal("hidden sample differences lost", err)
	}
	if _, _, err := read("partial", true); err == nil {
		t.Error("accepted truncated source")
	}
}

func TestMigrationTargetProof(t *testing.T) {
	profile := DatabaseProfile{ID: "saved", Engine: "mysql", Host: "old", AgentID: "node"}
	endpoint := databaseInspectionProfile{profile: profile, binding: "binding"}
	if !endpoint.matches(profile, "binding") || endpoint.matches(profile, "changed") {
		t.Fatal("agent route not bound")
	}
	profile.Host = "new"
	if endpoint.matches(profile, "binding") {
		t.Fatal("redirected target")
	}
	req := DatabaseMigrationRequest{Source: DatabaseRowTable{Table: "one"}, Target: DatabaseRowTable{Table: "two"}}
	if !migrationSameTarget(DatabaseProfile{Database: "a.mv.db"}, DatabaseProfile{Database: "A"}, req, "h2") {
		t.Fatal("same file")
	}
	for _, tc := range []struct {
		storage, mode, triggers string
		ok                      bool
	}{
		{"InnoDB", "STRICT_TRANS_TABLES", "0", true}, {"InnoDB", "STRICT_ALL_TABLES", "0", true},
		{"MyISAM", "STRICT_TRANS_TABLES", "0", false}, {"InnoDB", "STRICT_ALL_TABLES", "1", false}, {"InnoDB", "", "0", false},
	} {
		run := func(q p.DBRequest) (p.DBResponse, error) {
			if len(q.Params) != 2 || q.Action != "query" {
				t.Fatal(q)
			}
			return p.DBResponse{Rows: [][]*string{{rowString("server"), &tc.storage, &tc.mode, &tc.triggers}}}, nil
		}
		if _, err := migrationRelation(run, "mysql", req.Target, true, ""); (err == nil) != tc.ok {
			t.Error(tc, err)
		}
	}
}

func TestMigrationPrivateWriterUTC(t *testing.T) {
	for _, response := range []p.DBResponse{
		{}, {Rows: [][]*string{{nil}}}, {Rows: [][]*string{{rowString("SYSTEM")}}},
		{Rows: [][]*string{{rowString("+00:00")}}, Truncated: true},
		{Rows: [][]*string{{rowString("+00:00")}}, More: true},
		{Rows: [][]*string{{rowString("+00:00")}}, Cursor: "unfinished"},
	} {
		calls := 0
		err := mysqlPrivateWriterUTC(func(req p.DBRequest) (p.DBResponse, error) {
			calls++
			if req.Action != "query" || req.Timeout <= 0 || calls == 1 && req.SQL != "SET SESSION time_zone = '+00:00'" ||
				calls == 2 && req.SQL != "SELECT @@SESSION.time_zone" {
				t.Fatal("unexpected session statement", req)
			}
			return response, nil
		})
		if err == nil || calls != 2 {
			t.Fatal("unverified UTC session accepted", response)
		}
	}
}

func TestMigrationMySQLTimePrecision(t *testing.T) {
	cols := []p.DBColumn{{Name: "created", Type: "DATETIME", JDBCType: 93}}
	q := DatabaseRowTable{Table: "events", Catalog: "db"}
	run := func(r p.DBRequest) (p.DBResponse, error) {
		if len(r.Params) != 2 || *r.Params[1] != "events" || !strings.Contains(r.SQL, "DATETIME_PRECISION") {
			t.Fatal(r)
		}
		return p.DBResponse{Rows: [][]*string{{rowString("created"), rowString("3")}}}, nil
	}
	if err := migrationPrecision(run, "mysql", q, cols); err != nil || cols[0].Scale == nil || *cols[0].Scale != 3 {
		t.Error(err)
	}
	if err := migrationPrecision(func(p.DBRequest) (p.DBResponse, error) { return p.DBResponse{More: true}, nil }, "mysql", q, cols); err == nil {
		t.Error("partial precision metadata accepted")
	}
	for _, kind := range []string{"timestamp", "json", "time", "date"} {
		sql := migrationProjection("mysql", migrationField{fromKind: kind}, "col")
		if strings.Contains(sql, " SET ") {
			t.Error("read-only-incompatible SQL", sql)
		}
	}
}
