package studio

import (
	"errors"
	"fmt"
	"io"
	"reflect"

	p "work-studio/pkg/agentprotocol"
)

type migrationReader struct {
	cursor   *compareCursor
	plan     *migrationPlan
	metadata p.DBResponse
	columns  []p.DBColumn
	rows     [][]*string
	count    int64
	finished bool
}

func (r *migrationReader) page(preview bool) error {
	c := r.cursor
	req := p.DBRequest{Action: "fetch", Cursor: c.cursor, Limit: migrationPageSize, Timeout: 180}
	if r.columns == nil {
		req.Action, req.SQL = "export", r.plan.sourceSQL
		if preview {
			req.SQL += " LIMIT 6"
		}
	}
	data, err := c.run(req)
	if err != nil {
		return err
	}
	if data.More != (data.Cursor != "") || len(data.Rows) > req.Limit || len(data.Rows) == 0 && (data.More || r.columns != nil) {
		return errors.New("源游标分页异常，传输已停止")
	}
	width := len(r.plan.fields)
	if r.plan.sqlite {
		width *= 2
	}
	if len(data.Columns) != width || r.columns != nil && !reflect.DeepEqual(r.columns, data.Columns) {
		return errors.New("源游标返回的字段数量或类型已变化")
	}
	if r.columns == nil {
		for i, f := range r.plan.fields {
			if data.Columns[i].Name != f.from.Name {
				return fmt.Errorf("源字段 %.128q 位置发生变化", f.from.Name)
			}
		}
		r.columns = data.Columns
	}
	c.cursor = data.Cursor
	r.rows = data.Rows
	return nil
}

// Sample the same prefix on preview and execution. Keep the complete values
// for validation and replay only in the current bounded page. The webview
// receives short excerpts and the inspection holds only a fingerprint.
func (r *migrationReader) sample(preview bool) (DatabaseMigrationPreview, string, error) {
	var out DatabaseMigrationPreview
	if err := r.page(preview); err != nil {
		return out, "", err
	}
	if len(r.rows) == 0 {
		return out, "", errors.New("源表没有可见数据")
	}
	n := min(len(r.rows), migrationSampleRows)
	more := len(r.rows) > n || r.cursor.cursor != ""
	digest := migrationDigest(r.rows[:n], more)
	out.More = more
	out.Columns = r.plan.names
	out.BatchSize = r.plan.batchSize
	out.Warnings = r.plan.warnings
	for i, row := range r.rows[:n] {
		converted, err := r.plan.convertRow(append([]*string(nil), row...), int64(i+1))
		if err != nil {
			return DatabaseMigrationPreview{}, "", err
		}
		if !preview {
			continue
		}
		for j, v := range converted {
			if v != nil && len(*v) > 160 {
				short := rowClip(*v, 160)
				converted[j] = &short
				out.Clipped = true
			}
		}
		out.Rows = append(out.Rows, converted)
	}
	return out, digest, nil
}

func (r *migrationReader) next() ([]*string, error) {
	if err := r.cursor.ctx.Err(); err != nil {
		return nil, err
	}
	if len(r.rows) == 0 && r.cursor.cursor != "" {
		if err := r.page(false); err != nil {
			return nil, err
		}
	}
	if len(r.rows) == 0 {
		if !r.finished {
			now, err := r.cursor.describe()
			if err != nil {
				return nil, err
			}
			if !sameMigrationMetadata(r.metadata, now) {
				return nil, errors.New("源表结构在读取期间发生变化")
			}
			r.finished = true
		}
		return nil, io.EOF
	}
	row := r.rows[0]
	r.rows = r.rows[1:]
	r.count++
	return r.plan.convertRow(row, r.count)
}

func sameMigrationMetadata(a, b p.DBResponse) bool {
	return reflect.DeepEqual(a.Columns, b.Columns) && reflect.DeepEqual(a.Indexes, b.Indexes) && reflect.DeepEqual(a.ForeignKeys, b.ForeignKeys)
}
