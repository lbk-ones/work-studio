package desktop

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func TestDatabaseScriptEncodingAndSize(t *testing.T) {
	for _, sql := range []string{"SELECT 1;\r\n-- 测试", "", strings.Repeat("x", maxEditorScript-3)} {
		value, err := readDatabaseScript(strings.NewReader("\ufeff" + sql))
		if err != nil || value != sql {
			t.Fatalf("valid UTF-8 script of length %d: %v", len(sql), err)
		}
	}
	for _, sql := range []string{"a\x00b", "a\xffb", strings.Repeat("x", maxEditorScript+1)} {
		if _, err := readDatabaseScript(strings.NewReader(sql)); err == nil {
			t.Fatal("invalid script accepted")
		}
	}
	if _, err := readDatabaseScript(iotest.ErrReader(io.ErrUnexpectedEOF)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
}

func TestDatabaseTextSave(t *testing.T) {
	dir := t.TempDir()
	name := "编辑器 1.sql"
	path := filepath.Join(dir, name)
	for _, text := range []string{"SELECT 1;\r\n-- 草稿", "SELECT 2;", ""} {
		got, err := saveDatabaseText(path, text)
		if got != name || err != nil {
			t.Fatalf("save %q: %v", got, err)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != text {
			t.Fatal("saved script differs", err)
		}
	}
	for _, target := range []string{dir, filepath.Join(dir, "unavailable", name)} {
		if got, err := saveDatabaseText(target, "SELECT 3;"); got != "" || err == nil || strings.Contains(err.Error(), dir) {
			t.Fatalf("unexpected save result or path leaked: %q %v", got, err)
		}
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 || files[0].Name() != name {
		t.Fatal("unexpected files after save", files, err)
	}
}
