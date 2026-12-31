package studio

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"work-studio/internal/dbdrivers"
	p "work-studio/pkg/agentprotocol"
)

var backupIncomplete = errors.New("结构或数据不完整、超限或已改变，请缩小范围并检查权限")

type backupConnection struct {
	task                                                     *backupTask
	session, worker, engine, version, catalog, schema, scope string
	readonly, transaction                                    bool
	profile                                                  DatabaseProfile
}

func (t *backupTask) connect(readonly bool) (*backupConnection, error) {
	t.phase("打开独立连接")
	s := t.manager.studio
	v, binding, err := s.backupProfile(t.ctx, t.request.ProfileID)
	if err != nil {
		return nil, err
	}
	if binding != t.binding {
		return nil, errors.New("保存的连接身份或权限已改变，请重新核对或配置计划")
	}
	if !readonly && v.ReadOnly {
		return nil, errors.New("只读连接不能恢复数据")
	}
	engine := dbdrivers.ProfileEngine(v.Engine, v.DriverID)
	t.record.Engine = engine
	connection, err := s.openDatabaseProfile(t.ctx, v.ID, databaseConnectOptions{inspection: readonly, backupTarget: binding})
	if err != nil {
		return nil, errors.New("无法打开备份专用连接，请检查 Agent 在线状态、驱动、连接和权限")
	}
	c := &backupConnection{task: t, session: connection.SessionID, engine: engine, version: connection.Version, readonly: readonly,
		catalog: connection.Catalog, scope: t.request.Scope, profile: v}
	if c.session == "" || connection.ReadOnly != readonly || connection.InTransaction || connection.Lost {
		c.close()
		return nil, errors.New("连接权限或事务状态不符合要求，已停止")
	}
	if engine == "postgresql" {
		c.schema = c.scope
		if c.catalog == "" {
			c.catalog = v.Database
		}
	} else {
		c.catalog = c.scope
	}
	return c, nil
}
func (c *backupConnection) close() {
	s := c.task.manager.studio
	c.release(s.DatabaseRun, s.DatabaseClose)
}

