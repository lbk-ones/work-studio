package studio

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"work-studio/internal/dbdrivers"
	"work-studio/internal/dbfile"
	p "work-studio/pkg/agentprotocol"
)

type DatabaseExport struct {
	Lane      string         `json:"lane,omitempty"`
	WorkerID  string         `json:"workerId,omitempty"`
	SessionID string         `json:"sessionId"`
	SQL       string         `json:"sql"`
	Name      string         `json:"name"`
	Options   dbfile.Options `json:"options"`
	Columns   []string       `json:"columns"`
	Rows      [][]*string    `json:"rows"`
	Truncated bool           `json:"truncated"`
}

type DatabaseImport struct {
	Token     string     `json:"token"`
	SessionID string     `json:"sessionId"`
	Mode      string     `json:"mode"`
	Table     p.DBObject `json:"table"`
	Mapping   []string   `json:"mapping"`
	BatchSize int        `json:"batchSize"`
}

type DatabasePreview struct {
	Name       string         `json:"name"`
	Token      string         `json:"token"`
	Size       int64          `json:"size"`
	Columns    []string       `json:"columns"`
	Rows       [][]*string    `json:"rows"`
	Options    dbfile.Options `json:"options"`
	Sheets     []string       `json:"sheets,omitempty"`
	SheetError string         `json:"sheetError,omitempty"`
}

type DatabaseFileProgress struct {
	SessionID     string `json:"sessionId"`
	Table         string `json:"table,omitempty"`
	Tables        int    `json:"tables,omitempty"`
	TotalTables   int    `json:"totalTables,omitempty"`
	Rows          int64  `json:"rows"`
	Protected     int64  `json:"protected"`
	ElapsedMS     int64  `json:"elapsedMs"`
	InTransaction bool   `json:"inTransaction"`
	Status        string `json:"status,omitempty"`
	Message       string `json:"message,omitempty"`
	Outcome       string `json:"outcome,omitempty"`
}

// A preview grants access only to the exact selected file and format. The
// path and its identity are retained by the desktop, never by the webview.
type DatabaseSource struct {
	path        string
	stat        os.FileInfo
	options     dbfile.Options
	unavailable bool
	header      [sha256.Size]byte
}

// The grant and mapping refer to a specific column order. A file with
// reordered fields can have both the original size and modification time.
// Keep only a fixed-size digest, not a second copy of a large header.
func sourceHeader(columns []string) [sha256.Size]byte {
	h := sha256.New()
	var n [4]byte
	for _, column := range columns {
		binary.BigEndian.PutUint32(n[:], uint32(len(column)))
		h.Write(n[:])
		io.WriteString(h, column)
	}
	return [sha256.Size]byte(h.Sum(nil))
}

// Capture the identity at selection time. On Windows, os.Stat and os.Lstat
// can defer loading the file ID until the first SameFile call, by which time
// the selected path may identify a different file. Root.Lstat uses a handle
// there, without holding a descriptor for the lifetime of the selection.
func databaseFileIdentity(path string) (os.FileInfo, error) {
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.Lstat(filepath.Base(path))
}

func sameSource(current, original os.FileInfo) bool {
	return current != nil && original != nil && current.Mode().IsRegular() && os.SameFile(current, original) &&
		current.Size() == original.Size() && current.ModTime().Equal(original.ModTime())
}

func (src *DatabaseSource) verify() error {
	info, err := os.Stat(src.path)
	if err != nil || !sameSource(info, src.stat) {
		return errors.New("源文件已更改或无法读取，请重新预览")
	}
	return nil
}

func PreviewDatabaseFile(path string, opt dbfile.Options) (*DatabaseSource, DatabasePreview, error) {
	return PreviewDatabaseFileContext(context.Background(), path, opt)
}

func PreviewDatabaseFileContext(ctx context.Context, path string, opt dbfile.Options) (*DatabaseSource, DatabasePreview, error) {
	return previewFile(ctx, path, opt, nil)
}

