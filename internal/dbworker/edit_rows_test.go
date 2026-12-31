package dbworker

import (
	"errors"
	"strings"
	"testing"

	p "work-studio/pkg/agentprotocol"
)

func TestGridEditWireLimits(t *testing.T) {
	valid := p.DBGridEdit{SQL: "insert into t (a) values (?)", ParamTypes: []string{"INTEGER"}, Rows: [][]*string{{val("1")}}}
	if _, err := encodeCall(1, p.DBRequest{Action: "editRows", Edits: []p.DBGridEdit{valid}}); err != nil {
		t.Fatal(err)
	}
	oversized := valid
	oversized.Rows = make([][]*string, p.DatabasePageLimit)
	for i := range oversized.Rows {
		oversized.Rows[i] = valid.Rows[0]
	}
	wide := valid
	wide.ParamTypes = make([]string, 101)
	wide.Rows = make([][]*string, 1000)
	for i := range wide.Rows {
		wide.Rows[i] = make([]*string, 101)
	}
	for _, req := range []p.DBRequest{
		{Action: "query", Edits: []p.DBGridEdit{valid}},
		{Action: "editRows", SQL: valid.SQL, Edits: []p.DBGridEdit{valid}},
		{Action: "editRows", Edits: []p.DBGridEdit{oversized, valid}},
		{Action: "editRows", Edits: []p.DBGridEdit{{Rows: [][]*string{{nil}}}}},
		{Action: "editRows", Edits: []p.DBGridEdit{wide}},
		{Action: "editRows", Edits: []p.DBGridEdit{{}}},
	} {
		if _, err := encodeCall(1, req); !errors.Is(err, errFrame) {
			t.Errorf("unsafe edits accepted: %v", err)
		}
	}
}

// The partial JDBC driver fails rollback(savepoint) but not rollback().
// A conflicting second edit must never leave the first edit committable.
func testLostSavepoint(t *testing.T, s *Session) {
	run(t, s, p.DBRequest{Action: "begin"})
	run(t, s, p.DBRequest{Action: "query", SQL: "INSERT INTO T VALUES (1,'pending')"})
	bad := p.DBRequest{Action: "editRows", Table: "T", ExpectTransaction: true, Edits: []p.DBGridEdit{{
		SQL:        `INSERT INTO "T" (ID) VALUES (?)`,
		ParamTypes: []string{"INTEGER"},
		Rows:       [][]*string{{val("2")}, {val("1")}},
	}}}
	if r, err := s.Call(t.Context(), bad); err == nil || !r.InTransaction || !strings.Contains(err.Error(), "回滚") {
		t.Fatalf("missing failed rollback: %+v %v", r, err)
	}
	for _, req := range []p.DBRequest{{Action: "commit"}, {Action: "query", SQL: "INSERT INTO T VALUES (3,NULL)"}, bad} {
		if r, err := s.Call(t.Context(), req); err == nil || !r.InTransaction || r.SQLState != "25P02" {
			t.Fatalf("unsafe %s after failed rollback: %+v %v", req.Action, r, err)
		}
	}
	run(t, s, p.DBRequest{Action: "rollback"})
	if r := run(t, s, p.DBRequest{Action: "query", SQL: "SELECT * FROM T"}); len(r.Rows) != 0 {
		t.Fatalf("partial edit survived rollback: %+v", r)
	}
}

func testEditRows(t *testing.T, s *Session) {
	query := func(sql string) p.DBResponse {
		t.Helper()
		return run(t, s, p.DBRequest{Action: "query", SQL: sql})
	}
	query(`CREATE TABLE "draft_rows" ("id" INT PRIMARY KEY, "label" VARCHAR(30))`)
	query(`INSERT INTO "draft_rows" VALUES (1,NULL),(2,'keep'),(3,'remove')`)
	table := `"draft_rows"`
	if s.engine == "sqlite" {
		table = "`draft_rows`"
	}
	check := func(expected string) {
		t.Helper()
		rows := query(`SELECT "id","label" FROM "draft_rows" ORDER BY "id"`).Rows
		var actual string
		for _, row := range rows {
			actual += *row[0]
			if row[1] != nil {
				actual += *row[1]
			}
		}
		if actual != expected {
			t.Fatalf("expected %q, got %q", expected, actual)
		}
	}
	const original = "12keep3remove"
	update := p.DBGridEdit{
		SQL:        `UPDATE ` + table + ` SET "label" = ? WHERE "id" = ? AND "label" IS NULL`,
		ParamTypes: []string{"VARCHAR", "INTEGER"}, Rows: [][]*string{{val("new"), val("1")}},
	}
	remove := p.DBGridEdit{
		SQL:        `DELETE FROM ` + table + ` WHERE "id" = ? AND "label" = ?`,
		ParamTypes: []string{"INTEGER", "VARCHAR"}, Rows: [][]*string{{val("3"), val("remove")}},
	}
	add := p.DBGridEdit{
		SQL:        `INSERT INTO ` + table + ` ("id","label") VALUES (?,?)`,
		ParamTypes: []string{"INTEGER", "VARCHAR"}, Rows: [][]*string{{val("4"), nil}, {val("5"), val("x' OR 'y")}},
	}
	request := p.DBRequest{Action: "editRows", Table: "draft_rows", Edits: []p.DBGridEdit{update, remove, add}}
	expectFailure := func(r p.DBRequest, tx bool, message string) {
		t.Helper()
		res, err := s.Call(t.Context(), r)
		if err == nil || res.InTransaction != tx || !strings.Contains(err.Error(), message) {
			t.Fatalf("expected %q, transaction=%v, got %+v %v", message, tx, res, err)
		}
	}
	badTarget := request
	badTarget.Table = "other_table"
	expectFailure(badTarget, false, "目标表")
	bad := request
	bad.Edits = []p.DBGridEdit{update, {SQL: remove.SQL + "; COMMIT", ParamTypes: remove.ParamTypes, Rows: remove.Rows}}
	expectFailure(bad, false, "一条 SQL")
	bad.Edits = []p.DBGridEdit{{SQL: `DELETE FROM ` + table, Rows: [][]*string{{}}}}
	expectFailure(bad, false, "目标表")
	check(original)
	conflict := request
	stale := remove
	stale.Rows = [][]*string{{val("3"), val("changed")}}
	conflict.Edits = []p.DBGridEdit{update, stale, add}
	expectFailure(conflict, false, "第 2 条变更")
	check(original)
	conflictingInsert := add
	conflictingInsert.Rows = [][]*string{add.Rows[0], {val("2"), val("duplicate")}}
	bad.Edits = []p.DBGridEdit{update, remove, conflictingInsert}
	expectFailure(bad, false, "第 4 条变更")
	check(original)

	run(t, s, p.DBRequest{Action: "begin"})
	query(`INSERT INTO "draft_rows" VALUES (6,'pending')`)
	expectFailure(request, true, "原事务状态")
	conflict.ExpectTransaction = true
	expectFailure(conflict, true, "第 2 条变更")
	check(original + "6pending")
	request.ExpectTransaction = true
	if r := run(t, s, request); r.Affected != 4 || !r.InTransaction {
		t.Fatalf("manual: %+v", r)
	}
	check("1new2keep45x' OR 'y6pending")
	run(t, s, p.DBRequest{Action: "rollback"})
	check(original)
	expectFailure(request, false, "原事务状态")
	request.ExpectTransaction = false
	if r := run(t, s, request); r.Affected != 4 || r.InTransaction {
		t.Fatalf("automatic: %+v", r)
	}
	check("1new2keep45x' OR 'y")
}
