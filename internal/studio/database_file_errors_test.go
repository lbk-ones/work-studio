package studio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	"work-studio/internal/dbfile"
	p "work-studio/pkg/agentprotocol"
)

func TestDatabaseFileErrorPaths(t *testing.T) {
	const private = "private-selection-folder"
	path := filepath.Join(t.TempDir(), private, "private.csv")
	_, _, readErr := PreviewDatabaseFile(path, dbfile.Options{Format: "csv", Header: true})
	_, writeErr := exportTestSession(t.Context()).exportDatabaseFile(t.Context(), path, "export", nil,
		func(context.Context, *databaseTransfer, *os.File) error { return nil })
	for op, err := range map[string]error{"open": readErr, "save": writeErr} {
		if !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), private) {
			t.Errorf("%s: a path escaped the picker or the I/O error class was lost", op)
		}
	}
}

func TestDatabaseFileErrorH2(t *testing.T) {
	s, dir := localJDBCStudio(t)
	ctx := t.Context()
	_, conn := connectTestDatabase(t, s, agentruntime.LocalDatabaseID, databaseServerSpec{Engine: "h2", Database: ":memory:", User: "sa"})
	run := func(sql string) p.DBResponse {
		t.Helper()
		r, err := s.DatabaseRun(ctx, conn.SessionID, p.DBRequest{Action: "query", SQL: sql})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	run("CREATE TABLE DUPLICATE_DATA (ID INT PRIMARY KEY, LABEL VARCHAR(64))")
	run("INSERT INTO DUPLICATE_DATA VALUES (1,'PRIVATE_EXISTING_CELL')")
	path := filepath.Join(dir, "input.csv")
	if err := os.WriteFile(path, []byte("ID,LABEL\n2,first\n1,PRIVATE_NEW_CELL\n"), 0600); err != nil {
		t.Fatal(err)
	}
	src, preview, err := PreviewDatabaseFile(path, dbfile.Options{Format: "csv", Header: true})
	if err != nil {
		t.Fatal(err)
	}
	imp := DatabaseImport{SessionID: conn.SessionID, Table: p.DBObject{Type: "TABLE", Schema: "PUBLIC", Name: "DUPLICATE_DATA"}, Mapping: preview.Columns, Mode: "atomic", BatchSize: 1}
	_, err = s.DatabaseImport(ctx, src, imp, nil)
	if err == nil {
		t.Fatal("duplicate insert succeeded")
	}
	for _, forbidden := range []string{"PRIVATE_EXISTING_CELL", "PRIVATE_NEW_CELL", "INSERT INTO", "PUBLIC.CONSTRAINT_"} {
		if strings.Contains(err.Error(), forbidden) {
			t.Errorf("driver error disclosed a data value or SQL: %s", forbidden)
		}
	}
	for _, marker := range []string{"第 2", "23505", "已回滚"} {
		if !strings.Contains(err.Error(), marker) {
			t.Errorf("missing import diagnostic %q", marker)
		}
	}
	if cellAt(run("SELECT COUNT(*) FROM DUPLICATE_DATA"), 0, 0) != "1" {
		t.Fatal("failed import did not roll back")
	}
	_, err = s.DatabaseExport(ctx, filepath.Join(dir, "output.csv"), DatabaseExport{SessionID: conn.SessionID, SQL: "SELECT CAST('PRIVATE_EXPORTED_CELL' AS INTEGER)", Options: dbfile.Options{Format: "csv"}}, nil)
	if err == nil || strings.Contains(err.Error(), "PRIVATE_EXPORTED_CELL") || strings.Contains(err.Error(), "SELECT CAST") {
		t.Error("export leaked user SQL or values")
	}
}

func TestDatabaseFileErrorSummary(t *testing.T) {
	raw := "Conversion Error: CSV Error on Line: 41\nOriginal Line: PRIVATE_DATA\nError when converting column \"价格\". Could not convert string 'PRIVATE_COLUMN' to 'BIGINT'\nQuery C:/PRIVATE_PATH/file.csv"
	res := p.DBResponse{Error: raw, SQLState: "22018", ErrorCode: 56}
	err := queryFileDriverError(res, errors.New(raw), DatabaseFileFilter{})
	for _, want := range []string{"价格", "BIGINT", "第 41 行", "SQLSTATE 22018", "错误码 56"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing diagnostic %q", want)
		}
	}
	if err == nil || strings.Contains(err.Error(), "PRIVATE") || strings.Contains(err.Error(), "C:/") {
		t.Fatal("escaped driver message")
	}
	res.SQLState = "PRIVATE_STATE"
	if err = databaseFileDriverError(res, errors.New(raw), ""); strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("untrusted SQLSTATE or text escaped")
	}
	for _, stop := range []error{context.Canceled, context.DeadlineExceeded, errDatabaseGone} {
		if got := databaseFileDriverError(res, errors.Join(stop, errors.New(raw)), ""); !errors.Is(got, stop) || strings.Contains(got.Error(), "PRIVATE") {
			t.Fatal("unsafe cancellation", stop)
		}
	}
	link := &os.LinkError{Op: "rename", Old: "PRIVATE_SOURCE", New: "PRIVATE_DEST", Err: os.ErrPermission}
	if err = databaseFileIOError(link); !errors.Is(err, os.ErrPermission) || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("path escaped from rename error")
	}
}

func TestDatabaseFileParameterHint(t *testing.T) {
	req := DatabaseImport{Mapping: []string{"", "description", "id"}}
	plan := databaseInsertPlan{indexes: []int{1, 2}, request: p.DBRequest{ParamTypes: []string{"TEXT", "INTEGER"}}}
	r := p.DBResponse{SQLState: "22018", Error: "第 2 个参数与字段类型 PRIVATE_TYPE 不匹配"}
	if hint := plan.parameterHint(req, r); !strings.Contains(hint, "id") || !strings.Contains(hint, "INTEGER") || strings.Contains(hint, "PRIVATE") {
		t.Fatal("diagnostic did not use selected column metadata")
	}
	for _, message := range []string{"第 0 个参数与字段类型", "第 9 个参数与字段类型", "other"} {
		r.Error = message
		if hint := plan.parameterHint(req, r); hint != "" {
			t.Fatal("unverified parameter index")
		}
	}
}