func (src *DatabaseSource) PreviewSheet(ctx context.Context, sheet string, header bool) (*DatabaseSource, DatabasePreview, error) {
	if src == nil || src.options.Format != "xlsx" || sheet == "" {
		return nil, DatabasePreview{}, errors.New("请选择有效的 Excel 工作表")
	}
	opt := src.options
	opt.Sheet, opt.Header = sheet, header
	return previewFile(ctx, src.path, opt, src.stat)
}

func openSource(path string, original os.FileInfo) (*os.File, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, databaseFileIOError(err)
	}
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, errors.New("请选择普通数据文件")
	}
	if original != nil && !sameSource(stat, original) {
		_ = f.Close()
		return nil, nil, errors.New("源文件已更改，请重新预览")
	}
	return f, stat, nil
}

func previewFile(ctx context.Context, path string, opt dbfile.Options, original os.FileInfo) (*DatabaseSource, DatabasePreview, error) {
	f, stat, err := openSource(path, original)
	if err != nil {
		return nil, DatabasePreview{}, err
	}
	defer f.Close()
	view := DatabasePreview{Name: stat.Name(), Token: p.ID(), Size: stat.Size(), Options: opt}
	var reader *dbfile.Reader
	if opt.Format == "xlsx" {
		book, e := dbfile.OpenWorkbook(ctx, f)
		if e != nil {
			return nil, DatabasePreview{}, databaseFileIOError(e)
		}
		view.Sheets = book.Sheets()
		if view.Options.Sheet == "" {
			view.Options.Sheet = view.Sheets[0]
		}
		reader, err = book.Reader(view.Options)
	} else {
		reader, err = dbfile.NewReaderContext(ctx, f, opt)
	}
	if err == nil {
		defer reader.Close()
		err = view.sample(ctx, reader)
	}
	if ctx.Err() != nil {
		return nil, DatabasePreview{}, ctx.Err()
	}
	if err != nil {
		err = databaseFileIOError(err)
		if len(view.Sheets) < 2 {
			return nil, DatabasePreview{}, err
		}
		// An empty or formula-filled cover page must not hide other sheets.
		// This token may select a new sheet, but it cannot authorize imports.
		view.Columns, view.Rows, view.SheetError = nil, nil, err.Error()
	}
	src := &DatabaseSource{path: path, stat: stat, options: view.Options, unavailable: err != nil, header: sourceHeader(view.Columns)}
	if err := src.verify(); err != nil {
		return nil, DatabasePreview{}, err
	}
	return src, view, nil
}

func (view *DatabasePreview) sample(ctx context.Context, reader *dbfile.Reader) error {
	view.Columns = reader.Columns
	for range 8 {
		if err := ctx.Err(); err != nil {
			return err
		}
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		for i, v := range row {
			if v != nil && len(*v) > 256 {
				// The four-byte marker keeps a shortened value above 256
				// bytes even if the cut removed three bytes of a rune.
				// A complete value ending in an ellipsis remains distinct.
				short := strings.ToValidUTF8((*v)[:256], "") + " …"
				row[i] = &short
			}
		}
		view.Rows = append(view.Rows, row)
	}
	if len(view.Rows) == 0 {
		return errors.New("没有可导入的数据行")
	}
	return nil
}

type databaseTransferKey struct{}
type databaseTransfer struct {
	cancel      context.CancelFunc
	link        context.Context
	session     *databaseHandle
	studio      *Studio
	stop        func() bool
	progress    DatabaseFileProgress
	start, last time.Time
	report      func(DatabaseFileProgress)
}

