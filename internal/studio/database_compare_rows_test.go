package studio

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	p "work-studio/pkg/agentprotocol"
)

func compareRowFixture() (DatabaseRowComparison, [2]p.DBResponse) {
	req := DatabaseRowComparison{
		Source: DatabaseRowTable{SessionID: "source", Catalog: "main", Schema: "public", Table: "from"},
		Target: DatabaseRowTable{SessionID: "target", Catalog: "main", Schema: "public", Table: "to"},
		Limit:  5000,
	}
	var meta [2]p.DBResponse
	for i, side := range []DatabaseRowTable{req.Source, req.Target} {
		meta[i] = p.DBResponse{ReadOnly: true, SessionID: side.SessionID, WorkerID: "pinned", Columns: []p.DBColumn{
			{Name: "ID", Type: "BIGINT", JDBCType: -5, PrimaryKey: true},
			{Name: "name", Type: "VARCHAR", JDBCType: 12, Size: 256, Nullable: true},
		}}
	}
	return req, meta
}

func rowString(v string) *string { return &v }

func TestCompareRowsRejectIncompleteStreams(t *testing.T) {
	for _, fault := range []string{
		"complete", "duplicate", "unsorted", "null", "invalid", "truncated", "short row", "empty tail", "no cursor", "replaced cursor",
		"transaction", "read-only lost", "connection lost", "worker changed", "column drift", "schema drift", "canceled", "over limit",
	} {
		t.Run(fault, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req, meta := compareRowFixture()
			if fault == "over limit" {
				req.Limit = 1
			}
			var sides [2]*compareCursor
			var released []string
			for i, table := range []DatabaseRowTable{req.Source, req.Target} {
				described := false
				read := func(op context.Context, id string, q p.DBRequest) (p.DBResponse, error) {
					if id != table.SessionID {
						t.Fatalf("wrong session %q", id)
					}
					r := meta[i]
					switch q.Action {
					case "describe":
						if described && fault == "schema drift" && i == 1 {
							r.Columns = append([]p.DBColumn(nil), r.Columns...)
							r.Columns[1].Generated = true
						}
						described = true
					case "export":
						if !strings.HasPrefix(q.SQL, "SELECT ") || q.Limit != rowComparePageSize {
							t.Fatal("invalid read", q)
						}
						r.Rows = [][]*string{{rowString("1"), rowString(id)}}
						r.Cursor, r.More = id+"-cursor", true
						if i == 1 && fault == "no cursor" {
							r.Cursor = ""
						}
					case "fetch":
						if q.Cursor != id+"-cursor" {
							t.Fatal(q.Cursor)
						}
						r.Rows = [][]*string{{rowString("2"), nil}}
						if i == 0 {
							switch fault {
							case "duplicate":
								r.Rows[0][0] = rowString("1")
							case "unsorted":
								r.Rows[0][0] = rowString("-1")
							case "null":
								r.Rows[0][0] = nil
							case "invalid":
								r.Rows[0][0] = rowString("123x")
							case "truncated":
								r.Truncated = true
							case "short row":
								r.Rows[0] = r.Rows[0][:1]
							case "empty tail":
								r.Rows = nil
							case "replaced cursor":
								r.More, r.Cursor = true, "unexpected"
							case "transaction":
								r.InTransaction = true
							case "read-only lost":
								r.ReadOnly = false
							case "connection lost":
								r.Lost = true
							case "worker changed":
								r.WorkerID = "other"
							case "column drift":
								r.Columns = append([]p.DBColumn(nil), r.Columns...)
								r.Columns[0].Type = "INT"
							case "canceled":
								cancel()
								return p.DBResponse{}, context.Canceled
							}
						}
					case "release":
						if op.Err() != nil {
							t.Error("canceled release")
						}
						released = append(released, q.Cursor)
					default:
						t.Fatal("unexpected action", q.Action)
					}
					return r, nil
				}
				sides[i] = &compareCursor{ctx: ctx, read: read, table: table, label: table.SessionID}
			}
			result, err := compareDatabaseRows("mysql", req, sides, nil)
			if fault == "complete" {
				if err != nil || result.Equal != 1 || result.Different != 1 || len(released) > 0 || result.SQL == "" {
					t.Fatal("complete", err, result, released)
				}
				return
			}
			if err == nil || !reflect.DeepEqual(result, DatabaseRowComparisonResult{}) {
				t.Fatal("partial result leaked", result, err)
			}
			if fault == "canceled" && len(released) != 2 || fault == "replaced cursor" && len(released) != 3 {
				t.Fatal("missing release", released)
			}
		})
	}
}

