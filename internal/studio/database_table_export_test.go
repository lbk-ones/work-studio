package studio

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

func TestListExportTablesUsesFolderAndAllPages(t *testing.T) {
	var offsets []int
	tables, err := listExportTables("doris", "db.one", "external", func(req p.DBRequest) (p.DBResponse, error) {
		if req.Catalog != "db.one" || req.Schema != "external" || req.Search != "" || req.Table != "" ||
			req.ObjectType != "TABLE" || req.Action != "tables" || req.Limit <= 0 {
			t.Fatalf("unexpected listing request: %+v", req)
		}
		offsets = append(offsets, req.Offset)
		switch req.Offset {
		case 0:
			return p.DBResponse{More: true, Objects: []p.DBObject{
				{Type: "BASE TABLE", Name: "a.b"}, {Type: "VIEW", Name: "v"},
			}}, nil
		case 2:
			return p.DBResponse{More: true, Objects: []p.DBObject{{Type: "MATERIALIZED VIEW", Name: "mv"}}}, nil
		case 3:
			return p.DBResponse{Objects: []p.DBObject{
				{Type: "TABLE", Name: "A.B", Catalog: "db.one", Schema: "external"},
				{Type: "FOREIGN TABLE", Name: "other"},
			}}, nil
		}
		t.Fatalf("bad offset: %d", req.Offset)
		return p.DBResponse{}, nil
	})
	if err != nil || len(offsets) != 3 || len(tables) != 2 || tables[0].Name != "a.b" || tables[1].Name != "A.B" {
		t.Fatal(tables, offsets, err)
	}
	if got, _ := databaseTargetName("doris", "", tables[0]); got != "`external`.`db.one`.`a.b`" {
		t.Fatal(got)
	}
}

func TestListExportTablesRejectsIncompleteOrWrongScope(t *testing.T) {
	for _, page := range []p.DBResponse{
		{}, {More: true}, {Truncated: true},
		{Objects: []p.DBObject{{Name: "v", Type: "VIEW"}}},
		{Objects: []p.DBObject{{Name: "a", Type: "TABLE", Schema: "another"}}},
		{Objects: []p.DBObject{{Name: "a", Type: "TABLE", Catalog: "elsewhere"}}},
		{More: true, Objects: []p.DBObject{{Name: "a", Type: "TABLE"}}},
		{More: true, Objects: []p.DBObject{{Name: "v", Type: "VIEW"}}},
	} {
		n := 0
		_, err := listExportTables("postgresql", "app", "public", func(req p.DBRequest) (p.DBResponse, error) {
			n++
			if n > 2 {
				t.Fatal("listing did not terminate")
			}
			return page, nil
		})
		if err == nil {
			t.Fatal("invalid listing accepted", page)
		}
	}
}

