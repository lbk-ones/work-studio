package studio

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	p "work-studio/pkg/agentprotocol"
)

func (c *backupConnection) scan(t backupTable, consume func([][]*string) error) error {
	plan, err := c.statements(t)
	if err != nil {
		return err
	}
	q := p.DBRequest{Action: "export", SQL: plan.selectRows, Limit: min(500, 100000/len(plan.fields))}
	return c.pages(q, func(page p.DBResponse) error {
		if len(page.Columns) != len(plan.fields) {
			return backupIncomplete
		}
		for i, column := range page.Columns {
			if column.Name != plan.fields[i] {
				return backupIncomplete
			}
		}
		for _, row := range page.Rows {
			if len(row) != len(plan.fields) {
				return backupIncomplete
			}
			for _, i := range plan.auto {
				if row[i] == nil || *row[i] == "0" {
					return errors.New("自增列含零或 NULL，无法保证精确恢复")
				}
			}
			for _, i := range plan.timestamps {
				if row[i] != nil && strings.Trim(*row[i], "0.") == "" {
					return errors.New("存在无法精确恢复的 MySQL 零时间戳")
				}
			}
		}
		if len(page.Rows) == 0 {
			return nil
		}
		return consume(page.Rows)
	})
}
func (t *backupTask) backup() error {
	c, err := t.connect(true)
	if err != nil {
		return err
	}
	defer c.close()
	t.phase("读取可重复读快照")
	if _, err = c.run(p.DBRequest{Action: "beginSnapshot"}); err != nil {
		return err
	}
	tables, err := c.catalogTables(t.request.Tables, true)
	if err != nil {
		return err
	}
	ordered, err := backupOrder(c.scope, tables)
	if err != nil {
		return err
	}
	for _, table := range ordered {
		if _, err = c.statements(table); err != nil {
			return err
		}
	}
	t.record.Total = len(ordered)
	manifest := &backupManifest{ID: t.record.ID, Scope: c.scope, Engine: c.engine, Version: c.version, Tables: ordered}
	expected := backupContents{Manifest: manifest, Counts: make([]backupCount, len(ordered))}
	s := t.manager.studio
	root, err := s.backupRoot(true)
	if err != nil {
		return backupIO
	}
	defer root.Close()
	part, final := t.record.ID+".part", t.record.ID+".wsbak"
	output, err := createBackupOutput(root, final, part)
	if err != nil {
		return err
	}
	defer output.close()
	file := output.file
	writer, err := s.newBackupEncoder(file, manifest)
	if err != nil {
		return err
	}
	for i, table := range ordered {
		t.record.Table = table.Name
		t.phase("压缩并加密数据")
		err = c.scan(table, func(rows [][]*string) error {
			frame := backupFrame{Table: i, Rows: rows}
			if err := expected.accept(frame, i); err != nil {
				return err
			}
			if err := writer.frame(frame); err != nil {
				return err
			}
			t.record.Rows, t.record.Bytes = expected.Rows, writer.size
			t.report(false)
			return t.ctx.Err()
		})
		if err != nil {
			return err
		}
		t.record.Tables++
	}
	t.record.Table = ""
	t.phase("复核结构及事务状态")
	if c.engine == "mysql" {
		// The MySQL dictionary itself is not the InnoDB row snapshot. A DDL
		// change between catalog discovery and the first table lock invalidates it.
		again, err := c.catalogTables(t.request.Tables, true)
		if err != nil {
			return err
		}
		if len(again) != len(ordered) {
			return backupIncomplete
		}
		for _, table := range ordered {
			if !compatibleBackup(&table, again[table.Name], c.scope, c.scope) {
				return backupIncomplete
			}
		}
	}
	if _, err = c.run(p.DBRequest{Action: "rollback"}); err != nil {
		return err
	}
	c.close()
	if err = writer.frame(backupFrame{End: expected.Counts}); err != nil {
		return err
	}
	t.record.Bytes = writer.size
	t.phase("验证文件、认证标签与行数")
	if err = file.Sync(); err != nil {
		return backupIO
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return backupIO
	}
	verified, err := s.readBackup(t.ctx, file, t.record.ID, nil)
	if err != nil {
		return err
	}
	if verified.Rows != expected.Rows || len(verified.Counts) != len(expected.Counts) {
		return invalidBackup
	}
	for i, count := range verified.Counts {
		if count != expected.Counts[i] {
			return invalidBackup
		}
	}
	if err = t.checkpointArchive(verified); err != nil {
		return err
	}
	if err = output.publish(t.ctx); err != nil {
		return err
	}
	t.record.Message = "备份已校验并保存"
	return nil
}