// Isolate the merge from JDBC and transport costs. The fixture supplies
// already decoded pages, exactly as DatabaseRun does.
func BenchmarkDatabaseCompareRows(b *testing.B) {
	req, meta := compareRowFixture()
	req.Limit = 100000
	rows := make([][]*string, req.Limit)
	for i := range rows {
		rows[i] = []*string{rowString(strconv.Itoa(i)), nil}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		var sides [2]*compareCursor
		for i, table := range []DatabaseRowTable{req.Source, req.Target} {
			offset := 0
			read := func(_ context.Context, id string, q p.DBRequest) (p.DBResponse, error) {
				r := meta[i]
				if q.Action == "export" || q.Action == "fetch" {
					end := min(offset+q.Limit, len(rows))
					r.Rows = rows[offset:end]
					if end < len(rows) {
						r.More, r.Cursor = true, id
					}
					offset = end
				}
				return r, nil
			}
			sides[i] = &compareCursor{ctx: b.Context(), table: table, read: read}
		}
		if r, err := compareDatabaseRows("mysql", req, sides, nil); err != nil || r.Equal != req.Limit {
			b.Fatal(r, err)
		}
	}
}

func TestCompareRowsNumbers(t *testing.T) {
	ordered := []string{"-18446744073709551615", "-9007199254740993", "-100.01", "-100", "-99.9999999999999999999", "-0.0001", "0", "0.001", "1.2345", "10", "9007199254740992", "9007199254740993", "18446744073709551615"}
	for i, a := range ordered {
		if !validRowNumber(a, false) {
			t.Error(a)
		}
		for j, b := range ordered {
			cmp := compareRowNumbers(a, b)
			if i < j && cmp >= 0 || i == j && cmp != 0 || i > j && cmp <= 0 {
				t.Fatalf("%q compared with %q = %d", a, b, cmp)
			}
		}
	}
	for _, s := range []string{"-0", "000", "-00.0000"} {
		if compareRowNumbers(s, "0.0") != 0 {
			t.Error(s)
		}
	}
	if compareRowNumbers("0001.010", "1.01") != 0 || validRowNumber("1.0", true) {
		t.Fatal("decimal normalization")
	}
	for _, bad := range []string{"", "-", "-1.", "0; DELETE", "01e2", "+1", "NaN", "Infinity", "2.1.2", " 1"} {
		if validRowNumber(bad, false) {
			t.Error(bad)
		}
	}
}

func TestCompareRowsPostgresFixedCharacter(t *testing.T) {
	for _, tc := range []struct {
		engine, typ string
		trim        bool
	}{
		{"postgresql", "bpchar", true}, {"postgresql", "CHAR", true}, {"postgresql", "CHARACTER", true},
		{"postgresql", "VARCHAR", false}, {"postgresql", "text", false}, {"h2", "CHAR", false}, {"mysql", "CHAR", false},
	} {
		req, meta := compareRowFixture()
		req.Keys = []string{"name", "ID"}
		req.Filters = []DatabaseRowFilter{{Column: "name", Operator: "=", Value: "客户\t  "}}
		for i := range meta {
			meta[i].Columns[1].Type = tc.typ
		}
		plan, err := planRowComparison(tc.engine, req, meta)
		if err != nil {
			t.Fatal(err)
		}
		field := plan.fields[1]
		wantProjection, wantFilter := field.quoted, "客户\t  "
		if tc.trim {
			wantProjection = "CAST(" + field.quoted + " AS text)"
			wantFilter = "客户\t"
		}
		if got := plan.projection(field); got != wantProjection || *plan.params[0] != wantFilter || req.Filters[0].Value != "客户\t  " {
			t.Fatal(tc, got, *plan.params[0])
		}
	}
}

