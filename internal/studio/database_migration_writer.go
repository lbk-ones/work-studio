package studio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	p "work-studio/pkg/agentprotocol"
)

type migrationWriter struct {
	op                 *migrationOperation
	ctx                context.Context
	id, worker, engine string
	active, committing bool
	utc                bool
}

// FROM_UNIXTIME yields a DATETIME in the session's time zone. A local
// fall-back hour is ambiguous when inserted back into TIMESTAMP. Only
// change private writers, never an inspection or editor connection.
func mysqlPrivateWriterUTC(run migrationQuery) error {
	if _, err := run(p.DBRequest{Action: "query", SQL: "SET SESSION time_zone = '+00:00'", Timeout: 30}); err != nil {
		return fmt.Errorf("无法将 MySQL 专用写连接切换到 UTC：%w", err)
	}
	r, err := run(p.DBRequest{Action: "query", SQL: "SELECT @@SESSION.time_zone", Limit: 1, Timeout: 30})
	if err != nil {
		return err
	}
	if len(r.Rows) != 1 || len(r.Rows[0]) != 1 || r.Rows[0][0] == nil || *r.Rows[0][0] != "+00:00" ||
		r.More || r.Cursor != "" || r.Truncated {
		return errors.New("无法确认 MySQL 专用写连接的 UTC 时区，已停止写入")
	}
	return nil
}

func (m *migrationOperation) transfer() error {
	m.publish("打开独立目标写连接", true)
	inspected := m.target.session.inspected
	engine := m.target.session.engine
	// Keep edits and deletion excluded across the file database's handoff.
	// The saved profile and Agent binding are checked again in the same
	// transaction that loads the credentials for the private connection.
	release, err := m.studio.reserveDatabaseProfile(inspected.profile.ID, false)
	if err != nil {
		return err
	}
	defer release()
	if err = m.targetCursor.ctx.Err(); err != nil {
		return err
	}
	// The target context descends from the source. Check it directly before
	// writes and commit, even if the cancellation callback hasn't run yet.
	parent := m.targetCursor.ctx
	if engine == "h2" || engine == "sqlite" {
		m.result.TargetClosed = true
		if err = m.studio.DatabaseClose(context.WithoutCancel(m.targetCursor.ctx), m.request.Target.SessionID); err != nil {
			return fmt.Errorf("无法释放目标文件的检查连接：%w", err)
		}
		// Intentionally releasing an embedded file is not a user stop.
		// Detach only after the close and honor any concurrent cancellation.
		m.stopTarget()
		if err = parent.Err(); err != nil {
			return err
		}
		m.target.finish()
		m.target = nil
		parent = m.sourceCursor.ctx
	}
	if err = parent.Err(); err != nil {
		return err
	}
	conn, err := m.studio.databaseConnect(parent, DatabaseSettings{Profile: DatabaseProfile{ID: inspected.profile.ID}}, databaseConnectOptions{migrationTarget: inspected})
	if err != nil {
		return err
	}
	if conn.SessionID == "" {
		return errors.New("目标写连接失效")
	}
	ctx, transfer, err := m.studio.beginDatabaseTransfer(parent, conn.SessionID, nil)
	if err != nil {
		_ = m.studio.DatabaseClose(context.Background(), conn.SessionID)
		return err
	}
	defer transfer.finish()
	defer m.studio.DatabaseClose(context.WithoutCancel(ctx), conn.SessionID)
	if conn.ReadOnly || conn.InTransaction || conn.Lost || conn.ResetRequired || transfer.session.inspection ||
		transfer.session.engine != engine || transfer.session.profileID != inspected.profile.ID {
		return errors.New("目标写连接不匹配、只读或事务状态异常")
	}
	writer := &migrationWriter{op: m, ctx: ctx, id: conn.SessionID, engine: engine}
	return writer.write()
}

// Fail closed if an operation lost the transaction or changed physical
// connection. Only commit and rollback deliberately outlive a user's Stop.
func (w *migrationWriter) run(req p.DBRequest) (p.DBResponse, error) {
	ctx := w.ctx
	finishing := req.Action == "commit" || req.Action == "rollback"
	if finishing {
		ctx = context.WithoutCancel(ctx)
	}
	r, err := w.op.studio.DatabaseRun(ctx, w.id, req)
	if err != nil {
		return r, err
	}
	if r.Error != "" {
		return r, errors.New(r.Error)
	}
	if r.SessionID != w.id || r.ReadOnly || r.Lost || r.ResetRequired || r.TransactionLost || r.InTransaction == finishing ||
		w.worker != "" && w.worker != r.WorkerID || r.More || r.Cursor != "" || r.Truncated {
		return r, errors.New("独立写连接或事务状态发生变化，请核对实际写入情况")
	}
	w.worker = r.WorkerID
	return r, nil
}

