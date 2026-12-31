package studio

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	p "work-studio/pkg/agentprotocol"
)

var (
	errCheckQuery   = errors.New("只读校验失败，请检查 Agent 版本、连接、目录及读取权限")
	errCheckSession = errors.New("只读连接或快照状态异常，未采纳本次校验结果")
)

type databaseCheckReader struct {
	engine, scope, session, worker string
	run                            func(context.Context, string, p.DBRequest) (p.DBResponse, error)
	authorized                     func(context.Context) bool
}

func (r *databaseCheckReader) call(ctx context.Context, action, sql string, width, limit int, args ...string) ([][]*string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A revocation can race opening the connection or a metadata read.
	// Stop before the next read, while always allowing snapshot cleanup.
	if action != "rollback" && (r.authorized == nil || !r.authorized(ctx)) {
		return nil, errCheckIdentity
	}
	req := p.DBRequest{Action: action, SQL: sql, Sticky: true, Timeout: 30, Limit: limit}
	if deadline, ok := ctx.Deadline(); ok {
		req.Timeout = min(req.Timeout, max(1, int(time.Until(deadline)/time.Second)+1))
	}
	for _, arg := range args {
		req.Params = append(req.Params, &arg)
		req.ParamTypes = append(req.ParamTypes, "VARCHAR")
	}
	reply, err := r.run(ctx, r.session, req)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || reply.Error != "" {
		// JDBC errors can contain server addresses, SQL and data values.
		return nil, errCheckQuery
	}
	if reply.SessionID != r.session || !reply.ReadOnly || reply.InTransaction != (action != "rollback") ||
		reply.Lost || reply.ResetRequired || reply.TransactionLost || reply.Truncated || reply.More || reply.Cursor != "" ||
		r.worker != "" && r.worker != reply.WorkerID || len(reply.Rows) > limit {
		return nil, errCheckSession
	}
	r.worker = reply.WorkerID
	for _, row := range reply.Rows {
		if len(row) != width {
			return nil, errCheckSession
		}
		for _, cell := range row {
			if cell == nil {
				return nil, errCheckSession
			}
		}
	}
	return reply.Rows, nil
}
func (r *databaseCheckReader) qualified(table string) (string, func(string) string) {
	obj := p.DBObject{Name: table, Type: "TABLE"}
	if r.engine == "mysql" {
		obj.Catalog = r.scope
	} else {
		obj.Schema = r.scope
	}
	return databaseTargetName(r.engine, "", obj)
}

func (r *databaseCheckReader) tableExists(ctx context.Context, name string) (bool, error) {
	sql := `SELECT t.table_name,t.table_type FROM information_schema.tables t
 WHERE t.table_schema=? AND t.table_name=? LIMIT 2`
	if r.engine == "postgresql" {
		sql = `SELECT t.relname::text, CASE WHEN t.relkind='r' AND NOT t.relispartition AND NOT t.relrowsecurity
         AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_inherits h WHERE h.inhrelid=t.oid OR h.inhparent=t.oid)
       THEN 'BASE TABLE' ELSE 'other' END
 FROM pg_catalog.pg_class t JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
 WHERE n.nspname=? AND t.relname=? LIMIT 2`
	}
	rows, err := r.call(ctx, "query", sql, 2, 2, r.scope, name)
	if err != nil {
		return false, err
	}
	return len(rows) == 1 && *rows[0][0] == name && *rows[0][1] == "BASE TABLE", nil
}

func (r *databaseCheckReader) checkColumns(ctx context.Context, spec databaseRequirements, out *DatabaseCheckResult) error {
	if len(spec.fields) == 0 {
		return nil
	}
	sql := `SELECT c.column_name,c.column_type,'' FROM information_schema.columns c
 WHERE c.table_schema=? AND c.table_name=? AND c.column_name IN (?`
	if r.engine == "postgresql" {
		sql = `SELECT a.attname::text,pg_catalog.format_type(a.atttypid,a.atttypmod),ns.nspname::text
 FROM pg_catalog.pg_class t JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
 JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attnum>0 AND NOT a.attisdropped
 JOIN pg_catalog.pg_type ty ON ty.oid=a.atttypid JOIN pg_catalog.pg_namespace ns ON ns.oid=ty.typnamespace
 WHERE n.nspname=? AND t.relname=? AND a.attname IN (?`
	}
	sql += strings.Repeat(",?", len(spec.fields)-1) + ") LIMIT 33"
	args := []string{r.scope, spec.table}
	expected := map[string]bool{}
	for _, field := range spec.fields {
		args = append(args, field.name)
		expected[field.name] = true
	}
	rows, err := r.call(ctx, "query", sql, 3, databaseCheckFields+1, args...)
	if err != nil {
		return err
	}
	columns := map[string][2]string{}
	for _, row := range rows {
		key := *row[0]
		if !expected[key] || *row[1] == "" {
			return errCheckSession
		}
		delete(expected, key)
		columns[key] = [2]string{*row[1], *row[2]}
	}
	target, quote := r.qualified(spec.table)
	for _, field := range spec.fields {
		col, ok := columns[field.name]
		if !ok {
			out.Missing = append(out.Missing, field.name)
			if typ := field.suggestedType(r.engine); typ != "" && databaseCheckIdentifier(r.scope) {
				out.Suggestions = append(out.Suggestions, "-- ALTER TABLE "+target+" ADD COLUMN "+quote(field.name)+" "+typ+" NULL;")
			}
		} else if !field.matches(r.engine, col[0], col[1]) {
			out.Mismatched = append(out.Mismatched, field.name+" "+field.typ)
		}
	}
	return nil
}