func TestCompareRowsPlan(t *testing.T) {
	for _, engine := range []string{"mysql", "postgresql", "h2"} {
		req, meta := compareRowFixture()
		req.Keys = []string{"name", "ID"}
		req.Source.Table = "t.01\"quoted`x"
		req.Filters = []DatabaseRowFilter{{"name", "=", "a' OR 1=1 --"}, {"ID", ">", "9007199254740993"}}
		meta[1].Columns[0], meta[1].Columns[1] = meta[1].Columns[1], meta[1].Columns[0]
		plan, err := planRowComparison(engine, req, meta)
		if err != nil {
			t.Fatal(err)
		}
		sql := plan.selectSQL(0)
		binary := map[string]string{"mysql": "AS BINARY", "postgresql": "convert_to", "h2": "STRINGTOUTF8"}[engine]
		quote := map[string]string{"mysql": "``x", "postgresql": "\"\"quoted", "h2": "\"\"quoted"}[engine]
		if !strings.Contains(sql, quote) || !strings.Contains(sql, binary) || strings.Contains(sql, " OR ") ||
			strings.Count(sql, "?") != 2 || !strings.HasSuffix(sql, "LIMIT 5001") ||
			!reflect.DeepEqual(plan.paramTypes, []string{"VARCHAR", "DECIMAL"}) ||
			*plan.params[0] != req.Filters[0].Value || *plan.params[1] != req.Filters[1].Value || plan.noSQL != "" {
			t.Fatal(engine, sql, plan)
		}
	}
	invalid := []func(*DatabaseRowComparison, *[2]p.DBResponse){
		func(r *DatabaseRowComparison, m *[2]p.DBResponse) { m[1].Columns = m[1].Columns[:1] },
		func(r *DatabaseRowComparison, m *[2]p.DBResponse) { m[0].Columns[1].Size++ },
		func(r *DatabaseRowComparison, m *[2]p.DBResponse) { m[0].Columns[1].Name = "ID" },
		func(r *DatabaseRowComparison, m *[2]p.DBResponse) { m[0].Columns[0].PrimaryKey = false },
		func(r *DatabaseRowComparison, m *[2]p.DBResponse) {
			m[0].Columns[1].Type = "FLOAT"
			m[1].Columns[1].Type = "FLOAT"
		},
		func(r *DatabaseRowComparison, m *[2]p.DBResponse) { r.Keys = []string{"name", "name"} },
		func(r *DatabaseRowComparison, m *[2]p.DBResponse) { r.Keys = []string{"ID", "missing"} },
		func(r *DatabaseRowComparison, m *[2]p.DBResponse) {
			r.Filters = []DatabaseRowFilter{{"name", "=", "Alice"}}
		},
		func(r *DatabaseRowComparison, m *[2]p.DBResponse) {
			r.Filters = []DatabaseRowFilter{{"ID", "= 1 OR 1=", "1"}}
		},
		func(r *DatabaseRowComparison, m *[2]p.DBResponse) {
			r.Filters = []DatabaseRowFilter{{"ID", "=", "1; DROP"}}
		},
		func(r *DatabaseRowComparison, m *[2]p.DBResponse) { r.Source.Catalog = "" },
	}
	for i, bad := range invalid {
		req, meta := compareRowFixture()
		bad(&req, &meta)
		if _, err := planRowComparison("mysql", req, meta); err == nil {
			t.Errorf("accepted invalid case %d", i)
		}
	}
}

func TestCompareRowsSQLSafety(t *testing.T) {
	for _, engine := range []string{"mysql", "postgresql", "h2"} {
		req, meta := compareRowFixture()
		plan, err := planRowComparison(engine, req, meta)
		if err != nil {
			t.Fatal(err)
		}
		id, old, newValue := rowString("9007199254740993"), rowString("before"), rowString("O'Reilly")
		update, err := plan.statement([]*string{id, newValue}, []*string{id, old})
		if err != nil || !strings.Contains(update, "O''Reilly") || !strings.Contains(update, "before") || !strings.Contains(update, "9007199254740993") || !strings.Contains(update, " WHERE ") {
			t.Error(engine, err, update)
		}
		remove, err := plan.statement(nil, []*string{id, nil})
		if err != nil || !strings.Contains(remove, " IS NULL") || !strings.HasPrefix(remove, "DELETE FROM ") {
			t.Error(remove, err)
		}
		insert, err := plan.statement([]*string{id, rowString("a\\'\n;DELETE --")}, nil)
		if err != nil || strings.Count(insert, "\n") != 1 || !strings.Contains(insert, " LEFT JOIN ") || !strings.Contains(insert, " IS NULL;") {
			t.Error(engine, insert, err)
		}
		if engine == "mysql" && !strings.Contains(insert, "CONVERT(X'") {
			t.Error("mysql literal depends on SQL mode", insert)
		}
		for _, kind := range []string{"decimal", "bit", "bytes", "integer", "uuid", "bool", "epoch"} {
			if _, err := plan.literal(compareField{kind: kind}, rowString("1'); DELETE")); err == nil {
				t.Error(engine, kind)
			}
		}
		req.Keys = []string{"name"}
		plan, err = planRowComparison(engine, req, meta)
		if err != nil || plan.noSQL == "" {
			t.Fatal("unconstrained destination", err)
		}
		meta[1].Indexes = []p.DBIndex{{Unique: true, Name: "u", Columns: []string{"name"}}}
		plan, err = planRowComparison(engine, req, meta)
		if err != nil || plan.noSQL != "" {
			t.Fatal("unique candidate", err)
		}
		if _, err := plan.statement([]*string{rowString("1"), old}, []*string{id, old}); err == nil {
			t.Error("primary key update generated")
		}
		meta[1].Columns[0].Generated = true
		if plan, err = planRowComparison(engine, req, meta); err != nil || plan.noSQL == "" {
			t.Fatal("generated column", err)
		}
	}
}