func (c *backupConnection) reviewRestore(info backupContents, create bool) (*backupReview, error) {
	imported := c.task.archive.Action == "import"
	if imported && create {
		return nil, errors.New("导入的便携备份仅可恢复到已建立的同构空表")
	}
	var names, ddl []string
	for _, table := range info.Manifest.Tables {
		names = append(names, table.Name)
	}
	if backupScope(c.scope, names) != nil {
		return nil, invalidBackup
	}
	target, err := c.catalogTables(names, false)
	if err != nil {
		return nil, err
	}
	size := 0
	mysqlUTC := false
	for _, table := range info.Manifest.Tables {
		plan, err := c.statements(table)
		if err != nil {
			return nil, err
		}
		mysqlUTC = mysqlUTC || len(plan.timestamps) > 0
		if dest := target[table.Name]; dest != nil {
			if !compatibleBackup(&table, dest, info.Manifest.Scope, c.scope) {
				return nil, fmt.Errorf("表 %.100q 与备份结构不同，禁止覆盖", table.Name)
			}
			if err = c.empty(table.Name, false); err != nil {
				return nil, err
			}
			continue
		}
		if !create {
			return nil, fmt.Errorf("目标缺少表 %.100q，请先建立同构空表或明确允许自动建表", table.Name)
		}
		statements, err := c.createTable(table)
		if err != nil {
			return nil, fmt.Errorf("表 %.100q，%w", table.Name, err)
		}
		for _, sql := range statements {
			size += len(sql)
			if len(sql) > 512<<10 || size > 1<<20 {
				return nil, errors.New("建表脚本过大，请先建立同构空表")
			}
			ddl = append(ddl, sql)
		}
	}
	targetName := c.profile.Name + " / " + c.scope
	if c.engine == "postgresql" {
		targetName = c.profile.Name + " / " + c.catalog + " / " + c.scope
	}
	prefix := "恢复 "
	if c.profile.Production {
		prefix = "生产恢复 "
	}
	notice := "仅写入空表。数据读回核对通过后一次提交。"
	if c.engine == "mysql" && len(ddl) > 0 {
		notice += " MySQL 建表单独提交，中途失败或取消时可能留下空表。"
	}
	if mysqlUTC {
		notice += " 为避免夏令时回拨丢失精度，MySQL TIMESTAMP 在专用写连接中按 UTC 恢复。"
	}
	if imported {
		notice += " 便携包来自外部，请确认来源可信。仅使用目标表定义，序列下限按目标已有状态和实际写入值核对。"
	}
	content, _ := json.Marshal([]any{info.SHA256, c.catalog, c.scope, names, ddl})
	return &backupReview{DatabaseBackupReview: DatabaseBackupReview{
		ID: p.ID(), ArchiveID: info.Manifest.ID, ProfileID: c.profile.ID, Scope: c.scope, Database: c.catalog,
		Production: c.profile.Production, Confirmation: prefix + targetName, Expires: time.Now().Add(10 * time.Minute).UnixMilli(),
		Tables: names, Rows: info.Rows, DDL: ddl, Warning: notice,
	}, binding: c.task.binding, create: create, fingerprint: secretHash(string(content))}, nil
}
func (c *backupConnection) empty(name string, lock bool) error {
	qualified, _ := c.quoted(name)
	if lock && c.engine == "postgresql" {
		if _, err := c.run(backupQuery("LOCK TABLE " + qualified + " IN ACCESS EXCLUSIVE MODE NOWAIT")); err != nil {
			return err
		}
	}
	sql := "SELECT 1 FROM " + qualified + " LIMIT 1"
	if lock && c.engine == "mysql" {
		sql += " FOR UPDATE"
	}
	result, err := c.run(backupQuery(sql))
	if err != nil {
		return err
	}
	if result.More || len(result.Rows) != 0 {
		return fmt.Errorf("表 %.100q 已有记录，禁止覆盖或追加", name)
	}
	return nil
}
func (c *backupConnection) insert(q p.DBRequest, rows [][]*string) error {
	// Bound both wire bytes and total parameter count, including wide rows.
	for len(rows) > 0 {
		size := len(q.SQL) + 4096
		n := 0
		for ; n < len(rows) && n < 500 && (n+1)*len(q.ParamTypes) <= 100000; n++ {
			payload, err := json.Marshal(rows[n])
			if err != nil || size+len(payload) > 2<<20 {
				break
			}
			size += len(payload) + 1
		}
		if n == 0 {
			return errors.New("单行超过恢复参数上限")
		}
		q.Batch = rows[:n]
		result, err := c.run(q)
		if err != nil {
			return err
		}
		if result.Affected > int64(n) {
			return errors.New("恢复影响行数异常")
		}
		rows = rows[n:]
	}
	return nil
}
func (c *backupConnection) updateSequences(source backupTable, target *backupTable) error {
	name, quote := c.quoted(source.Name)
	for i, col := range source.Columns {
		if col.Sequence == nil {
			continue
		}
		actual := target.Columns[i].Sequence
		if actual == nil || actual.Scope != c.scope {
			return backupIncomplete
		}
		values, err := c.single(backupQuery("SELECT max(" + quote(col.Name) + ")::text FROM " + name))
		if err != nil {
			return err
		}
		next := max(col.Sequence.Next, actual.Next)
		if value := backupValue(values, 0); value != "" {
			high, err := strconv.ParseInt(value, 10, 64)
			if err != nil || high == math.MaxInt64 {
				return errors.New("无法安全调整序列")
			}
			next = max(next, high+1)
		}
		if next == actual.Next {
			continue
		}
		sequence, _ := c.quoted(actual.Name)
		// RESTART, unlike setval, rolls back with the data transaction.
		if _, err = c.run(backupQuery("ALTER SEQUENCE " + sequence + " RESTART WITH " + strconv.FormatInt(next, 10))); err != nil {
			return err
		}
	}
	return nil
}