func databaseCheckAggregate(spec databaseRequirements, target string) string {
	lower := max(0, spec.minimum)
	bound := max(1, lower)
	predicate := fmt.Sprintf("COUNT(*) >= %d", lower)
	if spec.maximum >= 0 {
		bound = spec.maximum + 1
		predicate += fmt.Sprintf(" AND COUNT(*) <= %d", spec.maximum)
	}
	// The worker receives a single pass bit. Even an upper-bound check
	// consumes at most max+1 visible entries, never an unrestricted COUNT.
	return fmt.Sprintf("SELECT CASE WHEN %s THEN 1 ELSE 0 END FROM (SELECT 1 AS marker FROM %s LIMIT %d) AS ws_sample", predicate, target, bound)
}

func (r *databaseCheckReader) inspect(ctx context.Context, spec databaseRequirements, out *DatabaseCheckResult) error {
	rows, err := r.call(ctx, "query", "SELECT schema_name FROM information_schema.schemata WHERE schema_name=? LIMIT 2", 1, 2, r.scope)
	if err != nil {
		return err
	}
	if len(rows) != 1 || *rows[0][0] != r.scope {
		out.Review, out.Summary = "required", "目标数据库或模式不可见，请核对范围和权限"
		return nil
	}
	if spec.table == "" {
		out.Review, out.Summary = "passed", "连接及范围可见性校验通过"
		return nil
	}
	exists, err := r.tableExists(ctx, spec.table)
	if err != nil {
		return err
	}
	if !exists {
		out.Review, out.Summary = "required", "目标基础表不可见或不是受支持的普通表，请核对定义和权限"
		return nil
	}
	name, _ := r.qualified(spec.table)
	if r.engine == "postgresql" {
		name = "ONLY " + name
	}
	// Resolve the object and verify table access without fetching rows.
	if rows, err = r.call(ctx, "query", "SELECT 1 FROM "+name+" LIMIT 0", 1, 1); err != nil || len(rows) != 0 {
		if err != nil {
			return err
		}
		return errCheckSession
	}
	if r.engine == "mysql" {
		// The InnoDB dictionary does not share the data snapshot. Confirm
		// the base table again after the SELECT has acquired a metadata lock.
		exists, err = r.tableExists(ctx, spec.table)
		if err != nil {
			return err
		}
		if !exists {
			return errCheckSession
		}
	}
	if err = r.checkColumns(ctx, spec, out); err != nil {
		return err
	}
	if len(out.Missing)+len(out.Mismatched) > 0 {
		out.Review = "required"
		out.Summary = fmt.Sprintf("字段校验未通过，缺少 %d 项，类型不符 %d 项", len(out.Missing), len(out.Mismatched))
		if spec.minimum >= 0 || spec.maximum >= 0 {
			out.Summary += "。未检查行数范围"
		}
		return nil
	}
	if spec.minimum >= 0 || spec.maximum >= 0 {
		rows, err = r.call(ctx, "query", databaseCheckAggregate(spec, name), 1, 1)
		if err != nil {
			return err
		}
		if len(rows) != 1 || *rows[0][0] != "0" && *rows[0][0] != "1" {
			return errCheckSession
		}
		if *rows[0][0] != "1" {
			out.Review, out.Summary = "required", "行数不满足配置范围"
			return nil
		}
	}
	out.Review, out.Summary = "passed", fmt.Sprintf("基础表及 %d 个必需字段校验通过", len(spec.fields))
	if spec.minimum >= 0 || spec.maximum >= 0 {
		out.Summary += "，行数符合配置范围"
	}
	return nil
}