func TestCompareRowsEpochGuards(t *testing.T) {
	req, meta := compareRowFixture()
	for _, side := range meta {
		side.Columns[1].Type = "TIMESTAMP"
	}
	plan, err := planRowComparison("mysql", req, meta)
	if err != nil {
		t.Fatal(err)
	}
	id := rowString("10")
	first := []*string{id, rowString("1793511000.123456")}
	second := []*string{id, rowString("1793514600.123456")}
	empty := []*string{id, nil}
	var result DatabaseRowComparisonResult
	diff := newRowDifferences(plan, &result)
	diff.record(first, second)
	diff.record(second, nil)
	diff.record(nil, first)
	diff.finish()
	for _, script := range []string{result.SQL, result.Deletes} {
		if !strings.Contains(script, "UTC") || strings.Contains(script, "SET SESSION") ||
			!strings.Contains(script, "UNIX_TIMESTAMP(FROM_UNIXTIME(1793511000.123456)) = 1793511000.123456") {
			t.Fatal("missing timestamp guard or unexpected session change", script)
		}
	}
	if strings.Count(result.SQL, "UNIX_TIMESTAMP(FROM_UNIXTIME(1793514600.123456)) = 1793514600.123456") != 2 {
		t.Fatal("not all old/new timestamp values were checked", result.SQL)
	}
	if sql, err := plan.statement(empty, nil); err != nil || strings.Contains(sql, "FROM_UNIXTIME") {
		t.Fatal("NULL timestamp should not be converted", sql, err)
	}
}

func TestCompareRowsBounds(t *testing.T) {
	req, meta := compareRowFixture()
	plan, err := planRowComparison("mysql", req, meta)
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{3, 64000} {
		var result DatabaseRowComparisonResult
		diff := newRowDifferences(plan, &result)
		large := rowString("a" + strings.Repeat("长", size/3))
		count := 1200
		if size > 3 {
			count = 20
		}
		for i := range count {
			id := rowString(strconv.Itoa(i))
			left, right := []*string{id, large}, []*string{id, nil}
			diff.record(left, right)
			diff.record(left, nil)
			diff.record(nil, right)
		}
		diff.finish()
		if result.Different != count || result.SourceOnly != count || result.TargetOnly != count || len(result.Preview) != min(count, rowSampleCount)*3 ||
			result.SQL != "" || result.Deletes != "" || result.SQLDisabled == "" || diff.writes.Len() != 0 || diff.deletes.Len() != 0 {
			t.Fatalf("incorrectly bounded %d, preview %d, %q", size, len(result.Preview), result.SQLDisabled)
		}
		field := result.Preview[0].Fields[0]
		if !utf8.ValidString(*field.Source) || len(*field.Source) > 387 || field.Clipped != (size > 3) {
			t.Fatal(field)
		}
	}
}

func TestCompareRowsUniqueProof(t *testing.T) {
	for _, tc := range []struct {
		engine string
		rows   [][]*string
		valid  bool
	}{
		{"mysql", [][]*string{{rowString("u"), rowString("name")}, {rowString("u"), nil}}, false},
		{"mysql", [][]*string{{rowString("u"), rowString("name")}}, true},
		{"postgresql", [][]*string{{rowString("pk"), rowString("ID")}}, false},
		{"postgresql", [][]*string{{rowString("compound"), rowString("name")}, {rowString("compound"), rowString("ID")}}, false},
		{"postgresql", [][]*string{{rowString("u"), rowString("name")}}, true},
	} {
		req, meta := compareRowFixture()
		req.Keys = []string{"name"}
		plan, err := planRowComparison(tc.engine, req, meta)
		if err != nil {
			t.Fatal(err)
		}
		cur := compareCursor{ctx: t.Context(), table: req.Target, plan: plan, read: func(ctx context.Context, id string, q p.DBRequest) (p.DBResponse, error) {
			if q.Action != "query" || len(q.Params) != 2 || *q.Params[1] != req.Target.Table || (tc.engine == "postgresql" && !strings.Contains(q.SQL, "x.indpred IS NULL AND x.indexprs IS NULL")) {
				return p.DBResponse{}, fmt.Errorf("bad catalog query %+v", q)
			}
			return p.DBResponse{ReadOnly: true, SessionID: id, Rows: tc.rows}, nil
		}}
		if ok, err := cur.verifyUnique(); err != nil || ok != tc.valid {
			t.Error(tc.engine, tc.valid, ok, err)
		}
	}
}
