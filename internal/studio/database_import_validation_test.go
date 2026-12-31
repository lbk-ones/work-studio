package studio

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	"work-studio/internal/dbfile"
	p "work-studio/pkg/agentprotocol"
)

func TestDatabaseImportDecimalPrecision(t *testing.T) {
	for _, typ := range []struct {
		engine, name string
		code         int
	}{
		{"h2", "DECIMAL", 3}, {"h2", "NUMERIC", 2}, {"postgresql", "numeric", 2},
		{"highgo", "numeric", 2}, {"mysql", "DECIMAL", 3}, {"mysql", "DECIMAL UNSIGNED", 3},
		{"yashandb", "NUMBER", 2},
	} {
		t.Run(typ.engine+"/"+typ.name, func(t *testing.T) {
			column := p.DBColumn{Name: "amount", Type: typ.name, JDBCType: typ.code, Size: 5, Scale: new(2)}
			checks := databaseImportChecks(typ.engine, []p.DBColumn{column}, []string{"", "amount"})
			row := []*string{new("skipped"), nil}
			if err := checks.validate(row, 9); err != nil {
				t.Fatal("NULL", err)
			}
			for _, v := range []string{"0", "-0.000", "-0.000e-4", "+1.2300", "0001.23000e+000", ".00123e+3", "1e-2", "99999e-2", "999.", "100e-4", "999.9900", "1.23e2", "1e-" + strings.Repeat("0", 1000) + "2"} {
				row[1] = &v
				if err := checks.validate(row, 9); err != nil {
					t.Fatalf("valid value %q: %v", v, err)
				}
			}
			row[1] = new("-1.20e+2")
			if err := checks.validate(row, 9); (err != nil) != (typ.name == "DECIMAL UNSIGNED") {
				t.Fatal("signed value", err)
			}
			for _, v := range []string{"1.235", "1e-3", "1.001", "1.01e3", "1000", ".000001", "1e1234567890123456789012345", "1e-1234567890123456789012345", "1.1e", "1.1x", "."} {
				row[1] = &v
				if err := checks.validate(row, 9); err == nil || !strings.Contains(err.Error(), "第 9 行") || !strings.Contains(err.Error(), "amount") {
					t.Fatalf("invalid %q: %v", v, err)
				}
			}
			row[1] = new("12300e-4")
			if n := testing.AllocsPerRun(100, func() { _ = checks.validate(row, 9) }); n != 0 {
				t.Fatal("allocations per valid row", n)
			}
		})
	}
	for _, tc := range []struct {
		size, scale int
		good, bad   string
	}{
		{25, 6, "9007199254740993123.4567890", "9007199254740993123.4567891"},
		{2, 2, ".12", "1"},
		{8, 0, "123.000", "1.1"},
		{8, 0, "123e2", "100000000"},
	} {
		col := p.DBColumn{Name: "amount", Type: "numeric", JDBCType: 2, Size: tc.size, Scale: &tc.scale}
		checks := databaseImportChecks("postgresql", []p.DBColumn{col}, []string{"amount"})
		if checks.validate([]*string{&tc.good}, 1) != nil || checks.validate([]*string{&tc.bad}, 1) == nil ||
			checks.validate([]*string{new("NaN")}, 1) != nil {
			t.Errorf("numeric(%d,%d)", tc.size, tc.scale)
		}
	}
}

func TestDatabaseImportDeclaredTimeScale(t *testing.T) {
	for _, tc := range []struct {
		engine, name string
		code         int
	}{
		{"h2", "TIME", 92}, {"h2", "TIMESTAMP", 93}, {"h2", "TIME WITH TIME ZONE", 2013}, {"h2", "TIMESTAMP WITH TIME ZONE", 2014},
		{"postgresql", "timetz", 92}, {"postgresql", "timestamptz", 93}, {"highgo", "time", 92}, {"highgo", "timestamp", 93},
		{"mysql", "TIME", 92}, {"mysql", "DATETIME", 93}, {"mysql", "TIMESTAMP", 93},
	} {
		for _, scale := range []int{0, 3, 6} {
			column := p.DBColumn{Name: "stamp", Type: tc.name, JDBCType: tc.code, Scale: &scale}
			checks := databaseImportChecks(tc.engine, []p.DBColumn{column}, []string{"stamp"})
			stamp := "12:34:56." + strings.Repeat("1", scale)
			if tc.code == 93 || tc.code == 2014 {
				stamp = "2025-03-21 " + stamp
			}
			var offset string
			if tc.code >= 2013 || strings.HasSuffix(tc.name, "tz") {
				offset = "+08:00"
			}
			good, bad := stamp+"00"+offset, stamp+"01"+offset
			if checks.validate([]*string{&good}, 1) != nil || checks.validate([]*string{&bad}, 1) == nil {
				t.Errorf("%s %s(%d)", tc.engine, tc.name, scale)
			}
		}
	}
}

