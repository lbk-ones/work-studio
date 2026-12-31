package studio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	p "work-studio/pkg/agentprotocol"
)

type scriptWriter struct {
	scriptReporter
	plan   *LargeScriptPlan
	open   func(context.Context, *LargeScriptPlan) (context.Context, p.DBResponse, func(), error)
	run    func(context.Context, string, p.DBRequest) (p.DBResponse, error)
	conn   p.DBResponse
	worker string
	lost   bool
}

// Reserve an entire private session, including the interval between requests.
// The launch path compares the saved profile and Agent binding in the same
// transaction that loads the credentials. It disables physical reconnects.
func (s *Studio) openScriptWriter(ctx context.Context, plan *LargeScriptPlan) (context.Context, p.DBResponse, func(), error) {
	conn, err := s.openDatabaseProfile(ctx, plan.review.ProfileID, databaseConnectOptions{migrationTarget: &plan.target})
	if err != nil {
		return ctx, conn, nil, errors.New("无法打开独立写连接，请核对配置变更、Agent 状态和权限")
	}
	ctx, lock, err := s.beginDatabaseTransfer(ctx, conn.SessionID, nil)
	finish := func() {
		detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = s.DatabaseClose(detached, conn.SessionID)
		if lock != nil {
			lock.finish()
		}
	}
	if err != nil || lock.session.inspection || lock.session.engine != plan.review.Engine || lock.session.profileID != plan.review.ProfileID {
		finish()
		return ctx, conn, nil, errors.New("无法保留目标连接，请重新预检")
	}
	return ctx, conn, finish, nil
}

func (s *Studio) ExecuteLargeScript(ctx context.Context, plan *LargeScriptPlan, req LargeScriptApproval, notify func(LargeScriptProgress)) LargeScriptProgress {
	w := scriptWriter{open: s.openScriptWriter, run: s.DatabaseRun, plan: plan, scriptReporter: scriptReporter{notify: notify}}
	return w.execute(ctx, req)
}

func (w *scriptWriter) execute(ctx context.Context, req LargeScriptApproval) LargeScriptProgress {
	w.start = time.Now()
	if err := w.plan.consume(req); err != nil {
		return LargeScriptProgress{Status: "failed", Stage: "确认失败", Message: err.Error()}
	}
	file := w.plan.source.info
	w.state = LargeScriptProgress{Status: "running", Stage: "复核文件", Token: file.Token, Bytes: file.Bytes, Total: w.plan.review.Total}
	w.emit(true)
	err := w.stream(ctx)
	if err == nil {
		w.state.Status, w.state.Stage = "completed", "执行完成"
	} else {
		w.state.Status = "failed"
		w.state.Message = err.Error()
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			w.state.Status, w.state.Message = "cancelled", "执行已停止"
		} else if errors.Is(err, context.DeadlineExceeded) {
			w.state.Message = "批次超时，已停止后续执行"
		}
		w.state.Partial = w.state.Committed > 0 || w.state.Uncertain ||
			(w.plan.review.Engine == "mysql" && w.state.Number > 0)
	}
	w.emit(true)
	return w.state
}