func (t *backupTask) restore(file *os.File, info backupContents) error {
	preview := t.request.Action == "preview"
	c, err := t.connect(preview)
	if err != nil {
		return err
	}
	defer c.close()
	t.phase("预检目标结构、依赖及空表")
	begin := "beginRestore"
	if preview {
		begin = "beginSnapshot"
	}
	if _, err = c.run(p.DBRequest{Action: begin}); err != nil {
		return err
	}
	if !preview && c.engine == "postgresql" {
		row, err := c.single(backupQuery("SELECT pg_catalog.current_setting('transaction_isolation')"))
		if err != nil || backupValue(row, 0) != "read committed" {
			return errors.New("无法核对 PostgreSQL 锁表后最新数据，请升级 Agent 并检查事务隔离级别")
		}
	}
	review, err := c.reviewRestore(info, t.request.CreateMissing)
	if err != nil {
		return err
	}
	if preview {
		if _, err = c.run(p.DBRequest{Action: "rollback"}); err != nil {
			return err
		}
		// A second window can review the same archive and target. Keep the
		// task that produced this review distinct from its one-use grant.
		review.PreviewID = t.record.ID
		t.review = review
		t.record.Message = "预检通过，尚未写入。请在 10 分钟内核对目标并确认"
		return nil
	}
	if t.review == nil || t.review.fingerprint != review.fingerprint || t.review.Expires <= time.Now().UnixMilli() {
		return errors.New("目标状态已变化或确认已过期，请重新预检")
	}
	if len(review.DDL) > 0 {
		t.phase("创建已确认的缺失表")
		if c.engine == "mysql" {
			if _, err = c.run(p.DBRequest{Action: "rollback"}); err != nil {
				return err
			}
			t.nonAtomic = true
		}
		for _, statement := range review.DDL {
			if _, err = c.run(backupQuery(statement)); err != nil {
				return err
			}
		}
		if c.engine == "mysql" {
			if _, err = c.run(p.DBRequest{Action: "beginRestore"}); err != nil {
				return err
			}
		}
	}
	t.phase("锁定目标表并重新核对")
	for _, name := range review.Tables {
		if err = c.empty(name, true); err != nil {
			return err
		}
	}
	targets, err := c.catalogTables(review.Tables, false)
	if err != nil {
		return err
	}
	plans := make([]backupSQL, len(info.Manifest.Tables))
	imported := t.archive.Action == "import"
	mysqlUTC := false
	for i, table := range info.Manifest.Tables {
		if !compatibleBackup(&table, targets[table.Name], info.Manifest.Scope, c.scope) {
			return fmt.Errorf("表 %.100q 的结构复核未通过", table.Name)
		}
		if imported {
			// The archive supplies data values only. Build all executable
			// statements from the locked target's own catalog.
			table = *targets[table.Name]
		}
		if plans[i], err = c.statements(table); err != nil {
			return err
		}
		mysqlUTC = mysqlUTC || len(plans[i].timestamps) > 0
	}
	if mysqlUTC {
		if err = mysqlPrivateWriterUTC(c.run); err != nil {
			return err
		}
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return backupIO
	}
	t.record.Rows, t.record.Tables = 0, 0
	t.phase("按外键顺序写入数据")
	verified, err := t.manager.studio.readBackup(t.ctx, file, t.archive.ID, func(frame backupFrame) error {
		if frame.Table >= len(plans) {
			return invalidBackup
		}
		t.record.Table = info.Manifest.Tables[frame.Table].Name
		if err := c.insert(plans[frame.Table].insert, frame.Rows); err != nil {
			return err
		}
		t.record.Rows += int64(len(frame.Rows))
		t.record.Tables = frame.Table + 1
		t.report(false)
		return nil
	})
	if err != nil {
		return err
	}
	if err = verified.matches(t.archive); err != nil {
		return err
	}
	t.record.Tables = 0
	t.phase("读回核对所有数据")
	for i, table := range info.Manifest.Tables {
		if imported {
			table = *targets[table.Name]
		}
		t.record.Table = table.Name
		var count backupCount
		if err = c.scan(table, func(rows [][]*string) error {
			for _, row := range rows {
				count.add(row)
			}
			return t.ctx.Err()
		}); err != nil {
			return err
		}
		if count != info.Counts[i] {
			return errors.New("读回数据与备份不一致，已停止提交")
		}
		if err = c.updateSequences(table, targets[table.Name]); err != nil {
			return err
		}
		if c.engine == "mysql" && table.AutoIncrement > 1 {
			ddl, err := c.run(p.DBRequest{Action: "ddl", Catalog: c.catalog, Table: table.Name, ObjectType: "TABLE"})
			if err != nil || backupMyNext(ddl.DDL) < table.AutoIncrement {
				return fmt.Errorf("表 %.100q 请先将目标空表的 AUTO_INCREMENT 调至至少 %d", table.Name, table.AutoIncrement)
			}
		}
		t.record.Tables++
		t.report(false)
	}
	t.record.Table = ""
	t.phase("提交已验证的数据事务")
	if err = t.ctx.Err(); err != nil {
		return err
	}
	t.commitStarted = true
	if _, err = c.run(p.DBRequest{Action: "commit"}); err != nil {
		return err
	}
	t.committed = true
	t.record.Message = strings.TrimSpace(fmt.Sprintf("已恢复并核对 %d 张表、%d 行", len(info.Counts), info.Rows))
	return nil
}