func (s *Studio) beginDatabaseTransfer(ctx context.Context, id string, report func(DatabaseFileProgress)) (context.Context, *databaseTransfer, error) {
	g := s.agents
	g.mu.Lock()
	defer g.mu.Unlock()
	_, link, session := g.findDatabase(id)
	if session == nil || link.ctx.Err() != nil {
		return ctx, nil, errDatabaseGone
	}
	if session.closing || session.transfer != nil {
		return ctx, nil, errors.New("当前数据库会话正在执行其他操作")
	}
	// Hold the reservation lock across both passes. Only timers may yield
	// to a transfer. Leave every request alone if a real query is active.
	for _, work := range session.active {
		if !work.sample {
			return ctx, nil, errors.New("当前数据库会话正在执行其他操作")
		}
	}
	for _, work := range session.active {
		work.cancel()
	}
	child, cancel := context.WithCancel(ctx)
	t := &databaseTransfer{studio: s, cancel: cancel, link: link.ctx, stop: context.AfterFunc(link.ctx, cancel), session: session, report: report, start: time.Now()}
	t.progress.SessionID = id
	session.transfer = t
	return context.WithValue(child, databaseTransferKey{}, t), t, nil
}

func (t *databaseTransfer) finish() {
	t.stop()
	t.cancel()
	t.studio.agents.mu.Lock()
	t.session.transfer = nil
	t.studio.agents.mu.Unlock()
}

func (t *databaseTransfer) update(rows int, final bool) DatabaseFileProgress {
	t.progress.Rows += int64(rows)
	t.progress.ElapsedMS = time.Since(t.start).Milliseconds()
	if t.report != nil && (final || time.Since(t.last) > 150*time.Millisecond) {
		t.last = time.Now()
		t.report(t.progress)
	}
	return t.progress
}

func (s *Studio) DatabaseStopTransfer(id string) {
	s.agents.mu.Lock()
	defer s.agents.mu.Unlock()
	_, _, session := s.agents.findDatabase(id)
	if session != nil && session.transfer != nil {
		session.transfer.cancel()
	}
}

// Export a supplied page or run an explicitly selected SELECT into a fresh
// cursor. Partial files are private to this operation until the final rename.
func (s *Studio) DatabaseExport(ctx context.Context, path string, req DatabaseExport, report func(DatabaseFileProgress)) (DatabaseFileProgress, error) {
	var empty DatabaseFileProgress
	if req.Truncated && req.SQL == "" {
		return empty, errors.New("当前页含截断数据，请缩小查询字段或另行导出大字段")
	}
	if req.SQL != "" {
		sql := strings.TrimSpace(req.SQL)
		if len(req.Rows) > 0 || len(sql) < 8 || !strings.EqualFold(sql[:6], "SELECT") || !strings.ContainsRune(" \t\r\n", rune(sql[6])) {
			return empty, errors.New("全量导出仅支持显式选择的 SELECT 查询")
		}
	}
	return s.exportDatabaseFile(ctx, path, req.SessionID, report, func(ctx context.Context, t *databaseTransfer, file *os.File) error {
		return t.exportRows(ctx, file, req, nil)
	})
}

// DatabaseInsertRenderer formats one bounded result page with the same
// dialect and value handling as the grid's Copy INSERT action.
type DatabaseInsertRenderer func(context.Context, io.Writer, p.DBObject, []p.DBColumn, [][]*string) error

func (s *Studio) DatabaseExportTable(ctx context.Context, path, id string, table p.DBObject, render DatabaseInsertRenderer, report func(DatabaseFileProgress)) (DatabaseFileProgress, error) {
	if (!strings.EqualFold(table.Type, "TABLE") && !strings.EqualFold(table.Type, "BASE TABLE")) ||
		table.Name == "" || strings.ContainsRune(table.Name+table.Schema+table.Catalog, 0) {
		return DatabaseFileProgress{}, errors.New("请选择要导出的表")
	}
	return s.exportDatabaseFile(ctx, path, id, report, func(ctx context.Context, t *databaseTransfer, file *os.File) error {
		return t.exportTables(ctx, file, []p.DBObject{table}, false, render)
	})
}