func TestDatabaseExportTablesSQLite(t *testing.T) {
	s, _ := localJDBCStudio(t)
	ctx := t.Context()
	_, opened := connectTestDatabase(t, s, agentruntime.LocalDatabaseID, databaseServerSpec{
		Engine: "sqlite", DriverID: "sqlite@3.53.4.0", Database: "folder.sqlite",
	})
	id := opened.SessionID
	run := func(sql string) {
		t.Helper()
		if _, err := s.DatabaseRun(ctx, id, p.DBRequest{Action: "query", SQL: sql}); err != nil {
			t.Fatal(sql, err)
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "folder.sql")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	render := func(_ context.Context, out io.Writer, table p.DBObject, cols []p.DBColumn, rows [][]*string) error {
		if table.Catalog != "main" || table.Schema != "" || len(rows) == 0 || len(rows) > p.DatabasePageLimit {
			t.Fatal("wrong page", table, len(rows))
		}
		if table.Name == "a.items" && (len(cols) != 2 || !cols[1].Generated) ||
			table.Name == "b" && (len(cols) != 1 || cols[0].Name != "other") {
			t.Fatal("incorrect description", table, cols)
		}
		target, _ := databaseTargetName("sqlite", "", table)
		for _, row := range rows {
			if _, err := fmt.Fprintf(out, "INSERT INTO %s VALUES(%s);\n", target, *row[0]); err != nil {
				return err
			}
		}
		return nil
	}
	checkOriginal := func() {
		t.Helper()
		if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
			t.Fatal("previous file changed", err)
		}
		if files, _ := filepath.Glob(filepath.Join(dir, ".database-export-*")); len(files) != 0 {
			t.Fatal("temporary files leaked", files)
		}
	}
	if _, err := s.DatabaseExportTables(ctx, path, id, "main", "", render, nil); err == nil {
		t.Fatal("empty folder was accepted")
	}
	checkOriginal()
	const first = `CREATE TABLE "a.items"(id INTEGER, doubled INT AS (id * 2));`
	const second = `CREATE TABLE b(other INTEGER);`
	run(first)
	run(second)
	run("CREATE TABLE empty_table(id INTEGER)")
	run(`CREATE VIEW v AS SELECT * FROM "a.items"`)
	run(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<1001) INSERT INTO "a.items" SELECT i FROM n`)
	run("INSERT INTO b VALUES(1002)")
	for _, stop := range []bool{false, true} {
		fail := func(ctx context.Context, out io.Writer, table p.DBObject, cols []p.DBColumn, rows [][]*string) error {
			if table.Name == "b" {
				if stop {
					s.DatabaseStopTransfer(id)
				} else {
					return errors.New("render failed")
				}
			}
			return render(ctx, out, table, cols, rows)
		}
		_, err := s.DatabaseExportTables(ctx, path, id, "main", "", fail, nil)
		if err == nil || (stop && !errors.Is(err, context.Canceled)) || (!stop && !strings.Contains(err.Error(), `"b"`)) {
			t.Fatal("failure on second table", stop, err)
		}
		checkOriginal()
	}
	cli, _ := exec.LookPath("sqlite3")
	for _, write := range []DatabaseInsertRenderer{render, nil} {
		if write == nil && cli == "" {
			t.Log("sqlite3 unavailable, checked INSERT mode only")
			continue
		}
		var last DatabaseFileProgress
		got, err := s.DatabaseExportTables(ctx, path, id, "main", "", write, func(p DatabaseFileProgress) { last = p })
		if err != nil || got.TotalTables != 3 || got.Tables != 3 || last != got || write != nil && got.Rows != 1002 {
			t.Fatal("folder export", got, last, err)
		}
		data, err := os.ReadFile(path)
		if err != nil || bytes.Count(data, []byte("INSERT INTO")) != 1002 {
			t.Fatal("unexpected row count", err)
		}
		if cli != "" {
			cmd := exec.CommandContext(ctx, cli, "-batch", "-bail", "-init", os.DevNull, ":memory:")
			cmd.Stdin = io.MultiReader(strings.NewReader(first+second+"\n"), bytes.NewReader(data),
				strings.NewReader(`SELECT COUNT(*),MAX(doubled),(SELECT other FROM b) FROM "a.items";`))
			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != "1001|2002|1002" {
				t.Fatalf("round trip failed: %s %v", out, err)
			}
		}
	}
}

func TestDatabaseRenameLabels(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	v, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: DatabaseProfile{
		AgentID: agentruntime.LocalDatabaseID, Name: "before", Engine: "mysql", DriverID: "mysql@8.4.0", Host: "localhost", Port: 3306,
	}, Password: "saved secret"})
	if err != nil {
		t.Fatal(err)
	}
	secret := func() string {
		val, err := s.db.Model(databaseProfiles).Where("id", v.ID).Value("secret")
		if err != nil || val.String() == "" {
			t.Fatal("lost secret", err)
		}
		return val.String()
	}
	before := secret()
	if _, err := s.DatabaseRename(ctx, v.ID, "  ", "test"); err == nil {
		t.Fatal("blank name accepted")
	}
	if _, err := s.DatabaseRename(ctx, v.ID, "new", strings.Repeat("组", 67)); err == nil {
		t.Fatal("oversized group accepted")
	}
	saved, err := s.DatabaseRename(ctx, v.ID, " 新名称 ", " 测试 ")
	if err != nil || saved.Name != "新名称" || saved.Group != "测试" || !saved.HasPassword || saved.Host != v.Host {
		t.Fatal(saved, err)
	}
	if _, err := s.DatabaseRename(ctx, v.ID, saved.Name, " "); err != nil {
		t.Fatal(err)
	}
	items, err := s.DatabaseProfiles()
	if err != nil || len(items) != 1 || items[0].Name != saved.Name || items[0].Group != "" || secret() != before {
		t.Fatal(items, err)
	}
	if _, err := s.DatabaseRename(ctx, p.ID(), "bad", ""); !errors.Is(err, errRecordMissing) {
		t.Fatal("missing profile", err)
	}
}

func TestDatabaseTableExportSQLite(t *testing.T) {
	s, _ := localJDBCStudio(t)
	ctx := t.Context()
	profile, opened := connectTestDatabase(t, s, agentruntime.LocalDatabaseID, databaseServerSpec{
		Engine: "sqlite", DriverID: "sqlite@3.53.4.0", Database: "整表测试.sqlite",
	})
	id := opened.SessionID
	run := func(sql string) {
		t.Helper()
		if _, err := s.DatabaseRun(ctx, id, p.DBRequest{Action: "query", SQL: sql}); err != nil {
			t.Fatal(sql, err)
		}
	}
	run(`CREATE TABLE "sales.items" (id INTEGER, label TEXT, doubled INT AS (id * 2))`)
	run(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<2501) INSERT INTO "sales.items" SELECT i, NULL FROM n`)
	if _, err := s.DatabaseRename(ctx, profile.ID, "在线改名", "销售"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: profile}); err == nil {
		t.Fatal("editing endpoint allowed while connected")
	}
	target := p.DBObject{Catalog: "main", Name: "sales.items", Type: "TABLE"}
	dir := t.TempDir()
	path := filepath.Join(dir, "sales.sql")
	pages := 0
	write := func(_ context.Context, out io.Writer, table p.DBObject, cols []p.DBColumn, rows [][]*string) error {
		pages++
		if table != target || len(cols) != 3 || !cols[2].Generated || cols[0].Name != "id" || len(rows) > p.DatabasePageLimit {
			t.Fatalf("unexpected page with %d rows and columns %+v", len(rows), cols)
		}
		for _, row := range rows {
			if row[1] != nil {
				t.Fatal("NULL changed")
			}
			if _, err := fmt.Fprintln(out, *row[0]); err != nil {
				return err
			}
		}
		return nil
	}
	result, err := s.DatabaseExportTable(ctx, path, id, target, write, nil)
	if err != nil || result.Rows != 2501 || pages < 3 {
		t.Fatal("whole table", result, pages, err)
	}
	before, err := os.ReadFile(path)
	if err != nil || len(strings.Fields(string(before))) != 2501 {
		t.Fatal(err)
	}
	if _, err := s.DatabaseExportTable(ctx, path, id, target, write, func(DatabaseFileProgress) { s.DatabaseStopTransfer(id) }); err == nil {
		t.Fatal("cancelled export succeeded")
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
		t.Fatal("replaced previous file after stop", err)
	}
	if _, err := exec.LookPath("sqlite3"); err == nil {
		if _, err := s.DatabaseExportTable(ctx, path, id, target, nil, nil); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil || strings.Count(string(data), "INSERT INTO") != 2501 {
			t.Fatal("sqlite3 dump", len(data), err)
		}
	}
	run(`DELETE FROM "sales.items"`)
	if res, err := s.DatabaseExportTable(ctx, path, id, target, write, nil); err != nil || res.Rows != 0 {
		t.Fatal("empty table", res, err)
	}
	run(`INSERT INTO "sales.items" VALUES(1, hex(zeroblob(40000)))`)
	if _, err := s.DatabaseExportTable(ctx, path, id, target, write, nil); err == nil || !strings.Contains(err.Error(), "截断") {
		t.Fatal("truncated field", err)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, ".database-export-*")); len(files) != 0 {
		t.Fatal("temporary files leaked", files)
	}
}
