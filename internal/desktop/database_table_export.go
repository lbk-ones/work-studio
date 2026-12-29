package desktop

import (
	"context"
	"errors"
	"io"
	"time"

	"work-studio/internal/studio"
	p "work-studio/pkg/agentprotocol"
)

func (s *Service) DatabaseExportTable(ctx context.Context, id string, table p.DBObject, method string) (*studio.DatabaseFileProgress, error) {
	path, render, err := s.prepareTableExport(id, table.Name, method)
	if err != nil || path == "" {
		return nil, err
	}
	value, err := s.core.DatabaseExportTable(ctx, path, id, table, render, s.databaseProgress)
	return &value, err
}

func (s *Service) DatabaseExportTables(ctx context.Context, id, catalog, schema, method string) (*studio.DatabaseFileProgress, error) {
	name := "tables"
	if catalog != "" {
		name += "-" + catalog
	}
	if schema != "" {
		name += "-" + schema
	}
	path, render, err := s.prepareTableExport(id, name, method)
	if err != nil || path == "" {
		return nil, err
	}
	value, err := s.core.DatabaseExportTables(ctx, path, id, catalog, schema, render, s.databaseProgress)
	return &value, err
}

func (s *Service) prepareTableExport(id, name, method string) (string, studio.DatabaseInsertRenderer, error) {
	var render studio.DatabaseInsertRenderer
	switch method {
	case "tool":
	case "insert":
		render = func(ctx context.Context, out io.Writer, table p.DBObject, columns []p.DBColumn, rows [][]*string) error {
			return s.formatInsertPage(ctx, out, DatabaseInsertPage{Table: table, Columns: columns, Rows: rows}, func(token string) {
				s.app.Event.Emit("database:insert:"+id, token)
			})
		}
	default:
		return "", nil, errors.New("请选择表数据导出方式")
	}
	path, err := s.databaseExportPath(name, "sql")
	return path, render, err
}

type DatabaseInsertPage struct {
	Table   p.DBObject   `json:"table"`
	Columns []p.DBColumn `json:"columns"`
	Rows    [][]*string  `json:"rows"`
}

type insertChunk struct {
	sql, problem string
	more         bool
}

type insertPage struct {
	data   DatabaseInsertPage
	chunks chan insertChunk
	done   chan struct{}
}

// Only the one-time page token crosses the event bus. Keep the cursor and
// temporary file under the same transfer lock until the renderer has sent
// all chunks for this page. Bound the wait if the webview is reloaded.
func (s *Service) formatInsertPage(ctx context.Context, out io.Writer, data DatabaseInsertPage, notify func(string)) error {
	token := p.ID()
	page := &insertPage{data, make(chan insertChunk), make(chan struct{})}
	s.fileMu.Lock()
	if s.insertPages == nil {
		s.insertPages = make(map[string]*insertPage)
	}
	s.insertPages[token] = page
	s.fileMu.Unlock()
	defer func() {
		s.fileMu.Lock()
		delete(s.insertPages, token)
		close(page.done)
		s.fileMu.Unlock()
	}()
	notify(token)
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("生成 INSERT 语句超时，请重试")
		case part := <-page.chunks:
			if part.problem != "" {
				return errors.New(part.problem)
			}
			if len(part.sql) == 0 || len(part.sql) > 8<<20 {
				return errors.New("INSERT 数据块大小无效")
			}
			if _, err := io.WriteString(out, part.sql); err != nil {
				return err
			}
			if !part.more {
				return nil
			}
			timer.Reset(time.Minute)
		}
	}
}

var errInsertPageGone = errors.New("导出页已失效")

func (s *Service) DatabaseReadInsertPage(token string) (DatabaseInsertPage, error) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if page := s.insertPages[token]; page != nil {
		return page.data, nil
	}
	return DatabaseInsertPage{}, errInsertPageGone
}

func (s *Service) DatabaseWriteInsertPage(token, sql string, more bool, problem string) error {
	s.fileMu.Lock()
	page := s.insertPages[token]
	s.fileMu.Unlock()
	if page == nil {
		return errInsertPageGone
	}
	select {
	case page.chunks <- insertChunk{sql, problem, more}:
		return nil
	case <-page.done:
		return errInsertPageGone
	}
}