func (s *Studio) exportDatabaseFile(ctx context.Context, path, id string, report func(DatabaseFileProgress), write func(context.Context, *databaseTransfer, *os.File) error) (DatabaseFileProgress, error) {
	ctx, t, err := s.beginDatabaseTransfer(ctx, id, report)
	if err != nil {
		return DatabaseFileProgress{}, databaseFileIOError(err)
	}
	defer t.finish()
	err = writeDatabaseOutput(ctx, path, func(f *os.File) error { return write(ctx, t, f) })
	if err != nil {
		return DatabaseFileProgress{}, err
	}
	return t.update(0, true), nil
}

// SaveDatabaseText uses the same save-dialog semantics as an export for editor
// scripts and relation diagrams. The path must come from the native picker.
func SaveDatabaseText(path, text string) error {
	return writeDatabaseOutput(context.Background(), path, func(f *os.File) error {
		_, err := f.WriteString(text)
		return err
	})
}

func writeDatabaseOutput(ctx context.Context, path string, write func(*os.File) error) (err error) {
	defer func() { err = databaseFileIOError(err) }()
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	name := filepath.Base(path)
	original, err := root.Lstat(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if original != nil && !original.Mode().IsRegular() {
		return errors.New("导出只能覆盖普通文件，请重新选择保存位置")
	}
	// Share the archive publisher's same-directory, no-replace operation
	// and identity-checked cleanup. Existing export targets are handled
	// separately because the save dialog permits an explicit overwrite.
	part := ".database-export-" + p.ID()
	file, err := root.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return err
	}
	out := backupOutput{root: root, name: name, part: part, file: file, info: info}
	defer out.close()
	if err = write(file); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	out.file = nil
	return publishDatabaseExport(ctx, &out, original)
}

// Serialize just the final compare-and-rename of existing files. Two exports
// may have started with the same destination, even through directory aliases.
var databaseExportOverwrite sync.Mutex