func (w *scriptWriter) stream(ctx context.Context) error {
	src := w.plan.source
	f, err := src.open()
	if err != nil {
		return err
	}
	defer f.Close()
	reader := verifiedScriptReader{ctx: ctx, file: f, size: src.info.Bytes, verify: true, hashes: w.plan.hashes, tick: w.tick}
	if _, err = io.Copy(io.Discard, &reader); err != nil {
		return err
	}
	if info, err := f.Stat(); err != nil || !src.same(info) {
		return errSQLFileChanged
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	w.state.Stage = "打开独立连接"
	w.emit(true)
	ctx, conn, finish, err := w.open(ctx, w.plan)
	if err != nil {
		return err
	}
	defer finish()
	review := w.plan.review
	if !conn.Pooled || conn.MaxConnections != 1 || conn.ReadOnly || conn.InTransaction ||
		conn.ResetRequired || conn.Lost || conn.SessionID == "" || conn.Catalog != review.Database {
		return errors.New("未能确认目标数据库或独立写连接，请核对连接和 Agent 版本")
	}
	if review.Counts["SELECT"] > 0 && (conn.Metadata == nil || !conn.Metadata.ScriptBatch) {
		return errors.New("此 Agent 不支持丢弃脚本查询结果，请先升级 Agent 或移除 SELECT")
	}
	w.conn = conn
	reader.ctx, reader.pos, reader.tick = ctx, 0, nil
	w.state.Stage, w.state.ReadBytes = "执行批次", 0
	w.emit(true)
	pending := make([]scriptStatement, 0, review.BatchSize)
	size := 0
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		err := w.batch(ctx, pending)
		clear(pending)
		pending, size = pending[:0], 0
		return err
	}
	err = scanLargeSQL(&reader, review.Engine, func(item scriptStatement) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		single := item.ddl || item.verb == "SELECT"
		if single || size+len(item.text) > largeScriptPacket {
			if err := flush(); err != nil {
				return err
			}
		}
		pending = append(pending, item)
		size += len(item.text)
		if single || len(pending) >= review.BatchSize {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	if w.state.Committed != review.Total {
		return errSQLFileChanged
	}
	w.state.ReadBytes = src.info.Bytes
	return nil
}

func (w *scriptWriter) mark(item scriptStatement) {
	w.state.Number, w.state.Line = item.number, item.line
	w.state.Page, w.state.ReadBytes = int(item.offset/largeScriptPageSize)+1, item.offset
	w.emit(false)
}

// Never propagate raw driver error strings. They can include SQL, record
// values, credentials, paths or arbitrary server output.
func scriptDBError(r p.DBResponse) error {
	return databaseErrorSummary(r, "")
}

// detail is a controlled, operation-specific hint. Never forward a driver
// message, including a wrapped transport or parse error, as this text.
func databaseErrorSummary(r p.DBResponse, detail string) error {
	state := r.SQLState
	if len(state) != 5 || strings.IndexFunc(state, func(c rune) bool {
		return !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z')
	}) != -1 {
		state = ""
	}
	if detail == "" {
		detail = "数据库操作失败"
		switch state {
		case "23505", "23000":
			detail = "唯一键冲突或完整性约束失败"
		case "42P01", "42S02":
			detail = "找不到表"
		case "42501", "42000":
			detail = "权限不足或 SQL 语法错误"
		case "42601":
			detail = "SQL 语法错误"
		case "57014", "HYT00":
			detail = "语句已取消或超时"
		}
	}
	if state != "" {
		detail += " · SQLSTATE " + state
	}
	if r.ErrorCode != 0 {
		detail += fmt.Sprintf(" · 错误码 %d", r.ErrorCode)
	}
	return errors.New(detail)
}

func (w *scriptWriter) call(ctx context.Context, q p.DBRequest, transaction bool) (p.DBResponse, error) {
	if err := ctx.Err(); err != nil {
		return p.DBResponse{}, err
	}
	q.Timeout, q.Limit, q.Sticky, q.OperationID = w.plan.review.Timeout, 1, true, p.ID()
	r, err := w.run(ctx, w.conn.SessionID, q)
	if r.SessionID != w.conn.SessionID || r.WorkerID == "" || w.worker != "" && w.worker != r.WorkerID ||
		r.Lost || r.ResetRequired || r.TransactionLost || r.ReadOnly ||
		r.Catalog != "" && r.Catalog != w.plan.review.Database {
		w.lost = true
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		return r, errors.New("目标连接状态已变化或未收到可靠的响应")
	}
	w.worker = r.WorkerID
	if err != nil || r.Error != "" {
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		return r, scriptDBError(r)
	}
	if r.InTransaction != transaction {
		w.lost = true
		return r, errors.New("事务状态异常，请核对数据库")
	}
	return r, nil
}

func (w *scriptWriter) batch(parent context.Context, items []scriptStatement) error {
	review := w.plan.review
	ctx, cancel := context.WithTimeout(parent, time.Duration(review.Timeout)*time.Second)
	defer cancel()
	w.mark(items[0])
	if err := ctx.Err(); err != nil {
		return err
	}
	// MySQL DDL may implicitly commit. Never mix it with a DML transaction.
	standalone := items[0].ddl && review.Engine == "mysql"
	if !standalone {
		if _, err := w.call(ctx, p.DBRequest{Action: "begin"}, true); err != nil {
			return err
		}
	}
	err := w.statements(ctx, items, !standalone)
	if err == nil && !standalone {
		if ctx.Err() != nil {
			err = ctx.Err()
		} else {
			w.mark(items[len(items)-1])
			if _, err = w.call(ctx, p.DBRequest{Action: "commit"}, false); err != nil {
				// A missing commit acknowledgement is never evidence of a
				// rollback. Closing the private session is the only next step.
				w.state.Uncertain = true
				return err
			}
		}
	}
	if err != nil {
		if standalone || w.lost {
			w.state.Uncertain = true
		} else {
			detached, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer stop()
			_, rollback := w.call(detached, p.DBRequest{Action: "rollback"}, false)
			w.state.RolledBack = rollback == nil
			w.state.Uncertain = rollback != nil
		}
		return err
	}
	w.state.Committed += len(items)
	w.state.Batches++
	w.emit(w.state.Batches == 1)
	return nil
}

func (w *scriptWriter) statements(ctx context.Context, items []scriptStatement, transaction bool) error {
	// Capability choice is made before the first write. Never retry a
	// dispatched packet through the per-statement path.
	if transaction && !items[0].ddl &&
		w.conn.Metadata != nil && w.conn.Metadata.ScriptBatch {
		rows := make([][]*string, len(items))
		for i := range items {
			rows[i] = []*string{&items[i].text}
		}
		req := p.DBRequest{Action: "scriptBatch", Batch: rows, ExpectTransaction: true}
		if items[0].verb == "SELECT" {
			req.ObjectType = "SELECT"
		}
		r, err := w.call(ctx, req, true)
		count := int(r.Affected)
		if !w.lost && count >= 0 && count <= len(items) {
			w.state.Completed += count
			w.mark(items[min(count, len(items)-1)])
		}
		if err != nil {
			return err
		}
		if count != len(items) || r.More || r.Cursor != "" || r.Truncated || len(r.Rows) != 0 {
			return errors.New("批次确认数量异常，已停止执行")
		}
		return nil
	}
	for _, item := range items {
		w.mark(item)
		r, err := w.call(ctx, p.DBRequest{Action: "query", SQL: item.text, ExpectTransaction: transaction}, transaction)
		if err != nil {
			return err
		}
		w.state.Completed++
		if r.Cursor != "" {
			if _, err = w.call(ctx, p.DBRequest{Action: "release", Cursor: r.Cursor}, transaction); err != nil {
				return err
			}
		}
	}
	return nil
}
