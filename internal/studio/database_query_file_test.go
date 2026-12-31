package studio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

func TestFileQueryBoundary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "测试,it's here.csv")
	if err := os.WriteFile(path, []byte("a,b\n3,4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const driver = "duckdb@1.5.6.0"
	for _, wrong := range []string{"source.csv", filepath.Join(dir, "*.csv"), filepath.Join(dir, "[ab].csv"), dir} {
		if _, _, err := NewDatabaseQuerySource(wrong, driver); err == nil {
			t.Error("accepted", wrong)
		}
	}
	if _, _, err := NewDatabaseQuerySource(path, "h2@12"); err == nil {
		t.Error("unexpected driver")
	}
	src, file, err := NewDatabaseQuerySource(path, driver)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(file)
	wire, _ := json.Marshal(agentwire.DatabaseEndpoint{LocalQueryFile: src.path})
	if strings.Contains(string(raw), filepath.Base(dir)) || strings.Contains(string(wire), file.Name) {
		t.Fatal("path left boundary")
	}
	for _, q := range []DatabaseFileFilter{{Offset: -1}, {Offset: 100000}, {Field: "a", Operator: "= 0 OR"}, {Order: "a\nb"}, {Group: strings.Repeat("a", 513)}, {Value: "bad\x00"}} {
		if _, err := src.statement(q); err == nil {
			t.Error("accepted", q)
		}
	}
	r, err := src.statement(DatabaseFileFilter{Field: `a";DROP`, Operator: "contains", Value: "' OR 1=1 --"})
	if err != nil || len(r.Params) != 2 || strings.Contains(r.SQL, " OR 1") || strings.Contains(r.SQL, file.Name) || !strings.Contains(r.SQL, `f."a"";DROP"`) {
		t.Fatal("unsafe query", r.SQL, err)
	}
	r, err = src.statement(DatabaseFileFilter{Offset: 99999})
	if err != nil || r.Limit != 2 || !strings.HasSuffix(r.SQL, " LIMIT 2 OFFSET 99999") {
		t.Fatal("final page exceeded browsing cap", r.SQL, err)
	}
	if !strings.Contains(r.SQL, "allow_quoted_nulls=false") || strings.Contains(r.SQL, "nullstr") {
		t.Fatal("file query would reinterpret empty strings or external null markers", r.SQL)
	}
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil || src.unchanged() == nil {
		t.Fatal("changed file accepted", err)
	}
	src.Release(nil)
	if _, err := src.Query(t.Context(), nil, DatabaseFileFilter{}); err == nil {
		t.Fatal("released source accepted")
	}
}

func TestFileQueryReplacedBeforeFirstRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "selected.csv")
	if err := os.WriteFile(path, []byte("a,b\n1,2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	src, _, err := NewDatabaseQuerySource(path, "duckdb@1.5.6.0")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Release(nil)
	replaceDatabaseFileForTest(t, path, "a,b\n3,4\n")
	if err := src.unchanged(); err == nil {
		t.Fatal("a same-size, same-timestamp replacement inherited the file selection")
	}
}

func TestDatabaseQuickFile(t *testing.T) {
	for _, driver := range []string{"duckdb@1.5.6.0", "duckdb@1.4.5.0"} {
		t.Run(driver, func(t *testing.T) { checkDatabaseQuickFile(t, driver) })
	}
}

func checkDatabaseQuickFile(t *testing.T, driver string) {
	s, dir := localJDBCStudio(t)
	ctx := t.Context()
	seedDatabaseTestDriver(t, dir, driver)
	if err := s.DatabaseInstall(ctx, agentruntime.LocalDatabaseID, driver, nil); err != nil {
		t.Fatal(err)
	}
	choose := func(name, content string) *DatabaseQuerySource {
		t.Helper()
		path := filepath.Join(dir, name)
		if content != "" {
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		src, _, err := NewDatabaseQuerySource(path, driver)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { src.Release(s) })
		return src
	}
	run := func(src *DatabaseQuerySource, q DatabaseFileFilter, n int) DatabaseQueryPage {
		t.Helper()
		page, err := src.Query(ctx, s, q)
		if err != nil || len(page.Rows) != n || len(page.Columns) == 0 {
			t.Fatalf("%s rows %d want %d: %v", src.kind, len(page.Rows), n, err)
		}
		return page
	}
	var csv strings.Builder
	csv.WriteString("id,名字,price\n")
	for i := 0; i < 50003; i++ {
		fmt.Fprintf(&csv, "%06d,组%d,%d.25\n", i, i%3, i)
	}
	src := choose("项目,Today's.csv", csv.String())
	q := DatabaseFileFilter{Header: true, Text: true}
	first := run(src, q, 100)
	if !first.More || *first.Rows[0][0] != "000000" || first.Columns[1].Name != "名字" {
		t.Fatal("invalid first page")
	}
	q.Offset = 50000
	end := run(src, q, 3)
	if end.More || *end.Rows[2][0] != "050002" {
		t.Fatal("invalid last page")
	}
	t.Logf("50,003 CSV rows, cold %d ms, last page %d ms", first.ElapsedMS, end.ElapsedMS)
	startID := src.session
	q = DatabaseFileFilter{Header: true, Field: "名字", Operator: "contains", Value: "组2", Order: "price", Descending: true}
	filtered := run(src, q, 100)
	if !filtered.More || *filtered.Rows[0][2] != "50000.25" {
		t.Fatal("filter/sort", *filtered.Rows[0][2])
	}
	q.Value = "' OR true --"
	run(src, q, 0)
	q = DatabaseFileFilter{Header: true, Field: "price", Operator: ">", Value: "2", Group: "名字"}
	grouped := run(src, q, 3)
	if *grouped.Rows[0][1] != "16667" || src.session != startID {
		t.Fatal("group or session reuse")
	}
	t.Logf("contains+sort %d ms, filter+group %d ms", filtered.ElapsedMS, grouped.ElapsedMS)
	// DuckDB can use a different top-N heap at each OFFSET. Rows tied on
	// the selected field must retain their file order across page boundaries.
	seen := make(map[string]bool)
	for _, offset := range []int{0, 100, 200} {
		q := DatabaseFileFilter{Header: true, Text: true, Order: "名字", Offset: offset}
		sorted := run(src, q, queryFilePage)
		for i, row := range sorted.Rows {
			if seen[*row[0]] {
				t.Fatalf("duplicated tied row %s at offset %d, row %d", *row[0], offset, i)
			}
			seen[*row[0]] = true
			if want := fmt.Sprintf("%06d", (offset+i)*3); *row[0] != want || len(row) != 3 {
				t.Fatalf("tied sort at offset %d, row %d: got %s, want %s", offset, i, *row[0], want)
			}
		}
	}
	second := choose("other.tsv", "id\tfield\n11\tabc\n")
	// Even a direct call on this private worker cannot open a different file.
	path := filepath.ToSlash(second.path)
	if _, err := s.DatabaseRun(ctx, src.session, p.DBRequest{Action: "query", SQL: "SELECT * FROM read_csv_auto(?)", Params: []*string{&path}}); err == nil || !strings.Contains(err.Error(), "Permission") {
		t.Fatal("unexpected access result", err)
	}
	stop, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := src.Query(stop, s, q); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled", err)
	}
	if src.session != "" {
		t.Fatal("stopped worker still retained")
	}
	run(src, DatabaseFileFilter{Header: true}, 100)
	if err := os.WriteFile(src.path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Query(ctx, s, q); err == nil || src.session != "" {
		t.Fatal("replacement not rejected")
	}
	src.Release(s)
	// Quoted empty fields from the CSV exporter are text, not SQL NULL.
	// A general-purpose file query must not interpret an external \N marker
	// or remove one of the leading backslashes in an arbitrary text field.
	for _, kind := range []string{"csv", "tsv"} {
		content := "\ufeff\"id\",\"payload\",\"external\",\"score\"\r\n1,\"\",\\N,\"\"\r\n2,,\"\\\\N\",21\r\n3,\"alpha\",\"\\N\",5\r\n"
		if kind == "tsv" {
			content = strings.ReplaceAll(content, ",", "\t")
		}
		file := choose("empty."+kind, content)
		for _, text := range []bool{true, false} {
			q := DatabaseFileFilter{Header: true, Text: text}
			rows := run(file, q, 3).Rows
			if rows[0][1] == nil || *rows[0][1] != "" || rows[1][1] != nil || rows[0][3] == nil || *rows[0][3] != "" {
				t.Fatalf("%s text=%t: quoted empty fields must differ from missing fields", kind, text)
			}
			for i, want := range []string{"\\N", "\\\\N", "\\N"} {
				if rows[i][2] == nil || *rows[i][2] != want {
					t.Fatalf("%s text=%t: external backslash value changed at row %d", kind, text, i)
				}
			}
			q.Field, q.Operator = "payload", "null"
			if row := run(file, q, 1).Rows[0]; *row[0] != "2" {
				t.Fatalf("%s text=%t: wrong NULL filter", kind, text)
			}
			q.Operator = "="
			if row := run(file, q, 1).Rows[0]; *row[0] != "1" {
				t.Fatalf("%s text=%t: wrong empty-string filter", kind, text)
			}
		}
		file.Release(s)
	}
	for _, r := range []*DatabaseQuerySource{second, choose("a.json", `[{"id":11,"field":"abc"}]`), choose("b.jsonl", "{\"id\":11,\"field\":\"abc\"}\n")} {
		page := run(r, DatabaseFileFilter{Header: true}, 1)
		if len(page.Columns) != 2 || *page.Rows[0][1] != "abc" {
			t.Fatalf("%s invalid row", r.kind)
		}
		if r == second {
			// DuckDB includes the filter value, and sometimes the source
			// path or query, in conversion diagnostics.
			_, err := r.Query(ctx, s, DatabaseFileFilter{Header: true, Field: "id", Operator: ">", Value: "PRIVATE_FILTER_VALUE"})
			if err == nil || strings.Contains(err.Error(), "PRIVATE_FILTER_VALUE") || strings.Contains(err.Error(), filepath.Base(dir)) ||
				!strings.Contains(err.Error(), "类型转换") || !strings.Contains(err.Error(), "id") || !strings.Contains(err.Error(), "INT") {
				t.Error("unexpected conversion success or unfiltered driver error")
			}
		}
		r.Release(s)
	}
	if profiles, err := s.DatabaseProfiles(); err != nil || len(profiles) != 0 {
		t.Fatal("query created a saved profile")
	}
	// Produce a real Parquet fixture with the existing embedded driver.
	_, opened := connectTestDatabase(t, s, agentruntime.LocalDatabaseID, databaseServerSpec{Engine: "duckdb", DriverID: driver, Database: ":memory:"})
	parquet := strings.ReplaceAll(filepath.ToSlash(filepath.Join(dir, "local.parquet")), "'", "''")
	if _, err := s.DatabaseRun(ctx, opened.SessionID, p.DBRequest{Action: "query", SQL: "COPY (SELECT 1234567890123456789 AS k) TO '" + parquet + "' (FORMAT PARQUET)"}); err != nil {
		t.Fatal(err)
	}
	if err := s.DatabaseClose(ctx, opened.SessionID); err != nil {
		t.Fatal(err)
	}
	arrow := choose("local.parquet", "")
	page := run(arrow, DatabaseFileFilter{}, 1)
	if *page.Rows[0][0] != "1234567890123456789" {
		t.Fatal("parquet value lost precision")
	}
	arrow.Release(s)
}
