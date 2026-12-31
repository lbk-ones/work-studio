package studio

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"work-studio/internal/agentruntime"
	"work-studio/internal/agentwire"
	"work-studio/internal/dbdrivers"
	p "work-studio/pkg/agentprotocol"
)

const (
	queryFilePage = 100
	queryFileRows = 100000
)

type DatabaseQueryFile struct {
	Token string `json:"token"`
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Size  int64  `json:"size"`
}

// Only the native picker creates a source. Neither an arbitrary path nor
// arbitrary SQL can be entered via DatabaseQueryFilePage.
type DatabaseQuerySource struct {
	path, driver, kind string
	info               os.FileInfo
	mu                 sync.Mutex
	cancel             context.CancelFunc
	released           bool
	// Owned by Query while cancel is non-nil. A concurrent Release then
	// requests cancellation and lets the query's defer close the worker.
	session string
}

type DatabaseFileFilter struct {
	Header     bool   `json:"header"`
	Text       bool   `json:"text"`
	Field      string `json:"field"`
	Operator   string `json:"operator"`
	Value      string `json:"value"`
	Order      string `json:"order"`
	Descending bool   `json:"descending"`
	Group      string `json:"group"`
	Offset     int    `json:"offset"`
}

type DatabaseQueryPage struct {
	Columns   []p.DBColumn `json:"columns"`
	Rows      [][]*string  `json:"rows"`
	More      bool         `json:"more"`
	Truncated bool         `json:"truncated"`
	ElapsedMS int64        `json:"elapsedMs"`
}

func NewDatabaseQuerySource(path, driver string) (*DatabaseQuerySource, DatabaseQueryFile, error) {
	var file DatabaseQueryFile
	var supported bool
	for _, d := range dbdrivers.Builtins() {
		if d.ID == driver && d.Engine == "duckdb" {
			supported = true
			break
		}
	}
	if !supported {
		return nil, file, errors.New("请选择内置 DuckDB 驱动")
	}
	if err := dbdrivers.ValidateQueryFile(path); err != nil {
		return nil, file, err
	}
	kind := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	switch kind {
	case "csv", "tsv", "json", "jsonl", "ndjson", "parquet":
	default:
		return nil, file, errors.New("请选择 CSV、TSV、JSON、JSONL 或 Parquet 文件")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || dbdrivers.ValidateQueryFile(real) != nil {
		return nil, file, errors.New("数据文件不存在或路径不支持")
	}
	stat, err := databaseFileIdentity(real)
	if err != nil || !stat.Mode().IsRegular() || stat.Size() <= 0 {
		return nil, file, errors.New("请选择非空的本机普通文件")
	}
	file = DatabaseQueryFile{Token: p.ID(), Name: filepath.Base(path), Kind: kind, Size: stat.Size()}
	return &DatabaseQuerySource{path: real, driver: driver, kind: kind, info: stat}, file, nil
}

func (src *DatabaseQuerySource) unchanged() error {
	stat, err := os.Lstat(src.path)
	if err != nil || !sameSource(stat, src.info) {
		return errors.New("源文件已变更或不可用，请重新选择")
	}
	return nil
}

func fileColumn(name string) (string, error) {
	if name == "" || !utf8.ValidString(name) || len(name) > 512 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", errors.New("该字段名过长或含有控制字符，无法用于查询")
	}
	return `f."` + strings.ReplaceAll(name, `"`, `""`) + `"`, nil
}

func (src *DatabaseQuerySource) statement(q DatabaseFileFilter) (p.DBRequest, error) {
	req := p.DBRequest{Action: "query", Limit: queryFilePage + 1, Timeout: 25}
	if q.Offset < 0 || q.Offset >= queryFileRows || len(q.Value) > 4096 || !utf8.ValidString(q.Value) || strings.ContainsRune(q.Value, 0) {
		return req, errors.New("偏移量或筛选值超出范围，请缩小查询范围")
	}
	// Wide rows may yield shorter pages, leaving an offset that isn't a
	// multiple of 100. Fetch at most one lookahead past the browsing cap.
	req.Limit = min(req.Limit, queryFileRows-q.Offset+1)
	path := filepath.ToSlash(src.path)
	req.Params = []*string{&path}
	var source string
	switch src.kind {
	case "csv", "tsv":
		delim := ","
		if src.kind == "tsv" {
			delim = "\t"
		}
		// Keep quoted empty strings distinct from missing fields. This is a
		// general file reader, so preserve literal backslash sequences.
		source = fmt.Sprintf("read_csv_auto(?, delim='%s', header=%t, all_varchar=%t, allow_quoted_nulls=false, sample_size=20480, hive_partitioning=false)", delim, q.Header, q.Text)
	case "parquet":
		source = "read_parquet(?, hive_partitioning=false)"
	case "json", "jsonl", "ndjson":
		format := "auto"
		if src.kind != "json" {
			format = "newline_delimited"
		}
		source = "read_json_auto(?, format='" + format + "', sample_size=20480, hive_partitioning=false)"
	default:
		return req, errors.New("未知的文件格式")
	}
	projection, where, order := "*", "", ""
	if q.Field != "" {
		field, err := fileColumn(q.Field)
		if err != nil {
			return req, err
		}
		switch q.Operator {
		case "contains":
			where = " WHERE contains(CAST(" + field + " AS VARCHAR), ?)"
		case "=", "<>", ">", "<", ">=", "<=":
			where = " WHERE " + field + " " + q.Operator + " ?"
		case "null":
			where = " WHERE " + field + " IS NULL"
		case "notnull":
			where = " WHERE " + field + " IS NOT NULL"
		default:
			return req, errors.New("无效的筛选条件")
		}
		if q.Operator != "null" && q.Operator != "notnull" {
			req.Params = append(req.Params, &q.Value)
		}
	}
	if q.Group != "" {
		field, err := fileColumn(q.Group)
		if err != nil {
			return req, err
		}
		projection = field + ` AS "分组值", COUNT(*) AS "行数"`
		order = " GROUP BY 1 ORDER BY 2 DESC, 1 ASC NULLS LAST"
	} else if q.Order != "" {
		field, err := fileColumn(q.Order)
		if err != nil {
			return req, err
		}
		order = " ORDER BY " + field
		if q.Descending {
			order += " DESC"
		}
		// DuckDB's top-N order for equal values changes with LIMIT/OFFSET.
		// A streaming row number preserves the input scan's order within
		// ties without adding a synthetic column to the returned grid.
		order += " NULLS LAST, row_number() OVER ()"
	}
	req.SQL = fmt.Sprintf("SELECT %s FROM %s AS f%s%s LIMIT %d OFFSET %d", projection, source, where, order, req.Limit, q.Offset)
	return req, nil
}

