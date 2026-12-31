package desktop

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"work-studio/internal/studio"
)

type DatabaseScript struct {
	Name string `json:"name"`
	SQL  string `json:"sql"`
}

const maxEditorScript = 8 << 20

func readDatabaseScript(source io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(source, maxEditorScript+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxEditorScript {
		return "", errors.New("SQL 文件超过 8 MiB，请在「数据库工具 → 执行 SQL 文件」中预检并分批执行")
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", errors.New("请使用 UTF-8 编码的 SQL 文件")
	}
	return string(data), nil
}

// Opening a script only produces an editor buffer. It never executes SQL.
func (s *Service) DatabaseOpenScript() (*DatabaseScript, error) {
	path, err := dialogSelection(s.app.Dialog.OpenFile().SetTitle("打开 SQL 文件").AddFilter("SQL 文件", "*.sql;*.txt").
		CanChooseFiles(true).CanChooseDirectories(false).AttachToWindow(s.window).PromptForSingleSelection())
	if err != nil || path == "" {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("无法打开所选 SQL 文件，请检查文件是否存在以及读取权限")
	}
	defer f.Close()
	sql, err := readDatabaseScript(f)
	if err != nil {
		if _, ok := errors.AsType[*os.PathError](err); ok {
			return nil, errors.New("无法读取所选 SQL 文件，请检查文件和读取权限")
		}
		return nil, err
	}
	return &DatabaseScript{Name: filepath.Base(path), SQL: sql}, nil
}

func (s *Service) DatabaseSaveScript(script DatabaseScript) (string, error) {
	if len(script.SQL) > maxEditorScript || strings.ContainsRune(script.SQL, 0) {
		return "", errors.New("脚本过大或含有无效的 NUL 字符")
	}
	name := script.Name
	if name == "" || !filepath.IsLocal(name) || strings.ContainsAny(name, "/\\\r\n:*?\"<>|\x00") || len(name) > 140 || strings.HasPrefix(name, ".") {
		name = "query"
	}
	if !strings.EqualFold(filepath.Ext(name), ".sql") {
		name += ".sql"
	}
	path, err := dialogSelection(s.app.Dialog.SaveFile().SetFilename(name).AddFilter("SQL 文件", "*.sql").AttachToWindow(s.window).PromptForSingleSelection())
	if err != nil || path == "" {
		return "", err
	}
	return saveDatabaseText(path, script.SQL)
}

func saveDatabaseText(path, text string) (string, error) {
	if err := studio.SaveDatabaseText(path, text); err != nil {
		return "", err
	}
	return filepath.Base(path), nil
}