func TestDatabaseImportUncertainPrecision(t *testing.T) {
	for _, tc := range []struct {
		engine, typ string
		code, size  int
		scale       *int
	}{
		{"postgresql", "numeric", 2, 0, new(0)}, {"highgo", "numeric", 2, 131089, new(0)},
		{"postgresql", "numeric", 2, 5, nil}, {"postgresql", "numeric", 2, 5, new(-1)}, {"postgresql", "numeric", 2, 5, new(6)},
		{"yashandb", "NUMBER", 2, 0, new(-127)}, {"mysql", "DOUBLE", 8, 10, new(2)}, {"mysql", "DECIMAL", 8, 10, new(2)},
		{"h2", "DECFLOAT", 2, 10, new(0)}, {"h2", "NUMERIC", 2, 100001, new(0)},
		{"sqlite", "DECIMAL", 3, 5, new(2)}, {"sqlserver", "DECIMAL", 3, 5, new(2)},
		{"mysql", "DATETIME", 93, 19, nil}, {"mysql", "TIMESTAMP", 93, 19, new(-1)}, {"postgresql", "time", 92, 15, new(7)},
		{"h2", "TIMESTAMP", 93, 30, new(10)}, {"h2", "DATE", 93, 19, new(0)}, {"mysql", "TIME", 93, 19, new(0)},
		{"sqlite", "TIME", 92, 8, new(0)}, {"sqlserver", "DATETIME", 93, 19, new(0)},
	} {
		column := p.DBColumn{Name: "field", Type: tc.typ, JDBCType: tc.code, Size: tc.size, Scale: tc.scale}
		checks := databaseImportChecks(tc.engine, []p.DBColumn{column}, []string{"field"})
		if err := checks.validate([]*string{new("123456789.123456789")}, 1); err != nil {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	col := p.DBColumn{Name: "amount", Type: "DECIMAL UNSIGNED", JDBCType: 3, Size: 10}
	checks := databaseImportChecks("mysql", []p.DBColumn{col}, []string{"amount"})
	for _, v := range []string{"-0.00", "1.123456789", "1e-20"} {
		if err := checks.validate([]*string{&v}, 1); err != nil {
			t.Fatal("missing scale", err)
		}
	}
	if checks.validate([]*string{new("-1e-20")}, 1) == nil {
		t.Fatal("unsigned sign lost when scale absent")
	}
}

func TestDatabaseImportPrecisionH2(t *testing.T) {
	s, _ := localJDBCStudio(t)
	ctx := t.Context()
	_, c := connectTestDatabase(t, s, agentruntime.LocalDatabaseID, databaseServerSpec{Engine: "h2", Database: ":memory:", User: "sa"})
	run := func(sql string) p.DBResponse {
		t.Helper()
		r, err := s.DatabaseRun(ctx, c.SessionID, p.DBRequest{Action: "query", SQL: sql})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	run("CREATE TABLE EXACT_DATA (AMOUNT DECIMAL(5,2), STAMP TIMESTAMP(0), CLOCK TIME(3), FRACTION NUMERIC(20, 6), Z TIMESTAMP(6) WITH TIME ZONE)")
	table := p.DBObject{Type: "TABLE", Name: "EXACT_DATA", Schema: "PUBLIC"}
	desc, err := s.DatabaseRun(ctx, c.SessionID, p.DBRequest{Action: "describe", Table: table.Name, Schema: table.Schema, ObjectType: "TABLE"})
	if err != nil {
		t.Fatal(err)
	}
	for _, col := range desc.Columns {
		if col.Scale == nil {
			t.Fatal("missing scale", col)
		}
		t.Logf("%s %s JDBC=%d size=%d scale=%d", col.Name, col.Type, col.JDBCType, col.Size, *col.Scale)
	}
	// All three values round silently when assigned to these column types.
	raw := run("SELECT CAST(1.235 AS DECIMAL(5,2)), CAST(TIMESTAMP '2025-03-21 14:15:16.5' AS TIMESTAMP(0)), CAST(TIME '12:34:56.1236' AS TIME(3))")
	if cellAt(raw, 0, 0) != "1.24" || cellAt(raw, 0, 1) != "2025-03-21 14:15:17" || cellAt(raw, 0, 2) != "12:34:56.124" {
		t.Fatal("changed H2 precision behaviour", raw.Rows)
	}
	imp := DatabaseImport{SessionID: c.SessionID, Table: table, Mode: "atomic", BatchSize: 3,
		Mapping: []string{"AMOUNT", "STAMP", "CLOCK", "FRACTION", "Z"}}
	opt := dbfile.Options{Format: "csv", Header: true}
	path := filepath.Join(t.TempDir(), "precision.csv")
	good := "12300e-4,2025-03-21 14:15:16.000,12:34:56.1230,9007199254740.12345600,2025-03-21 14:15:16.000001+08:00"
	for i, bad := range []string{"1.235", "2025-03-21 14:15:16.5", "12:34:56.1236", "9007199254740.1234567", "2025-03-21 14:15:16.0000001+08:00", ""} {
		last := strings.Split(good, ",")
		if bad != "" {
			last[i] = bad
		}
		data := strings.Join(imp.Mapping, ",") + "\n" + strings.Repeat(good+"\n", 8) + strings.Join(last, ",")
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		src, _, err := PreviewDatabaseFile(path, opt)
		if err != nil {
			t.Fatal(err)
		}
		result, err := s.DatabaseImport(ctx, src, imp, nil)
		if bad != "" {
			if err == nil || !strings.Contains(err.Error(), "第 9 行") || !strings.Contains(err.Error(), imp.Mapping[i]) ||
				!strings.Contains(err.Error(), "已回滚") || cellAt(run("SELECT COUNT(*) FROM EXACT_DATA"), 0, 0) != "0" {
				t.Fatalf("expected row 9 %s rollback: %v", imp.Mapping[i], err)
			}
		} else if err != nil || result.Rows != 9 {
			t.Fatal("valid scientific values and trailing zeroes rejected", result, err)
		}
	}
	recovered := run("SELECT COUNT(*) FROM EXACT_DATA WHERE AMOUNT=1.23 AND FRACTION=9007199254740.123456 AND STAMP=TIMESTAMP '2025-03-21 14:15:16' AND CLOCK=TIME '12:34:56.123' AND Z=TIMESTAMP WITH TIME ZONE '2025-03-21 14:15:16.000001+08:00'")
	if cellAt(recovered, 0, 0) != "9" {
		t.Fatal("precision loss on valid import")
	}
}

func TestDatabaseYashanImportChecks(t *testing.T) {
	columns := []p.DBColumn{
		{Name: "NOTE", Type: "VARCHAR2", JDBCType: 12, Nullable: true},
		{Name: "D", Type: "DATE", JDBCType: 93},
		{Name: "STAMP", Type: "TIMESTAMP", JDBCType: 93, Scale: new(3)},
		{Name: "SECONDS", Type: "TIMESTAMP", JDBCType: 93, Scale: new(0)},
		{Name: "AMOUNT", Type: "NUMBER", JDBCType: 2, Scale: new(0)},
	}
	mapping := []string{"", "STAMP", "NOTE", "D", "SECONDS", "AMOUNT"}
	checks := databaseImportChecks("yashandb", columns, mapping)
	row := []*string{new(""), new("2026-01-01 00:00:00.123000"), new(" "), new("2025-03-21 14:15:16.000"), new("2026-01-01 00:00:00"), new("9007199254740993")}
	if err := checks.validate(row, 1); err != nil {
		t.Fatal(err)
	}
	if err := checks.validate(make([]*string, len(mapping)), 2); err != nil {
		t.Fatal("SQL NULL should reach the database unchanged", err)
	}
	if columns[1].Scale != nil {
		t.Fatal("validator modified shared metadata")
	}
	for _, bad := range []struct {
		index int
		value string
	}{
		{1, "2026-01-01 00:00:00.123001"}, {2, ""}, {3, "2025-03-21 14:15:16.5"}, {4, "2026-01-01 00:00:00.01"},
	} {
		invalid := append([]*string(nil), row...)
		invalid[bad.index] = &bad.value
		err := checks.validate(invalid, 301)
		if err == nil || !strings.Contains(err.Error(), "第 301 行") || !strings.Contains(err.Error(), mapping[bad.index]) {
			t.Fatalf("column %s: %v", mapping[bad.index], err)
		}
	}
	if got, ok := databaseImportType("yashandb", columns[1]); !ok || got != "DATE" {
		t.Fatalf("YashanDB must retain DATE for the JDBC second-precision guard, got %s", got)
	}
	if got, ok := databaseImportType("oracle", columns[1]); !ok || got != "TIMESTAMP" {
		t.Fatalf("changed Oracle timestamp mapping: %s", got)
	}
	if n := testing.AllocsPerRun(100, func() { _ = checks.validate(row, 1) }); n != 0 {
		t.Fatal("validating a row allocated", n)
	}
}

func TestDatabaseYashanImportAfterPreview(t *testing.T) {
	const stamp = "2025-03-21 14:15:16"
	columns := []p.DBColumn{
		{Name: "D", Type: "DATE", JDBCType: 93, Scale: new(6)},
		{Name: "NOTE", Type: "VARCHAR2", JDBCType: 12, Nullable: true},
		{Name: "STAMP", Type: "TIMESTAMP", JDBCType: 93, Scale: new(3)},
	}
	req := DatabaseImport{Table: p.DBObject{Name: "EVENTS", Type: "TABLE"}, Mapping: []string{"NOTE", "STAMP", "D"}, Mode: "current"}
	batch, indexes, err := databaseInsert("yashandb", "", req, columns)
	if err != nil {
		t.Fatal(err)
	}
	plan := databaseInsertPlan{request: batch, indexes: indexes, checks: databaseImportChecks("yashandb", columns, req.Mapping)}
	for _, format := range []string{"xlsx", "json", "csv"} {
		for i, bad := range []string{"", stamp + ".1234", stamp + ".1"} {
			t.Run(format+"/"+req.Mapping[i], func(t *testing.T) {
				opt := dbfile.Options{Format: format, Header: true}
				var buf bytes.Buffer
				writer, err := dbfile.NewWriter(&buf, req.Mapping, opt)
				if err != nil {
					t.Fatal(err)
				}
				row := []*string{nil, new(stamp + ".123"), new(stamp)}
				for n := range 9 {
					if n == 8 {
						row[i] = &bad
					}
					if err = writer.Write(row); err != nil {
						t.Fatal(err)
					}
				}
				if err = writer.Finish(); err != nil {
					t.Fatal(err)
				}
				open := func() *dbfile.Reader {
					reader, err := dbfile.NewReader(bytes.NewReader(buf.Bytes()), opt)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = reader.Close() })
					return reader
				}
				var preview DatabasePreview
				if err = preview.sample(t.Context(), open()); err != nil || len(preview.Rows) != 8 || preview.Rows[0][0] != nil {
					t.Fatal("unexpected preview or NULL conversion", err)
				}
				// The ninth row must fail while still buffered. Stop at EOF
				// without flushing any JDBC batch even if validation regresses.
				reader := open()
				err = (&databaseTransfer{}).writeRows(t.Context(), req, plan, func() ([]*string, error) {
					values, err := reader.Read()
					if err != nil {
						return nil, errors.New("reached end of file without rejecting row 9")
					}
					return values, nil
				})
				if err == nil || !strings.Contains(err.Error(), "第 9 行") || !strings.Contains(err.Error(), req.Mapping[i]) {
					t.Fatalf("expected row 9 validation before first batch: %v", err)
				}
			})
		}
	}
}

func TestDatabaseDMImportChecks(t *testing.T) {
	columns := []p.DBColumn{
		{Name: "stamp", JDBCType: 93, Scale: new(3)},
		{Name: "amount", JDBCType: 3, Scale: new(3)},
		{Name: "no_scale", JDBCType: 92},
	}
	checks := databaseImportChecks("dm", columns, []string{"amount", "no_scale", "stamp"})
	if len(checks) != 1 {
		t.Fatal("expected one time precision check")
	}
	row := []*string{new("1.2345"), new("12:30:01.12345"), new("2025-12-31 23:59:59.9999")}
	if err := checks.validate(row, 21); err == nil || !strings.Contains(err.Error(), "第 21 行") || !strings.Contains(err.Error(), "stamp") {
		t.Fatal("missing DM time precision check", err)
	}
}

func TestDatabaseGaussImportChecks(t *testing.T) {
	columns := []p.DBColumn{
		{Name: "clock", Type: "timetz", JDBCType: 92, Scale: new(0)},
		{Name: "stamp", Type: "timestamptz", JDBCType: 93, Scale: new(3)},
		{Name: "d", Type: "datea", JDBCType: 93, Scale: new(0)},
		{Name: "qty", Type: "numeric", JDBCType: 2, Scale: new(3)},
	}
	for _, engine := range []string{"opengauss", "gaussdb"} {
		checks := databaseImportChecks(engine, columns, []string{"d", "clock", "stamp", "qty"})
		if len(checks) != 2 {
			t.Fatal(engine, "expected checks for timetz and timestamptz only")
		}
		row := []*string{new("2024-02-29 12:13:14 AD"), new("12:13:14.000+08"), new("2024-02-29 12:13:14.123000Z"), new("1.2345")}
		if err := checks.validate(row, 1); err != nil {
			t.Fatal(engine, err)
		}
		row[2] = new("2024-02-29 12:13:14.123001+08:00")
		if err := checks.validate(row, 2); err == nil || !strings.Contains(err.Error(), "stamp") {
			t.Fatal(engine, "expected millisecond precision check", err)
		}
		row[1] = new("12:13:14.100+08")
		if err := checks.validate(row, 3); err == nil || !strings.Contains(err.Error(), "clock") {
			t.Fatal(engine, "expected whole-second precision check", err)
		}
	}
}

func TestDatabaseGaussImportBits(t *testing.T) {
	columns := []p.DBColumn{
		{Name: "bits", Type: "bit", Size: 5},
		{Name: "flag", Type: "bool", Size: 1},
		{Name: "varbits", Type: "VARBIT", Size: 6},
		{Name: "unbounded", Type: "bit varying"},
	}
	mapping := []string{"", "varbits", "flag", "bits", "unbounded"}
	for _, engine := range []string{"opengauss", "gaussdb"} {
		checks := databaseImportChecks(engine, columns, mapping)
		skipped, binary, flag, fixed := "x", "000011", "true", "01010"
		row := []*string{&skipped, &binary, &flag, &fixed, &binary}
		if err := checks.validate(row, 1); err != nil {
			t.Fatal(engine, err)
		}
		if err := checks.validate(make([]*string, len(row)), 2); err != nil {
			t.Fatal(engine, "NULL", err)
		}
		for _, bad := range []struct {
			index int
			value string
		}{{1, "0000000"}, {1, "12"}, {3, "0101"}, {3, "000011"}, {3, "false"}, {4, "01 "}} {
			copyRow := append([]*string(nil), row...)
			copyRow[bad.index] = &bad.value
			err := checks.validate(copyRow, 19)
			if err == nil || !strings.Contains(err.Error(), "第 19 行") || !strings.Contains(err.Error(), mapping[bad.index]) {
				t.Fatalf("%s %s width or alphabet validation: %v", engine, mapping[bad.index], err)
			}
		}
	}
	if len(databaseImportChecks("sqlserver", columns, mapping)) != 0 {
		t.Fatal("SQL Server BIT is a boolean")
	}
}
