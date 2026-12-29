package studio

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	p "work-studio/pkg/agentprotocol"
)

// The tree may be collapsed, filtered or on a different page. Enumerate the
// clicked folder under the same transfer lock used to write the entire file.
func (s *Studio) DatabaseExportTables(ctx context.Context, path, id, catalog, schema string, render DatabaseInsertRenderer, report func(DatabaseFileProgress)) (DatabaseFileProgress, error) {
	return s.exportDatabaseFile(ctx, path, id, report, func(ctx context.Context, t *databaseTransfer, file *os.File) error {
		tables, err := listExportTables(t.session.engine, catalog, schema, func(req p.DBRequest) (p.DBResponse, error) {
			return s.DatabaseRun(ctx, id, req)
		})
		if err != nil {
			return err
		}
		return t.exportTables(ctx, file, tables, true, render)
	})
}

func listExportTables(engine, catalog, schema string, load func(p.DBRequest) (p.DBResponse, error)) ([]p.DBObject, error) {
	if strings.ContainsRune(catalog+schema, 0) {
		return nil, errors.New("无效的数据库或模式名称")
	}
	req := p.DBRequest{Action: "tables", ObjectType: "TABLE", Catalog: catalog, Schema: schema, Limit: p.DatabasePageLimit}
	var tables []p.DBObject
	seen := make(map[[4]string]bool)
	for {
		page, err := load(req)
		if err != nil {
			return nil, fmt.Errorf("读取表目录失败：%w", err)
		}
		if page.Truncated || page.More && len(page.Objects) == 0 {
			return nil, errors.New("表目录分页不完整，已停止导出")
		}
		for _, item := range page.Objects {
			// Older agents may mix views or system objects into a table page.
			if item.Catalog == "" {
				item.Catalog = catalog
			}
			if item.Schema == "" {
				item.Schema = schema
			}
			kind := strings.ToUpper(item.Type)
			switch kind {
			case "BASE TABLE", "SYSTEM VERSIONED", "PARTITIONED TABLE", "EXTERNAL TABLE":
				kind = "TABLE"
			}
			// Check even filtered entries so a legacy agent which ignores the
			// offset cannot keep returning the same page of views forever.
			key := [4]string{item.Catalog, item.Schema, item.Name, kind}
			if seen[key] {
				return nil, fmt.Errorf("表目录中重复出现 %q，请刷新后重试", item.Name)
			}
			seen[key] = true
			if kind != "TABLE" {
				continue
			}
			if item.Name == "" || strings.ContainsRune(item.Name+item.Catalog+item.Schema, 0) ||
				catalog != "" && item.Catalog != catalog ||
				schema != "" && item.Schema != schema && !(engine == "iris" && strings.EqualFold(item.Schema, schema)) {
				return nil, errors.New("表目录返回的对象与所选范围不匹配，请刷新后重试")
			}
			item.Comment = ""
			tables = append(tables, item)
		}
		if !page.More {
			break
		}
		// The wire byte budget can end a page before the row limit.
		req.Offset += len(page.Objects)
	}
	if len(tables) == 0 {
		return nil, errors.New("当前目录没有可导出的表")
	}
	return tables, nil
}

func (t *databaseTransfer) exportTables(ctx context.Context, file *os.File, tables []p.DBObject, folder bool, render DatabaseInsertRenderer) error {
	t.progress.TotalTables = len(tables)
	if render == nil {
		return t.studio.dumpDatabaseTables(ctx, t, tables, folder, file)
	}
	for _, table := range tables {
		if err := ctx.Err(); err != nil {
			return err
		}
		t.progress.Table = table.Name
		t.update(0, false)
		if err := t.exportInsertTable(ctx, file, table, folder, render); err != nil {
			return fmt.Errorf("导出表 %q 失败：%w", table.Name, err)
		}
		t.progress.Tables++
	}
	return nil
}

func (t *databaseTransfer) exportInsertTable(ctx context.Context, file *os.File, table p.DBObject, folder bool, render DatabaseInsertRenderer) error {
	id := t.progress.SessionID
	info, err := t.studio.DatabaseRun(ctx, id, p.DBRequest{
		Action: "describe", Catalog: table.Catalog, Schema: table.Schema, Table: table.Name, ObjectType: table.Type,
	})
	if err != nil {
		return err
	}
	if info.Truncated || info.More || len(info.Columns) == 0 {
		return errors.New("列结构不完整，无法生成 INSERT 语句")
	}
	fields := make(map[string]p.DBColumn, len(info.Columns))
	for _, c := range info.Columns {
		fields[c.Name] = c
	}
	target, _ := databaseTargetName(t.session.engine, info.Compatibility, table)
	if folder && t.session.engine == "postgresql" {
		// Partitions and inherited tables are enumerated individually. A plain
		// SELECT on a parent would also copy children outside this schema.
		target = "ONLY " + target
	}
	// SELECT * determines the row layout. Generated and identity flags
	// are only reliable on the table description, not result metadata.
	req := DatabaseExport{SessionID: id, SQL: "SELECT * FROM " + target}
	return t.exportRows(ctx, file, req, func(columns []p.DBColumn, rows [][]*string) error {
		for i, c := range columns {
			field, ok := fields[c.Name]
			if !ok {
				return fmt.Errorf("列 %q 与表结构不匹配，请刷新后重试", c.Name)
			}
			columns[i].Generated = field.Generated
			columns[i].AutoIncrement = field.AutoIncrement
		}
		return render(ctx, file, table, columns, rows)
	})
}