func (w *migrationWriter) begin() error {
	if _, err := w.run(p.DBRequest{Action: "begin", Timeout: 30}); err != nil {
		return err
	}
	w.active = true
	// Hold the relation lock while checking the definition and writing.
	op := w.op
	if op.reader.plan.mysqlUTC && !w.utc {
		if err := mysqlPrivateWriterUTC(w.run); err != nil {
			return err
		}
		w.utc = true
	}
	if _, err := w.run(p.DBRequest{Action: "query", SQL: op.reader.plan.lockSQL, Limit: 1, Timeout: 30}); err != nil {
		return err
	}
	relation, err := migrationRelation(w.run, w.engine, op.request.Target, true, op.sourcePG)
	if err != nil {
		return err
	}
	table := op.request.Target
	desc, err := w.run(p.DBRequest{Action: "describe", Table: table.Table, Schema: table.Schema, Catalog: table.Catalog, ObjectType: "TABLE", Timeout: 30})
	if err != nil {
		return err
	}
	if err = migrationPrecision(w.run, w.engine, table, desc.Columns); err != nil {
		return err
	}
	if relation != op.targetIdentity || !sameMigrationMetadata(op.targetMeta, desc) {
		return errors.New("目标表或字段结构已变化，请重新预览")
	}
	return nil
}

func (w *migrationWriter) commit() error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	w.committing = true
	if _, err := w.run(p.DBRequest{Action: "commit", Timeout: 180}); err != nil {
		return err
	}
	w.committing, w.active = false, false
	w.op.result.Committed = w.op.result.Rows
	return nil
}

func (w *migrationWriter) flush(rows [][]*string) error {
	if len(rows) == 0 {
		return nil
	}
	if err := w.ctx.Err(); err != nil {
		return err
	}
	if !w.active {
		if err := w.begin(); err != nil {
			return err
		}
	}
	op := w.op
	request := op.reader.plan.insert
	request.Batch = rows
	r, err := w.run(request)
	if err != nil {
		return fmt.Errorf("目标第 %d 至 %d 行：%w", op.result.Rows+1, op.result.Rows+int64(len(rows)), err)
	}
	if r.Affected != int64(len(rows)) || r.Message != "" {
		return errors.New("驱动未确认每条记录恰好新增一行，请检查批处理改写等驱动设置")
	}
	op.result.Rows += int64(len(rows))
	if op.request.Mode == "batch" {
		if err = w.commit(); err != nil {
			return err
		}
	}
	op.publish("分批写入", op.result.Rows == int64(len(rows)))
	return nil
}

func (w *migrationWriter) write() (err error) {
	op := w.op
	defer func() {
		if err == nil {
			return
		}
		if op.result.Committed > 0 {
			op.result.Outcome = "partial"
		}
		if !w.active {
			return
		}
		_, rollback := w.run(p.DBRequest{Action: "rollback", Timeout: 60})
		if rollback != nil || w.committing {
			op.result.Outcome = "unknown"
			err = fmt.Errorf("%w。无法确认本次事务的提交或回滚结果，请核对目标表", err)
		} else if op.result.Committed == 0 {
			op.result.Outcome = "rolledBack"
		}
	}()
	op.publish("检查数据并分批写入", true)
	plan := op.reader.plan
	base, err := json.Marshal(plan.insert)
	if err != nil {
		return err
	}
	budget := min(2<<20, p.DatabasePayloadLimit-len(base)-(64<<10))
	batch := make([][]*string, 0, plan.batchSize)
	size := 0
	for {
		if err = w.ctx.Err(); err != nil {
			return err
		}
		row, readErr := op.reader.next()
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
		data, err := json.Marshal(row)
		if err != nil {
			return err
		}
		if len(data)+1 > budget {
			return fmt.Errorf("第 %d 行超过单行传输上限", op.reader.count)
		}
		if size+len(data)+1 > budget {
			if err = w.flush(batch); err != nil {
				return err
			}
			clear(batch)
			batch, size = batch[:0], 0
		}
		batch = append(batch, row)
		size += len(data) + 1
		if len(batch) == plan.batchSize {
			if err = w.flush(batch); err != nil {
				return err
			}
			clear(batch)
			batch, size = batch[:0], 0
		}
	}
	if err = w.flush(batch); err != nil {
		return err
	}
	if w.active {
		op.publish("提交目标事务", true)
		return w.commit()
	}
	return nil
}