func publishDatabaseExport(ctx context.Context, out *backupOutput, original os.FileInfo) error {
	if original != nil {
		databaseExportOverwrite.Lock()
		defer databaseExportOverwrite.Unlock()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !out.matches() {
		return errors.New("导出临时文件已变更，保存已取消")
	}
	if original == nil {
		if err := out.publishExclusive(); err != nil {
			return errors.New("文件已存在或无法安全保存新文件，请确认目录权限或换用新文件名")
		}
		return nil
	}
	current, err := out.root.Lstat(out.name)
	if err != nil || !sameSource(current, original) {
		return errors.New("保存目标已变更或不可用，导出已取消，请重新选择文件")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return out.root.Rename(out.part, out.name)
}

func (t *databaseTransfer) exportRows(ctx context.Context, file *os.File, req DatabaseExport, render func([]p.DBColumn, [][]*string) error) error {
	var page p.DBResponse
	var err error
	if req.SQL != "" {
		page, err = t.fileRequest(ctx, req.SessionID, p.DBRequest{Action: "export", SQL: req.SQL, Lane: req.Lane, WorkerID: req.WorkerID, Limit: 1000, Timeout: 600})
		if err != nil {
			return err
		}
		t.progress.InTransaction = page.InTransaction
		defer func() {
			if page.Cursor != "" {
				_, _ = t.fileRequest(context.WithoutCancel(ctx), req.SessionID, p.DBRequest{Action: "release", Cursor: page.Cursor, Timeout: 10})
			}
		}()
		if render == nil {
			req.Columns = make([]string, len(page.Columns))
			for i, c := range page.Columns {
				req.Columns[i] = c.Name
			}
		}
	} else {
		page.Rows = req.Rows
	}
	var w *dbfile.Writer
	if render == nil {
		w, err = dbfile.NewWriter(file, req.Columns, req.Options)
		if err != nil {
			return err
		}
	}
	columns := page.Columns
	for {
		if page.Truncated {
			return errors.New("结果中有超长字段被截断，导出已取消，原文件未变更")
		}
		if render != nil {
			if len(page.Rows) != 0 {
				if err = render(columns, page.Rows); err != nil {
					return err
				}
			}
		} else {
			for _, row := range page.Rows {
				if err = ctx.Err(); err != nil {
					return err
				}
				if err = w.Write(row); err != nil {
					return err
				}
			}
			t.progress.Protected = w.Protected
		}
		t.update(len(page.Rows), false)
		if !page.More {
			break
		}
		if len(page.Rows) == 0 || page.Cursor == "" {
			return errors.New("数据库返回无效分页信息")
		}
		next, err := t.fileRequest(ctx, req.SessionID, p.DBRequest{Action: "fetch", Cursor: page.Cursor, Limit: 1000, Timeout: 600})
		if err != nil {
			return err
		}
		page = next
	}
	if w != nil {
		return w.Finish()
	}
	return nil
}

func databaseTargetName(engine, compatibility string, table p.DBObject) (string, func(string) string) {
	namespace, start := dbdrivers.Identifiers(engine, compatibility)
	end := start
	if start == "[" {
		end = "]"
	}
	quote := func(s string) string {
		return start + strings.ReplaceAll(s, end, end+end) + end
	}
	name := quote(table.Name)
	if namespace == "catalog" {
		catalog := table.Catalog
		if catalog == "" {
			catalog = table.Schema
		}
		if catalog != "" {
			name = quote(catalog) + "." + name
		}
		// The MySQL-compatible driver uses Catalog for the database.
		// Preserve its independent parent for imports and generated rows.
		if (engine == "doris" || engine == "starrocks") && table.Schema != "" && table.Catalog != "" {
			name = quote(table.Schema) + "." + name
		}
	} else {
		if table.Schema != "" {
			name = quote(table.Schema) + "." + name
		}
		if namespace == "both" && table.Catalog != "" {
			if table.Schema == "" {
				name = "." + name
			}
			name = quote(table.Catalog) + "." + name
		}
	}
	return name, quote
}

// Only resolve metadata-dependent cases here. The JDBC worker normalizes
// sizes, nested Nullable(...) and qualifiers in the original vendor names.
func databaseImportType(engine string, col p.DBColumn) (string, bool) {
	name := strings.ToUpper(strings.TrimSpace(col.Type))
	if col.Generated || col.AutoIncrement && (engine == "dm" || engine == "iris") ||
		engine == "sqlserver" && (name == "ROWVERSION" || name == "TIMESTAMP") {
		return "", false
	}
	switch col.JDBCType {
	case -2, -3, -4, 2004: // BINARY, VARBINARY, LONGVARBINARY, BLOB
		return "BINARY", true
	case 93:
		if name == "DATE" {
			if engine == "yashandb" {
				// The worker binds a timestamp but checks DATE's second precision.
				return "DATE", true
			}
			return "TIMESTAMP", true
		}
	}
	return col.Type, true
}

func databaseInsert(engine, compatibility string, req DatabaseImport, columns []p.DBColumn) (p.DBRequest, []int, error) {
	target, quote := databaseTargetName(engine, compatibility, req.Table)
	known := make(map[string]p.DBColumn, len(columns))
	for _, col := range columns {
		known[col.Name] = col
	}
	var names, types, marks []string
	var indexes []int
	for i, name := range req.Mapping {
		if name == "" {
			continue
		}
		col, ok := known[name]
		paramType, writable := databaseImportType(engine, col)
		if !ok || !writable {
			return p.DBRequest{}, nil, fmt.Errorf("目标列 %.128q 不存在、重复或为生成列", name)
		}
		delete(known, name)
		names = append(names, quote(name))
		types = append(types, paramType)
		marks = append(marks, "?")
		indexes = append(indexes, i)
	}
	if len(names) == 0 {
		return p.DBRequest{}, nil, errors.New("至少需要映射一列")
	}
	sql := "INSERT INTO " + target + " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(marks, ", ") + ")"
	return p.DBRequest{Action: "batch", SQL: sql, ParamTypes: types, Timeout: 180}, indexes, nil
}

func (s *Studio) DatabaseImport(ctx context.Context, src *DatabaseSource, req DatabaseImport, report func(DatabaseFileProgress)) (result DatabaseFileProgress, err error) {
	if src == nil || src.unavailable || req.Table.Name == "" || !strings.EqualFold(req.Table.Type, "TABLE") && !strings.EqualFold(req.Table.Type, "BASE TABLE") {
		return result, errors.New("请重新选择导入文件和可写数据表")
	}
	f, _, err := openSource(src.path, src.stat)
	if err != nil {
		return result, err
	}
	defer f.Close()
	ctx, t, err := s.beginDatabaseTransfer(ctx, req.SessionID, report)
	if err != nil {
		return result, err
	}
	defer t.finish()
	reader, err := dbfile.NewReaderContext(ctx, f, src.options)
	if err != nil {
		return result, databaseFileIOError(err)
	}
	defer reader.Close()
	if len(reader.Columns) != len(req.Mapping) {
		return result, errors.New("文件列数与映射不匹配")
	}
	if src.header != sourceHeader(reader.Columns) {
		return result, errors.New("源文件列名或顺序已更改，请重新预览并核对映射")
	}
	plan, err := t.prepareInsert(ctx, req, false)
	if err != nil {
		return result, err
	}
	plan.verifySource = src.verify
	if err = t.writeRows(ctx, req, plan, reader.Read); err != nil {
		return result, err
	}
	return t.update(0, true), nil
}

type databaseInsertPlan struct {
	request      p.DBRequest
	columns      []p.DBColumn
	indexes      []int
	checks       databaseImportValidators
	verifySource func() error
}

// Validate the live table and transaction before consuming any rows. The
// single-session transfer reservation is held until the final commit/rollback.
func (t *databaseTransfer) prepareInsert(ctx context.Context, req DatabaseImport, forMock bool) (plan databaseInsertPlan, err error) {
	describe, err := t.fileRequest(ctx, req.SessionID, p.DBRequest{
		Action: "describe", Catalog: req.Table.Catalog, Schema: req.Table.Schema, Table: req.Table.Name, ObjectType: req.Table.Type,
	})
	if err != nil {
		return plan, err
	}
	t.progress.InTransaction = describe.InTransaction
	if describe.ReadOnly || describe.Truncated {
		return plan, errors.New("当前连接只读或列结构不完整，无法写入")
	}
	if forMock && t.session.engine == "h2" {
		// H2 reports UUID as BINARY. File exports use hex bytes, whereas a
		// generated UUID is canonical text for the worker's UUID binder.
		for i, col := range describe.Columns {
			if strings.EqualFold(col.Type, "UUID") {
				describe.Columns[i].JDBCType = 1111 // java.sql.Types.OTHER
			}
		}
	}
	plan.request, plan.indexes, err = databaseInsert(t.session.engine, describe.Compatibility, req, describe.Columns)
	if err != nil {
		return plan, err
	}
	plan.columns = describe.Columns
	plan.checks = databaseImportChecks(t.session.engine, describe.Columns, req.Mapping)
	direct := dbdrivers.Analytical(t.session.engine)
	switch req.Mode {
	case "current":
		if !describe.InTransaction || direct {
			return plan, errors.New("当前事务状态已变化，请刷新后重试")
		}
	case "atomic", "batch":
		if describe.InTransaction || direct || (req.Mode == "batch" && !forMock) {
			return plan, errors.New("此会话无法使用所选事务模式")
		}
	case "direct":
		if !direct || describe.InTransaction {
			return plan, errors.New("此连接请使用事务写入")
		}
	default:
		return plan, errors.New("请选择有效的写入模式")
	}
	return plan, nil
}

// Both files and mock sources stream into the same size-bounded JDBC batches.
// In batch mode the JDBC worker manages each batch independently.
func (t *databaseTransfer) writeRows(ctx context.Context, req DatabaseImport, plan databaseInsertPlan, read func() ([]*string, error)) (err error) {
	request, indexes := plan.request, plan.indexes
	if req.Mode == "atomic" {
		if _, err = t.fileRequest(ctx, req.SessionID, p.DBRequest{Action: "begin"}); err != nil {
			return err
		}
		t.progress.InTransaction = true
	}
	attempted, committing := false, false
	defer func() {
		if err == nil {
			return
		}
		if req.Mode == "atomic" && t.progress.InTransaction {
			_, rollback := t.fileRequest(context.WithoutCancel(ctx), req.SessionID, p.DBRequest{Action: "rollback"})
			if rollback != nil || committing {
				t.progress.Outcome = "unknown"
				if rollback == nil {
					t.progress.InTransaction = false
					err = fmt.Errorf("%w。无法确认提交结果，请核对数据库", err)
					return
				}
				err = fmt.Errorf("%w。无法确认回滚结果，请检查连接和数据库: %v", err, rollback)
			} else {
				t.progress.InTransaction = false
				t.progress.Outcome = "rolledBack"
				err = fmt.Errorf("%w。本次写入已回滚", err)
			}
		} else if req.Mode == "current" {
			t.progress.Outcome = "pending"
			err = fmt.Errorf("%w。已处理 %d 行，当前事务尚未提交，请核对或回滚", err, t.progress.Rows)
		} else if attempted {
			t.progress.Outcome = "partial"
			err = fmt.Errorf("%w。已处理 %d 行，失败批次也可能部分写入，请先核对再重试", err, t.progress.Rows)
		}
	}()
	if req.BatchSize <= 0 {
		req.BatchSize = 200
	}
	batchLimit := min(req.BatchSize, 500, 100000/len(indexes))
	size := 0
	flush := func() error {
		if len(request.Batch) == 0 {
			return nil
		}
		if e := ctx.Err(); e != nil {
			return e
		}
		attempted = true
		reply, e := t.fileRequest(ctx, req.SessionID, request)
		if e != nil {
			return fmt.Errorf("数据第 %d 至 %d 行%s: %w", t.progress.Rows+1, t.progress.Rows+int64(len(request.Batch)), plan.parameterHint(req, reply), e)
		}
		t.update(len(request.Batch), false)
		request.Batch = nil
		size = 0
		return nil
	}
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		row, readErr := read()
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return databaseFileIOError(readErr)
		}
		if err = plan.checks.validate(row, t.progress.Rows+int64(len(request.Batch))+1); err != nil {
			return err
		}
		values := row
		if len(indexes) != len(row) {
			values = make([]*string, len(indexes))
			for i, index := range indexes {
				values[i] = row[index]
			}
		}
		data, e := json.Marshal(values)
		if e != nil {
			return e
		}
		if len(data) > 2<<20 {
			return fmt.Errorf("数据第 %d 行超过单行传输限制 2 MiB", t.progress.Rows+int64(len(request.Batch))+1)
		}
		if len(request.Batch) >= batchLimit || size+len(data) > 2<<20 {
			if err = flush(); err != nil {
				return err
			}
		}
		size += len(data) + 1
		request.Batch = append(request.Batch, values)
	}
	// A writer may have modified or replaced the file while earlier
	// batches were in flight. Check at EOF before sending the final batch.
	if plan.verifySource != nil {
		if err = plan.verifySource(); err != nil {
			return err
		}
	}
	if err = flush(); err != nil {
		return err
	}
	// A change while the last batch was executing must be reported even
	// when the caller controls the transaction or writes were direct.
	if plan.verifySource != nil {
		if err = plan.verifySource(); err != nil {
			return err
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if req.Mode == "atomic" {
		// Once the transaction is being committed, await the definitive result.
		committing = true
		if _, err = t.fileRequest(context.WithoutCancel(ctx), req.SessionID, p.DBRequest{Action: "commit"}); err != nil {
			return err
		}
		t.progress.InTransaction = false
	}
	t.progress.Outcome = "committed"
	if req.Mode == "current" {
		t.progress.Outcome = "pending"
	}
	return nil
}
