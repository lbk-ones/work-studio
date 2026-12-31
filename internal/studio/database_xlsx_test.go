package studio

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"work-studio/internal/agentruntime"
	"work-studio/internal/dbfile"
	p "work-studio/pkg/agentprotocol"
)

func TestDatabaseXLSXPreview(t *testing.T) {
	// Blank cover sheets can be changed but must not grant import access.
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, body := range map[string]string{
		"xl/workbook.xml":            `<workbook xmlns:r="r"><sheets><sheet name="封面" r:id="cover"/><sheet name="数据" r:id="data"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="cover" Type="r/worksheet" Target="worksheets/cover.xml"/><Relationship Id="data" Type="r/worksheet" Target="worksheets/data.xml"/></Relationships>`,
		"xl/worksheets/cover.xml":    `<worksheet><sheetData/></worksheet>`,
		"xl/worksheets/data.xml":     `<worksheet><sheetData><row><c t="str"><v>列A</v></c></row><row><c t="str"><v>` + strings.Repeat("中", 200) + `</v></c></row></sheetData></worksheet>`,
	} {
		part, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(part, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "示例.xlsx")
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	src, cover, err := PreviewDatabaseFile(path, dbfile.Options{Format: "xlsx", Header: true})
	if err != nil || len(cover.Sheets) != 2 || cover.Options.Sheet != "封面" || cover.SheetError == "" || len(cover.Rows) != 0 {
		t.Fatal(cover, err)
	}
	if _, err = (&Studio{}).DatabaseImport(t.Context(), src, DatabaseImport{Table: p.DBObject{Name: "x", Type: "TABLE"}}, nil); err == nil {
		t.Fatal("invalid sheet was granted access")
	}
	src, view, err := src.PreviewSheet(t.Context(), "数据", true)
	if err != nil || view.Token == cover.Token || view.SheetError != "" || view.Options.Sheet != "数据" || len(view.Rows) != 1 || view.Columns[0] != "列A" || !strings.HasSuffix(*view.Rows[0][0], "…") {
		t.Fatal(view, err)
	}
	_, noHeader, err := src.PreviewSheet(t.Context(), "数据", false)
	if err != nil || len(noHeader.Rows) != 2 || noHeader.Columns[0] != "列 1" {
		t.Fatal(noHeader, err)
	}
	if err = os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = src.PreviewSheet(t.Context(), "数据", true); err == nil || !strings.Contains(err.Error(), "更改") {
		t.Fatal("replaced sheet accepted")
	}
}

func TestDatabasePreviewEllipsis(t *testing.T) {
	// A cut may fall as far as three bytes into a four-byte rune.
	full := strings.Repeat("1", 252) + " …"
	cut := strings.Repeat("1", 253)
	file := filepath.Join(t.TempDir(), "input.csv")
	if err := os.WriteFile(file, []byte("value\n"+full+"\n"+cut+"🙂\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, view, err := PreviewDatabaseFile(file, dbfile.Options{Format: "csv", Header: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := *view.Rows[0][0]; got != full || len(got) != 256 {
		t.Fatal("changed full value", got)
	}
	if got := *view.Rows[1][0]; got != cut+" …" || len(got) <= 256 {
		t.Fatal("ambiguous abbreviation", got)
	}
}

func TestDatabaseXLSXTransfer(t *testing.T) {
	if os.Getenv("WORK_STUDIO_DATABASE_E2E") != "1" {
		t.Skip("set WORK_STUDIO_DATABASE_E2E=1 to run XLSX against H2")
	}
	for _, route := range []string{"local", "agent"} {
		t.Run(route, func(t *testing.T) {
			var s *Studio
			id := agentruntime.LocalDatabaseID
			if route == "local" {
				s, _ = localJDBCStudio(t)
			} else {
				s, id, _ = databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, FileAccess: true})
			}
			_, conn := connectTestDatabase(t, s, id, databaseServerSpec{Engine: "h2", Database: ":memory:", User: "sa"})
			verifyExcelTransfer(t, s, conn.SessionID)
		})
	}
}