func (c *backupConnection) release(run func(context.Context, string, p.DBRequest) (p.DBResponse, error), closeSession func(context.Context, string) error) {
	if c.session == "" {
		return
	}
	if c.transaction {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		result, err := run(ctx, c.session, p.DBRequest{Action: "rollback", Timeout: 10})
		cancel()
		if err != nil || result.Error != "" || result.InTransaction {
			c.task.rollbackFailed = true
		}
	}
	// A timed-out rollback can spend its whole deadline waiting for the
	// Agent's acknowledgement. Always dispatch close with a fresh budget.
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	_ = closeSession(ctx, c.session)
	c.session = ""
}
func (c *backupConnection) run(q p.DBRequest) (p.DBResponse, error) {
	ctx := c.task.ctx
	if ctx.Err() != nil {
		return p.DBResponse{}, ctx.Err()
	}
	q.Sticky = true
	if q.Timeout == 0 {
		q.Timeout = 120
	}
	if q.Limit == 0 {
		q.Limit = 500
	}
	out, err := c.task.manager.studio.DatabaseRun(ctx, c.session, q)
	if err != nil || out.Error != "" {
		if q.Action == "beginSnapshot" || q.Action == "beginRestore" {
			return out, errors.New("无法建立所需隔离级别的事务，请升级 Agent 并检查数据库版本和权限")
		}
		// Driver diagnostics can include row values, credentials and SQL.
		message := "数据库操作失败，请检查驱动、权限、超时和约束"
		if state := out.SQLState; len(state) == 5 && strings.Trim(state, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") == "" {
			message += " (SQLState " + state + ")"
		}
		return out, errors.New(message)
	}
	switch q.Action {
	case "beginSnapshot", "beginRestore":
		c.transaction = true
	case "rollback", "commit":
		c.transaction = false
	}
	if out.SessionID != c.session || out.InTransaction != c.transaction || out.ReadOnly != c.readonly ||
		out.Lost || out.TransactionLost || out.ResetRequired || c.worker != "" && out.WorkerID != c.worker {
		return out, errors.New("备份连接、事务或只读状态已改变")
	}
	c.worker = out.WorkerID
	if out.Truncated {
		return out, errors.New("检测到被截断的字段，不会生成或使用不完整备份")
	}
	return out, nil
}
func backupQuery(sql string, values ...string) p.DBRequest {
	q := p.DBRequest{Action: "query", SQL: sql}
	for _, value := range values {
		q.Params = append(q.Params, &value)
		q.ParamTypes = append(q.ParamTypes, "VARCHAR")
	}
	return q
}
func (c *backupConnection) pages(req p.DBRequest, consume func(p.DBResponse) error) error {
	return readBackupPages(req, c.run, consume)
}
func readBackupPages(req p.DBRequest, run func(p.DBRequest) (p.DBResponse, error), consume func(p.DBResponse) error) error {
	// Preserve the initial wide-table parameter budget on every fetch.
	if req.Limit <= 0 || req.Limit > 500 {
		req.Limit = 500
	}
	var cursor string
	for {
		result, err := run(req)
		if err != nil {
			return err
		}
		if result.More != (result.Cursor != "") || result.More && cursor != "" && cursor != result.Cursor ||
			(cursor != "" || result.More) && len(result.Rows) == 0 || len(result.Rows) > req.Limit {
			return backupIncomplete
		}
		if err = consume(result); err != nil {
			return err
		}
		if !result.More {
			return nil
		}
		cursor = result.Cursor
		req = p.DBRequest{Action: "fetch", Cursor: cursor, Limit: req.Limit}
	}
}
func (c *backupConnection) single(q p.DBRequest) ([]*string, error) {
	out, err := c.run(q)
	if err != nil {
		return nil, err
	}
	if out.More || len(out.Rows) != 1 {
		return nil, backupIncomplete
	}
	return out.Rows[0], nil
}
func backupValue(row []*string, i int) string {
	if i < len(row) && row[i] != nil {
		return *row[i]
	}
	return ""
}
func (c *backupConnection) object(name string) p.DBObject {
	return p.DBObject{Catalog: c.catalog, Schema: c.schema, Name: name, Type: "TABLE"}
}
func (c *backupConnection) quoted(table string) (string, func(string) string) {
	return databaseTargetName(c.engine, "", c.object(table))
}

func (c *backupConnection) section(kind string, names []string, consume func([]*string) error) error {
	req, err := schemaCompareRequest(c.engine, c.catalog, c.schema, kind, names)
	if err != nil {
		return err
	}
	width := map[string]int{"tables": 6, "columns": 12, "indexes": 12, "foreignKeys": 11, "checks": 4}[kind]
	count := 0
	return c.pages(req, func(page p.DBResponse) error {
		count += len(page.Rows)
		if count > 20000 || kind == "tables" && count > 4000 {
			return backupIncomplete
		}
		for _, row := range page.Rows {
			if len(row) != width || !validBackupName(backupValue(row, 0)) || kind != "tables" && !validBackupName(backupValue(row, 1)) {
				return backupIncomplete
			}
			if err := consume(row); err != nil {
				return err
			}
		}
		return nil
	})
}
func (table *backupTable) details(kind string, row []*string) error {
	at := func(i int) string { return backupValue(row, i) }
	pos, _ := strconv.Atoi(at(2))
	if kind != "checks" && pos <= 0 {
		return backupIncomplete
	}
	name := at(1)
	switch kind {
	case "columns":
		if at(3) == "" || at(4) != "YES" && at(4) != "NO" {
			return backupIncomplete
		}
		table.Columns = append(table.Columns, backupColumn{Name: name, Position: pos, Type: at(3), Nullable: at(4) == "YES", Default: row[5],
			Extra: at(6), Generation: at(7), Collation: at(8), Comment: at(9), Charset: at(10), Owner: at(11)})
	case "indexes":
		if pos == 1 {
			table.Indexes = append(table.Indexes, backupIndex{Name: name, Kind: at(3), Method: at(8), Predicate: at(9), Comment: at(11)})
		}
		n := len(table.Indexes)
		if n == 0 {
			return backupIncomplete
		}
		idx := &table.Indexes[n-1]
		if idx.Name != name || pos != len(idx.Parts)+1 || at(4) == "" && at(5) == "" {
			return backupIncomplete
		}
		idx.Parts = append(idx.Parts, backupIndexPart{at(4), at(5), at(6), at(7), at(10)})
	case "foreignKeys":
		if pos == 1 {
			table.ForeignKeys = append(table.ForeignKeys, backupForeign{Name: name, Scope: at(4), Table: at(5), OnUpdate: at(7), OnDelete: at(8), Match: at(9), Options: at(10)})
		}
		n := len(table.ForeignKeys)
		if n == 0 {
			return backupIncomplete
		}
		fk := &table.ForeignKeys[n-1]
		if fk.Name != name || pos != len(fk.Columns)+1 || at(3) == "" || at(6) == "" || at(7) == "" || at(8) == "" {
			return backupIncomplete
		}
		fk.Columns = append(fk.Columns, at(3))
		fk.References = append(fk.References, at(6))
	case "checks":
		if at(2) == "" {
			return backupIncomplete
		}
		table.Checks = append(table.Checks, backupCheck{name, at(2), at(3)})
	}
	return nil
}

