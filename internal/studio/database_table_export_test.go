package studio

import (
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
	write := func(_ context.Context, out io.Writer, cols []p.DBColumn, rows [][]*string) error {
		pages++
		if len(cols) != 3 || !cols[2].Generated || cols[0].Name != "id" || len(rows) > p.DatabasePageLimit {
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