func TestDatabaseImportEditedSourceH2(t *testing.T) {
	s, _ := localJDBCStudio(t)
	ctx := t.Context()
	_, conn := connectTestDatabase(t, s, agentruntime.LocalDatabaseID, databaseServerSpec{Engine: "h2", Database: ":memory:", User: "sa"})
	run := func(sql string) p.DBResponse {
		t.Helper()
		result, err := s.DatabaseRun(ctx, conn.SessionID, p.DBRequest{Action: "query", SQL: sql})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	run("CREATE TABLE CHANGED_FILE (ID INT, QTY INT)")
	path := filepath.Join(t.TempDir(), "source.csv")
	const csv = "ID,QTY\n1,10\n2,20\n3,30\n"
	for _, scenario := range []string{"during-read", "reordered-header", "final-batch", "user-transaction"} {
		t.Run(scenario, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(csv), 0600); err != nil {
				t.Fatal(err)
			}
			src, view, err := PreviewDatabaseFile(path, dbfile.Options{Format: "csv", Header: true})
			if err != nil {
				t.Fatal(err)
			}
			imp := DatabaseImport{SessionID: conn.SessionID, Table: p.DBObject{Type: "TABLE", Schema: "PUBLIC", Name: "CHANGED_FILE"}, Mapping: view.Columns, Mode: "atomic", BatchSize: 1}
			if scenario == "final-batch" || scenario == "user-transaction" {
				imp.BatchSize = 100
			}
			if scenario == "user-transaction" {
				if _, err = s.DatabaseRun(ctx, conn.SessionID, p.DBRequest{Action: "begin"}); err != nil {
					t.Fatal(err)
				}
				imp.Mode = "current"
			}
			if scenario == "reordered-header" {
				if err := os.WriteFile(path, []byte(strings.Replace(csv, "ID,QTY", "QTY,ID", 1)), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, src.stat.ModTime(), src.stat.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
			wrote := false
			_, err = s.DatabaseImport(ctx, src, imp, func(value DatabaseFileProgress) {
				if scenario != "reordered-header" && !wrote {
					wrote = true
					if e := os.WriteFile(path, []byte(csv+"4,40\n"), 0600); e != nil {
						t.Error(e)
					}
				}
			})
			expect := "已回滚"
			if scenario == "user-transaction" {
				expect = "当前事务尚未提交"
				if _, e := s.DatabaseRun(ctx, conn.SessionID, p.DBRequest{Action: "rollback"}); e != nil {
					t.Fatal(e)
				}
			}
			if err == nil || scenario != "reordered-header" && (!wrote || !strings.Contains(err.Error(), expect)) {
				t.Errorf("changed data or mapping accepted: %v", err)
			}
			if count := cellAt(run("SELECT COUNT(*) FROM CHANGED_FILE"), 0, 0); count != "0" {
				t.Fatal("unexpected committed rows", count)
			}
		})
	}
}

func verifyExcelTransfer(t *testing.T, s *Studio, sid string) {
	t.Helper()
	ctx := t.Context()
	run := func(sql string) p.DBResponse {
		res, err := s.DatabaseRun(ctx, sid, p.DBRequest{Action: "query", SQL: sql})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	run("CREATE TABLE XLSX_DATA (ID BIGINT PRIMARY KEY, LABEL VARCHAR(128), AMOUNT DECIMAL(25, 6))")
	path := filepath.Join(t.TempDir(), "数据.xlsx")
	opt := dbfile.Options{Format: "xlsx", Header: true, Protect: true}
	req := DatabaseExport{SessionID: sid, Options: opt, SQL: "SELECT 9007199254740992 + X AS ID, '=客户' || X AS LABEL, CAST(123456789012345.123456 AS DECIMAL(25,6)) AS AMOUNT FROM SYSTEM_RANGE(1, 50000)"}
	start := time.Now()
	prog, err := s.DatabaseExport(ctx, path, req, nil)
	if err != nil || prog.Rows != 50000 {
		t.Fatal("full export", err, prog)
	}
	t.Logf("XLSX exported %d rows in %s", prog.Rows, time.Since(start).Round(time.Millisecond))
	src, view, err := PreviewDatabaseFile(path, opt)
	if err != nil || len(view.Rows) != 8 || *view.Rows[0][0] != "9007199254740993" || *view.Rows[0][1] != "=客户1" || *view.Rows[0][2] != "123456789012345.123456" {
		t.Fatal("preview", err, view)
	}
	imp := DatabaseImport{SessionID: sid, Table: p.DBObject{Type: "TABLE", Name: "XLSX_DATA", Schema: "PUBLIC"}, Mapping: view.Columns, Mode: "atomic", BatchSize: 500}
	_, err = s.DatabaseImport(ctx, src, imp, func(progress DatabaseFileProgress) { s.DatabaseStopTransfer(sid) })
	if err == nil || !strings.Contains(err.Error(), "已回滚") {
		t.Fatal("cancellation failed", err)
	}
	start = time.Now()
	prog, err = s.DatabaseImport(ctx, src, imp, nil)
	if err != nil || prog.Rows != 50000 || prog.InTransaction {
		t.Fatal("full import", prog, err)
	}
	t.Logf("XLSX imported %d rows in %s", prog.Rows, time.Since(start).Round(time.Millisecond))
	check := run("SELECT count(*) FROM XLSX_DATA WHERE LABEL='=客户' || (ID-9007199254740992) AND AMOUNT=123456789012345.123456")
	if cellAt(check, 0, 0) != "50000" {
		t.Fatal("round trip mismatch")
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DatabaseExport(ctx, path, req, func(DatabaseFileProgress) { s.DatabaseStopTransfer(sid) }); err == nil {
		t.Fatal("cancelled export succeeded")
	}
	req.SQL = "SELECT REPEAT('a', 33000)"
	if _, err = s.DatabaseExport(ctx, path, req, nil); err == nil || !strings.Contains(err.Error(), "32,767") {
		t.Fatal("overlong cell exported", err)
	}
	if content, e := os.ReadFile(path); e != nil || !bytes.Equal(content, original) {
		t.Fatal("destination changed on error", e)
	}
	if files, e := filepath.Glob(filepath.Join(filepath.Dir(path), ".database-export-*")); e != nil || len(files) != 0 {
		t.Fatal("temporary file leaked", e, files)
	}
}