// Restored SERIAL/IDENTITY declarations get a same-width, default-bounds
// sequence. Do not silently discard a custom range or change the width.
func backupSequenceMax(typ string) int64 {
	switch typ {
	case "smallint":
		return math.MaxInt16
	case "integer":
		return math.MaxInt32
	case "bigint":
		return math.MaxInt64
	}
	return 0
}

func (c *backupConnection) tableSequence(name string, field *backupColumn) error {
	identity := strings.Contains(field.Extra, "AS IDENTITY")
	serial := field.Default != nil && strings.HasPrefix(*field.Default, "nextval(")
	if !identity && !serial {
		return nil
	}
	if serial && !backupSerialDefault.MatchString(*field.Default) {
		return errors.New("序列默认表达式不是受支持的独占序列")
	}
	q := backupQuery(`
SELECT n.nspname,seq.relname,s.seqincrement::text,s.seqcycle::text,s.seqmin::text,
       s.seqstart::text,s.seqcache::text,s.seqmax::text
 FROM pg_catalog.pg_depend d
 JOIN pg_catalog.pg_class t ON d.refobjid=t.oid
 JOIN pg_catalog.pg_namespace ns ON ns.oid=t.relnamespace
 JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attnum=d.refobjsubid
 JOIN pg_catalog.pg_class seq ON seq.oid=d.objid AND seq.relkind='S'
 JOIN pg_catalog.pg_namespace n ON n.oid=seq.relnamespace
 JOIN pg_catalog.pg_sequence s ON s.seqrelid=seq.oid
 WHERE d.refclassid='pg_catalog.pg_class'::regclass AND d.classid=d.refclassid AND d.deptype IN ('a','i')
 AND s.seqtypid=a.atttypid
 AND NOT EXISTS (
     SELECT 1 FROM pg_catalog.pg_depend dep
     JOIN pg_catalog.pg_attrdef ad ON dep.classid='pg_catalog.pg_attrdef'::regclass AND dep.objid=ad.oid
     WHERE dep.refclassid=d.refclassid AND dep.refobjid=seq.oid
       AND (ad.adrelid<>a.attrelid OR ad.adnum<>a.attnum)
 )
 AND (d.deptype='i' OR EXISTS (
     SELECT 1 FROM pg_catalog.pg_attrdef ad
     JOIN pg_catalog.pg_depend dep ON dep.classid='pg_catalog.pg_attrdef'::regclass AND dep.objid=ad.oid
     WHERE ad.adrelid=t.oid AND ad.adnum=a.attnum AND dep.refclassid=d.refclassid AND dep.refobjid=seq.oid
 ))
 AND ns.nspname=? AND t.relname=? AND a.attname=?`, c.scope, name, field.Name)
	row, err := c.single(q)
	maximum := backupSequenceMax(field.Type)
	if err != nil || backupValue(row, 0) != c.scope || !validBackupName(backupValue(row, 1)) ||
		backupValue(row, 2) != "1" || backupValue(row, 3) != "false" || backupValue(row, 4) != "1" ||
		backupValue(row, 5) != "1" || backupValue(row, 6) != "1" ||
		maximum == 0 || backupValue(row, 7) != strconv.FormatInt(maximum, 10) {
		return errors.New("只支持同模式中列独占、与列类型一致、从 1 递增且使用默认上限及缓存的普通序列")
	}
	seq := &backupSequence{Scope: c.scope, Name: backupValue(row, 1)}
	qualified, _ := c.quoted(seq.Name)
	state, err := c.single(backupQuery("SELECT last_value::text,is_called::text FROM " + qualified))
	if err != nil {
		return err
	}
	next, err := strconv.ParseInt(backupValue(state, 0), 10, 64)
	called := backupValue(state, 1)
	if err != nil || next <= 0 || next > maximum || next == maximum && called == "true" ||
		called != "true" && called != "false" {
		return errors.New("序列状态超出范围")
	}
	if called == "true" {
		next++
	}
	seq.Next = next
	field.Sequence = seq
	return nil
}
func backupMyNext(ddl string) uint64 {
	if match := backupMyAuto.FindStringSubmatch(ddl); match != nil {
		value, _ := strconv.ParseUint(match[1], 10, 64)
		return value
	}
	return 1
}
func (c *backupConnection) catalogTables(selected []string, source bool) (map[string]*backupTable, error) {
	if _, err := c.single(backupQuery("SELECT schema_name FROM information_schema.schemata WHERE schema_name=?", c.scope)); err != nil {
		return nil, errors.New("选定数据库或模式不可见，请检查名称和权限")
	}
	tables := map[string]*backupTable{}
	bytes := 0
	for start := 0; ; start += 64 {
		names := selected[start:min(start+64, len(selected))]
		err := c.section("tables", names, func(row []*string) error {
			name := backupValue(row, 0)
			if len(names) > 0 && !slices.Contains(names, name) {
				return backupIncomplete
			}
			if backupValue(row, 1) != "table" {
				if len(names) > 0 {
					return errors.New("指定名称已被视图、序列或其他非基础表对象占用")
				}
				return nil
			}
			if len(tables) >= backupTableLimit || tables[name] != nil {
				return backupIncomplete
			}
			t := &backupTable{Name: name, Engine: backupValue(row, 2), Collation: backupValue(row, 3), Comment: backupValue(row, 4), Options: backupValue(row, 5)}
			upper := strings.ToUpper(t.Options)
			if c.engine == "mysql" && !strings.EqualFold(t.Engine, "InnoDB") || strings.Contains(upper, "PARTITION") ||
				strings.Contains(upper, "INHERITS") || strings.Contains(upper, "RLS") || strings.Contains(upper, "TEMPORARY") {
				return errors.New("不支持非 InnoDB、分区、继承、临时表或行安全策略表")
			}
			tables[name] = t
			return nil
		})
		if err != nil {
			return nil, err
		}
		if start+64 >= len(selected) {
			break
		}
	}
	if source && (len(tables) == 0 || len(selected) > 0 && len(selected) != len(tables)) {
		return nil, errors.New("未找到全部选定的基础表，请检查名称和权限")
	}
	names := make([]string, 0, len(tables))
	for name := range tables {
		names = append(names, name)
	}
	slices.Sort(names)
	for batch := range slices.Chunk(names, 64) {
		if c.engine == "postgresql" {
			// A parent selected without its children otherwise reads inherited
			// rows, silently folding those children into the parent on restore.
			query := "SELECT 1 FROM pg_catalog.pg_inherits h JOIN pg_catalog.pg_class t ON t.oid=h.inhparent JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace WHERE n.nspname=? AND t.relname IN (?"
			res, err := c.run(backupQuery(query+strings.Repeat(",?", len(batch)-1)+") LIMIT 1", append([]string{c.scope}, batch...)...))
			if err != nil {
				return nil, err
			}
			if len(res.Rows) != 0 {
				return nil, errors.New("不支持 PostgreSQL 继承父表")
			}
		}
		for _, kind := range []string{"columns", "indexes", "foreignKeys", "checks"} {
			if err := c.section(kind, batch, func(row []*string) error {
				table := tables[backupValue(row, 0)]
				if table == nil || !slices.Contains(batch, table.Name) {
					return backupIncomplete
				}
				for _, v := range row {
					bytes += 24
					if v != nil {
						bytes += len(*v)
					}
				}
				if bytes > backupFrameLimit {
					return backupIncomplete
				}
				return table.details(kind, row)
			}); err != nil {
				return nil, err
			}
		}
		if !source {
			query := "SELECT 1 FROM information_schema.triggers WHERE event_object_schema=? AND event_object_table IN (?"
			if c.engine == "postgresql" {
				query = "SELECT 1 FROM pg_catalog.pg_class t JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace WHERE (t.relhasrules OR EXISTS (SELECT 1 FROM pg_catalog.pg_trigger g WHERE t.oid=g.tgrelid AND NOT g.tgisinternal)) AND n.nspname=? AND t.relname IN (?"
			}
			q := backupQuery(query+strings.Repeat(",?", len(batch)-1)+") LIMIT 1", append([]string{c.scope}, batch...)...)
			res, err := c.run(q)
			if err != nil {
				return nil, err
			}
			if len(res.Rows) != 0 {
				return nil, errors.New("目标表含用户触发器或规则，请先在隔离环境核对恢复副作用")
			}
		}
	}
	for _, name := range names {
		table := tables[name]
		slices.SortFunc(table.Columns, func(a, b backupColumn) int { return a.Position - b.Position })
		if table.writable() == 0 || len(table.Columns) > 4096 {
			return nil, backupIncomplete
		}
		for i := range table.Columns {
			field := &table.Columns[i]
			if field.Position != i+1 {
				return nil, backupIncomplete
			}
			if c.engine == "postgresql" {
				if err := c.tableSequence(name, field); err != nil {
					return nil, err
				}
			}
		}
		if source {
			ddl, err := c.run(p.DBRequest{Action: "ddl", Catalog: c.catalog, Schema: c.schema, Table: name, ObjectType: "TABLE"})
			if err != nil || ddl.DDL == "" || ddl.More {
				return nil, fmt.Errorf("未能读取表 %.100q 的建表定义", name)
			}
			bytes += len(ddl.DDL)
			if bytes > backupFrameLimit {
				return nil, backupIncomplete
			}
			table.DDL = ddl.DDL
			if c.engine == "mysql" && slices.ContainsFunc(table.Columns, func(f backupColumn) bool {
				return strings.EqualFold(f.Extra, "auto_increment")
			}) {
				table.AutoIncrement = backupMyNext(ddl.DDL)
			}
		}
	}
	return tables, nil
}

// Parents must precede children. Never disable FK validation or quietly
// drop objects outside an explicitly selected scope.
func backupOrder(scope string, tables map[string]*backupTable) ([]backupTable, error) {
	names := make([]string, 0, len(tables))
	for name := range tables {
		names = append(names, name)
	}
	slices.Sort(names)
	state := map[string]int{}
	ordered := make([]backupTable, 0, len(tables))
	var visit func(string) error
	visit = func(name string) error {
		switch state[name] {
		case 1:
			return errors.New("外键依赖包含环或自引用，请使用原生备份工具")
		case 2:
			return nil
		}
		state[name] = 1
		table := tables[name]
		for _, fk := range table.ForeignKeys {
			if fk.Scope != scope || tables[fk.Table] == nil {
				return errors.New("存在跨范围外键，请同时选择当前范围内的全部被引用表")
			}
			if err := visit(fk.Table); err != nil {
				return err
			}
		}
		state[name] = 2
		ordered = append(ordered, *table)
		return nil
	}
	for _, name := range names {
		if err := visit(name); err != nil {
			return nil, err
		}
	}
	return ordered, nil
}