func (src *DatabaseQuerySource) Cancel() {
	src.mu.Lock()
	defer src.mu.Unlock()
	if src.cancel != nil {
		src.cancel()
	}
}

func (src *DatabaseQuerySource) Release(s *Studio) {
	src.mu.Lock()
	src.released = true
	if src.cancel != nil {
		src.cancel()
		src.mu.Unlock()
		return
	}
	id := src.session
	src.session = ""
	src.mu.Unlock()
	if id != "" {
		closeFileQuery(s, id)
	}
}

func closeFileQuery(s *Studio, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = s.DatabaseClose(ctx, id)
}

func (src *DatabaseQuerySource) open(ctx context.Context, s *Studio) error {
	id := p.ID()
	ep := &agentwire.DatabaseEndpoint{Engine: "duckdb", DriverID: src.driver, Database: ":memory:", ReadOnly: true, LocalQueryFile: src.path,
		Pool: p.DBPoolSettings{MaxConnections: 1, DisableReconnect: true}}
	reply, err := s.databaseCall(ctx, agentruntime.LocalDatabaseID, "", "", agentwire.DatabaseRequest{Operation: "open", SessionID: id, Endpoint: ep}, nil)
	if err != nil {
		return databaseFileDriverError(reply.Response, err, "无法打开临时数据库，请检查 DuckDB 驱动、JDK 和文件读取权限")
	}
	if !reply.Response.ReadOnly || reply.Response.SessionID != id {
		closeFileQuery(s, id)
		return errors.New("未能建立本机只读连接")
	}
	src.session = id
	return nil
}

func (src *DatabaseQuerySource) Query(ctx context.Context, s *Studio, q DatabaseFileFilter) (page DatabaseQueryPage, err error) {
	started := time.Now()
	req, err := src.statement(q)
	if err != nil {
		return page, err
	}
	src.mu.Lock()
	if src.released || src.cancel != nil {
		src.mu.Unlock()
		return page, errors.New("数据文件不可用或已有查询正在执行")
	}
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	src.cancel = cancel
	src.mu.Unlock()
	defer func() {
		cancel()
		src.mu.Lock()
		src.cancel = nil
		var closeID string
		if src.released || err != nil {
			closeID, src.session = src.session, ""
		}
		src.mu.Unlock()
		if closeID != "" {
			closeFileQuery(s, closeID)
		}
	}()
	if err = src.unchanged(); err != nil {
		return page, err
	}
	if src.session == "" {
		if err = src.open(ctx, s); err != nil {
			return page, err
		}
	}
	if err = src.unchanged(); err != nil {
		return page, err
	}
	res, err := s.DatabaseRun(ctx, src.session, req)
	if err != nil {
		if ctx.Err() != nil {
			return page, ctx.Err()
		}
		return page, queryFileDriverError(res, err, q)
	}
	if res.Cursor != "" {
		if released, releaseErr := s.DatabaseRun(ctx, src.session, p.DBRequest{Action: "release", Cursor: res.Cursor}); releaseErr != nil {
			return page, databaseFileDriverError(released, releaseErr, "临时查询结果释放失败，请重新读取文件")
		}
	}
	if err = src.unchanged(); err != nil {
		return page, err
	}
	if err = ctx.Err(); err != nil {
		return page, err
	}
	if (res.More || res.Cursor != "") && len(res.Rows) == 0 {
		return page, errors.New("单行超出读取上限，请精简文件内容")
	}
	count := min(len(res.Rows), req.Limit-1)
	page = DatabaseQueryPage{Columns: res.Columns, Rows: res.Rows[:count], More: res.More || res.Cursor != "" || len(res.Rows) > count,
		Truncated: res.Truncated, ElapsedMS: time.Since(started).Milliseconds()}
	return page, nil
}
