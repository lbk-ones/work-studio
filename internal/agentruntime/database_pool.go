package agentruntime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"work-studio/internal/agentwire"
	"work-studio/internal/dbdrivers"
	"work-studio/internal/queryclock"
	p "work-studio/pkg/agentprotocol"
)

// A logical workspace outlives its JDBC processes. One process owns one JDBC
// connection so even an uninterruptible driver can be killed in isolation.
// h.mu protects session registration and jobs.Add. s.mu protects all fields
// below that change after publication. Never hold either across JDBC calls.
type databaseSession struct {
	h        *DatabaseExecutor
	endpoint agentwire.DatabaseEndpoint
	readOnly bool
	ctx      context.Context
	stop     context.CancelFunc
	jobs     sync.WaitGroup
	released chan struct{}

	mu      sync.Mutex
	last    time.Time
	changed chan struct{}
	workers []*physicalConnection
	opening map[string]bool
	// A lost transaction or dedicated connection must be acknowledged before
	// the next operation, even if it was already queued at the time of loss.
	lost map[string]bool // lane -> was in transaction
}

// The pool serializes calls, timeouts and cancellation for both native
// protocol clients and isolated JDBC processes.
type databaseWorker interface {
	Call(context.Context, p.DBRequest) (p.DBResponse, error)
	Done() <-chan struct{}
	Abort()
	Close()
}

type physicalConnection struct {
	worker                    databaseWorker
	release                   func()
	id, serverID, lane, label string
	created, last             time.Time
	tx, sticky                bool
	sharedSQL                 bool              // arbitrary JDBC SQL can leave unobservable session state
	cursors                   map[string]string // JDBC cursor -> originating lane
	stream                    string            // unread JDBC packets reserve the socket
	op                        *poolOperation
}

type poolOperation struct {
	cancelProbe context.CancelFunc
	id, sql     string
	started     time.Time
	ctx         context.Context
	forced      bool
}

func newDatabaseSession(h *DatabaseExecutor, e agentwire.DatabaseEndpoint, w *physicalConnection, readOnly bool) *databaseSession {
	ctx, stop := context.WithCancel(h.ctx)
	return &databaseSession{h: h, endpoint: e, readOnly: readOnly, ctx: ctx, stop: stop,
		released: make(chan struct{}), last: time.Now(), changed: make(chan struct{}),
		opening: make(map[string]bool), workers: []*physicalConnection{w}, lost: make(map[string]bool)}
}

func (w *physicalConnection) close() {
	w.worker.Close()
	w.release()
}

func (w *physicalConnection) dead() bool {
	select {
	case <-w.worker.Done():
		return true
	default:
		return false
	}
}

// Only park a primary if reopening the endpoint can reproduce its state.
// Even a read-only JDBC statement on the shared lane may create session-local
// state. File connections may own locks, private in-memory data or attachments.
func (s *databaseSession) spare(w *physicalConnection) bool {
	if w.op != nil || w.tx || w.sticky || len(w.cursors) != 0 || len(s.opening) != 0 {
		return false
	}
	if w.lane != "" {
		return !fixed(w.lane)
	}
	return !w.sharedSQL && !s.endpoint.Pool.DisableReconnect && !dbdrivers.FileEngine(s.endpoint.Engine) && s.endpoint.Database != ":memory:"
}

// Reclaim from this controller only. Prefer an unused auxiliary over a
// primary, then pick the least recently used connection in that class.
func (h *DatabaseExecutor) reclaimSpare() bool {
	h.mu.Lock()
	var owner *databaseSession
	var oldest *physicalConnection
	var last time.Time
	var primary bool
	for _, s := range h.sessions {
		s.mu.Lock()
		for _, w := range s.workers {
			if !s.spare(w) {
				continue
			}
			main := w.lane == ""
			if oldest == nil || (primary && !main) || (primary == main && w.last.Before(last)) {
				oldest, owner, last, primary = w, s, w.last, main
			}
		}
		s.mu.Unlock()
	}
	if owner == nil {
		h.mu.Unlock()
		return false
	}
	// A concurrent query or sweep can reserve/remove the candidate while
	// inspecting the other workspaces. Recheck under its own lock.
	owner.mu.Lock()
	retire := len(h.dbSlots) == cap(h.dbSlots) && slices.Contains(owner.workers, oldest) && owner.spare(oldest) && oldest.last == last
	if retire {
		owner.jobs.Add(1)
		owner.remove(oldest, false)
	}
	owner.mu.Unlock()
	h.mu.Unlock()
	if retire {
		oldest.close()
		owner.jobs.Done()
	}
	return true // retry reservation even if someone else took the candidate
}

func (s *databaseSession) signal() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func fixed(lane string) bool    { return lane == "" || strings.HasPrefix(lane, "pin:") }
func paging(action string) bool { return action == "fetch" || action == "release" }

// Disposable read and metadata workers share a budget, never a transaction.
// With manual reconnect, losing one pauses expansion of that budget without
// pretending the primary (which might have an open transaction) was lost.
const auxiliaryLane = "auxiliary"

var errAuxiliaryLost = errors.New("辅助连接已断开，自动重连已关闭。请恢复辅助连接后重试")

func (s *databaseSession) remove(w *physicalConnection, lost bool) {
	s.workers = slices.DeleteFunc(s.workers, func(other *physicalConnection) bool { return other == w })
	if lost && (w.tx || w.sticky || strings.HasPrefix(w.lane, "pin:") || s.endpoint.Pool.DisableReconnect || s.endpoint.Database == ":memory:") {
		lane := w.lane
		if !fixed(lane) {
			lane = auxiliaryLane
		}
		s.lost[lane] = s.lost[lane] || w.tx
	}
	s.signal()
}

func (s *databaseSession) auxiliaryFailure(res *p.DBResponse) {
	res.Lost = true
	res.LostLanes = []string{auxiliaryLane}
	// Earlier controllers only offer a shared reset. Never prompt them
	// to forget a still-active shared transaction. Once it ends, a manual
	// reset on the legacy path also acknowledges the auxiliary loss.
	res.ResetRequired = !slices.ContainsFunc(s.workers, func(w *physicalConnection) bool {
		return w.lane == "" && (w.tx || w.op != nil)
	})
}

// Removing the workspace from the executor precedes shutdown. No new jobs
// can be admitted. Abort busy workers, allow idle transactions a graceful rollback.
func (s *databaseSession) shutdown() {
	s.mu.Lock()
	for _, w := range s.workers {
		if w.op != nil {
			w.worker.Abort()
		}
	}
	s.mu.Unlock()
	s.jobs.Wait()
	var closing sync.WaitGroup
	for _, w := range s.workers {
		closing.Go(w.close)
	}
	closing.Wait()
}

func (s *databaseSession) sweep(idle time.Duration) bool {
	s.mu.Lock()
	expire := len(s.opening) == 0 && time.Since(s.last) >= idle
	var retired []*physicalConnection
	for _, w := range slices.Clone(s.workers) {
		if w.op != nil {
			if w.op.cancelProbe == nil {
				expire = false
			}
			continue
		}
		dead := w.dead()
		if dead || (!fixed(w.lane) && !w.tx && len(w.cursors) == 0 && time.Since(w.last) >= time.Duration(s.endpoint.Pool.IdleMinutes)*time.Minute) {
			s.remove(w, dead)
			retired = append(retired, w)
		}
	}
	s.mu.Unlock()
	for _, w := range retired {
		w.close()
	}
	return expire
}

func (s *databaseSession) manage(q p.DBRequest) (p.DBResponse, error) {
	var res p.DBResponse
	s.mu.Lock()
	defer s.mu.Unlock()
	switch q.Action {
	case "connections":
		res.MaxConnections = s.endpoint.Pool.MaxConnections
		for lane := range s.lost {
			res.LostLanes = append(res.LostLanes, lane)
		}
		for _, w := range s.workers {
			info := p.DBConnectionInfo{WorkerID: w.id, ServerID: w.serverID, Lane: w.lane, Label: w.label,
				CreatedAt: w.created.UnixMilli(), LastActive: w.last.UnixMilli(), Cursors: len(w.cursors), InTransaction: w.tx}
			if op := w.op; op != nil {
				info.Busy = true
				info.OperationID = op.id
				info.SQL = op.sql
				info.ElapsedMS = time.Since(op.started).Milliseconds()
				info.Stopping = op.forced || op.ctx.Err() != nil
			}
			res.Connections = append(res.Connections, info)
		}
		return res, nil
	case "forceOperation":
		for _, w := range s.workers {
			if q.OperationID != "" && w.op != nil && w.op.id == q.OperationID {
				w.op.forced = true
				w.worker.Abort()
				return res, nil
			}
		}
		return res, errors.New("此操作已结束或尚未取得连接")
	case "resetLane":
		// A legacy controller can acknowledge an auxiliary via a shared
		// reset. If both failed, the real primary is acknowledged first.
		if _, primaryLost := s.lost[""]; q.Lane == "" && !primaryLost {
			delete(s.lost, auxiliaryLane)
		}
		delete(s.lost, q.Lane)
		s.signal()
		return res, nil
	case "releaseLane", "closeWorker":
		release := q.Action == "releaseLane"
		if release && !strings.HasPrefix(q.Lane, "pin:") {
			return res, errors.New("只能释放独立编辑器连接")
		}
		for _, w := range s.workers {
			if (release && w.lane != q.Lane) || (!release && w.id != q.WorkerID) {
				continue
			}
			if w.op != nil || w.tx || (!release && (len(w.cursors) > 0 || strings.HasPrefix(w.lane, "pin:") || q.LastActive != w.last.UnixMilli())) {
				return res, errors.New("连接正在使用或状态已改变，请刷新后重试")
			}
			if s.endpoint.Database == ":memory:" {
				return res, errors.New("内存数据库需保留原连接")
			}
			s.remove(w, w.sticky && !release)
			s.mu.Unlock()
			w.close()
			s.mu.Lock()
			return res, nil
		}
		if release {
			delete(s.lost, q.Lane)
			return res, nil
		}
		return res, errors.New("连接已释放")
	}
	return res, errors.New("未知的连接管理操作")
}

var errCursor = errors.New("原结果集已失效，已保留加载过的页面，请重新查询后继续翻页")

// Borrow only an idle, already connected Redis client. Never reconnect,
// change session state or extend an idle timeout on behalf of the monitor.
func (s *databaseSession) redisInfo(parent context.Context) (p.DBResponse, error) {
	s.mu.Lock()
	if dbdrivers.ClientEngine(s.endpoint.Engine) != "redis" || s.ctx.Err() != nil {
		s.mu.Unlock()
		return p.DBResponse{}, errors.New("Redis 连接已断开")
	}
	if len(s.workers) == 0 || s.workers[0].dead() {
		s.mu.Unlock()
		return p.DBResponse{Lost: true}, errors.New("Redis 物理连接已释放")
	}
	if s.workers[0].op != nil {
		s.mu.Unlock()
		return p.DBResponse{}, errors.New("Redis 连接忙")
	}
	w := s.workers[0]
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	w.op = &poolOperation{cancelProbe: cancel, started: time.Now(), ctx: ctx, sql: "INFO"}
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		w.op = nil
		s.signal()
		s.mu.Unlock()
	}()
	return w.worker.Call(ctx, p.DBRequest{Action: "nativeRead", SQL: "INFO", ObjectType: "REDIS MONITOR", Limit: p.DatabasePageLimit})
}

func (s *databaseSession) run(ctx context.Context, q p.DBRequest) (p.DBResponse, error) {
	var res p.DBResponse
	if len(q.Lane) > 80 || len(q.Label) > 512 || len(q.OperationID) > 128 || len(q.WorkerID) > 128 {
		return res, errors.New("数据库请求标识过长")
	}
	switch q.Action {
	case "redisMonitor":
		return s.redisInfo(ctx)
	case "viewSources":
		if !dbdrivers.ValidViewSources(s.endpoint.Engine, q) {
			return res, errors.New("视图依赖只支持固定的元数据读取")
		}
		q.Timeout = 5
	case "instanceMonitor":
		if err := s.monitorRequest(&q); err != nil {
			return res, err
		}
	case "connections", "forceOperation", "closeWorker", "releaseLane", "resetLane":
		return s.manage(q)
	case "validate", "pooledRead":
		return res, errors.New("不支持的操作")
	}
	if !paging(q.Action) {
		switch {
		case q.Lane == "meta":
			switch q.Action {
			case "catalogs", "schemas", "tables", "objects", "describe", "ddl", "importedKeys", "exportedKeys", "viewSources":
			default:
				return res, errors.New("元数据连接不能执行此操作")
			}
		case strings.HasPrefix(q.Lane, "read:"):
			switch q.Action {
			case "query":
				q.Action = "pooledRead"
			case "browse", "explain", "instanceMonitor":
			default:
				return res, errors.New("查询连接不能开启事务或执行写入")
			}
		case !fixed(q.Lane):
			return res, errors.New("无效的数据库连接模式")
		}
		if s.endpoint.Pool.MaxConnections == 1 && q.Action != "instanceMonitor" {
			if strings.HasPrefix(q.Lane, "pin:") {
				return res, errors.New("单连接模式不支持独立会话")
			}
			q.Lane = ""
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var cancelProbe context.CancelFunc
	if q.Action == "instanceMonitor" {
		cancelProbe = cancel
	}
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	wait, done := context.WithTimeout(ctx, time.Duration(s.endpoint.Pool.AcquireSeconds)*time.Second)
	defer done()
	var acquire, validate time.Duration
	for attempt := 0; ; attempt++ {
		start := queryclock.Now()
		w, created, err := s.acquire(wait, &q, cancelProbe)
		acquire += queryclock.Since(start)
		res.Lane = q.Lane
		if err != nil {
			res.Timing = &p.DBTiming{AcquireUS: acquire.Microseconds(), ValidateUS: validate.Microseconds()}
			if errors.Is(err, errCursor) && q.Action == "release" {
				return res, nil
			}
			s.mu.Lock()
			res.TransactionLost, res.Lost = s.lost[q.Lane]
			res.ResetRequired = res.Lost
			if _, blocked := s.lost[""]; blocked && s.endpoint.Pool.DisableReconnect && !fixed(q.Lane) {
				res.Lost, res.ResetRequired = true, true
			} else if _, pending := s.lost[auxiliaryLane]; pending && errors.Is(err, errAuxiliaryLost) {
				s.auxiliaryFailure(&res)
			}
			for _, c := range s.workers {
				if c.lane == q.Lane {
					res.InTransaction = c.tx
				}
			}
			s.mu.Unlock()
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				err = errors.New("等待可用连接超时，请检查正在执行的查询、独立会话和连接数上限")
			}
			return res, err
		}
		// Connector/J drains all remaining rows on close. A disposable read
		// with no other cursors can instead drop the socket immediately.
		if q.Action == "release" && w.stream != "" && w.stream == q.Cursor && len(w.cursors) == 1 &&
			!w.tx && !w.sticky && !w.sharedSQL && !strings.HasPrefix(w.lane, "pin:") && !s.endpoint.Pool.DisableReconnect {
			s.mu.Lock()
			s.remove(w, false)
			s.mu.Unlock()
			w.worker.Abort()
			w.close()
			return p.DBResponse{Lane: q.Lane, WorkerID: w.id}, nil
		}
		// Only a failed preflight may be retried. After dispatch even a
		// SELECT can have side effects. Never replay SQL or move a cursor.
		// The periodic probe is itself a best-effort read. A preflight
		// would double its round trips on an otherwise idle connection.
		if !created && !w.tx && len(w.cursors) == 0 && !automaticMonitor(&q) && time.Since(w.last) > 5*time.Second {
			start = queryclock.Now()
			check, checkErr := w.worker.Call(wait, p.DBRequest{Action: "validate", Timeout: s.endpoint.Pool.ValidationSeconds})
			validate += queryclock.Since(start)
			if checkErr != nil {
				check.Timing = &p.DBTiming{AcquireUS: acquire.Microseconds(), ValidateUS: validate.Microseconds()}
				if wait.Err() != nil && !check.Lost {
					return s.finish(w, q, check, checkErr)
				}
				check.Lost = true
				res, err = s.finish(w, q, check, checkErr)
				if attempt == 0 && wait.Err() == nil && !res.ResetRequired && !s.endpoint.Pool.DisableReconnect && !w.op.forced && !paging(q.Action) {
					res = p.DBResponse{}
					continue
				}
				return res, err
			}
		}
		s.mu.Lock()
		w.op.ctx = ctx
		if w.lane == "" && q.Lane == "" {
			// The selected database belongs to this physical connection, even
			// when a caller omits the client-side session-state hint.
			w.sticky = w.sticky || q.Sticky || q.Action == "setScope"
			if !dbdrivers.NativeEngine(s.endpoint.Engine) {
				switch q.Action {
				case "query", "batch", "deleteRows", "editRows", "scriptBatch":
					w.sharedSQL = true
				}
			}
		}
		s.mu.Unlock()
		done()
		start = queryclock.Now()
		res, err = w.worker.Call(ctx, q)
		if res.Timing == nil {
			res.Timing = &p.DBTiming{}
		}
		res.Timing.WorkerUS = queryclock.Since(start).Microseconds()
		res.Timing.AcquireUS = acquire.Microseconds()
		res.Timing.ValidateUS = validate.Microseconds()
		return s.finish(w, q, res, err)
	}
}

func (s *databaseSession) finish(w *physicalConnection, q p.DBRequest, res p.DBResponse, err error) (p.DBResponse, error) {
	s.mu.Lock()
	res.Lane = q.Lane
	res.WorkerID = w.id
	lost := res.Lost || w.op.forced || strings.HasPrefix(res.SQLState, "08")
	if lost {
		s.remove(w, true)
		res.Lost = true
		res.TransactionLost = w.tx
		_, res.ResetRequired = s.lost[w.lane]
		if s.endpoint.Pool.DisableReconnect && !fixed(w.lane) {
			s.auxiliaryFailure(&res)
		}
		for cursor := range w.cursors {
			res.InvalidCursors = append(res.InvalidCursors, cursor)
		}
		res.InTransaction = false
		if err == nil {
			err = errors.New("物理连接已终止，请核对执行结果")
		}
		if w.tx {
			err = fmt.Errorf("原事务连接已中断，无法延续，请核对事务状态：%w", err)
		}
		s.mu.Unlock()
		w.close()
		return res, err
	}
	if err != nil && res.Error == "" {
		res.InTransaction = w.tx
	} else {
		if w.tx != res.InTransaction {
			for cursor := range w.cursors {
				res.InvalidCursors = append(res.InvalidCursors, cursor)
			}
			clear(w.cursors)
		}
		w.tx = res.InTransaction
		if paging(q.Action) {
			delete(w.cursors, q.Cursor)
			if w.stream == q.Cursor {
				w.stream = ""
			}
		}
		if res.Cursor != "" {
			w.cursors[res.Cursor] = q.Lane
			if res.Streaming {
				w.stream = res.Cursor
				// A borrowed, context-free primary now belongs to this
				// reader. Leave the shared lane available for other work.
				if w.lane == "" && !fixed(q.Lane) && !w.sharedSQL && !w.sticky && !w.tx && !s.endpoint.Pool.DisableReconnect {
					w.lane = q.Lane
				}
			}
		}
	}
	w.op = nil
	// Neither the workspace nor a borrowed JVM should be kept alive by
	// background monitoring after foreground work has stopped.
	if !automaticMonitor(&q) {
		w.last = time.Now()
		s.last = w.last
	}
	s.signal()
	s.mu.Unlock()
	return res, err
}

// A live cursor always wins over the caller's proposed lane. Idle read workers
// can serve other reads while retaining *their own* result sets. A worker with
// a cursor can never be retired, assigned to a transaction or used for export.
func (s *databaseSession) pick(q *p.DBRequest) (selected, retire *physicalConnection, canOpen bool, err error) {
	if q.Action == "instanceMonitor" {
		return s.pickMonitor(q)
	}
	// A confirmed export may rely on the pinned connection's temp tables,
	// variables and transaction. Never issue it on a new or recycled worker.
	if q.Action == "export" && q.Lane != "" && !slices.ContainsFunc(s.workers, func(w *physicalConnection) bool {
		return w.lane == q.Lane && w.id == q.WorkerID
	}) {
		return nil, nil, false, errors.New("原独立连接已释放，请重新查询后再导出")
	}
	if paging(q.Action) {
		for _, w := range s.workers {
			if lane, ok := w.cursors[q.Cursor]; ok {
				q.Lane = lane
				if w.op != nil {
					return nil, nil, false, nil
				}
				return w, nil, false, nil
			}
		}
		return nil, nil, false, errCursor
	}
	if tx, lost := s.lost[q.Lane]; lost {
		if tx {
			return nil, nil, false, errors.New("原事务连接已中断，请确认事务状态后重置连接")
		}
		return nil, nil, false, errors.New("原连接已失效，请确认后重置连接")
	}
	if _, lost := s.lost[""]; lost && s.endpoint.Pool.DisableReconnect {
		return nil, nil, false, errors.New("自动重连已关闭，请重置主连接")
	}
	if s.opening[q.Lane] {
		return nil, nil, false, nil
	}
	var alt, main *physicalConnection
	poolFull := len(s.workers)+len(s.opening) >= s.endpoint.Pool.MaxConnections
	full := poolFull || len(s.h.dbSlots) >= cap(s.h.dbSlots)
	for _, w := range s.workers {
		if w.lane == q.Lane && (fixed(q.Lane) || w.op != nil) {
			if w.op != nil {
				return nil, nil, false, nil
			}
			if w.stream != "" {
				return nil, nil, false, errors.New("当前连接正在分批读取 Doris 大结果，请先读完或关闭该结果")
			}
			return w, nil, false, nil
		}
		if w.op != nil || w.tx || w.stream != "" {
			continue
		}
		if w.lane == "" && !w.sticky && len(w.cursors) < 8 {
			main = w
		}
		if fixed(w.lane) {
			continue
		}
		if len(w.cursors) == 0 {
			retire = w
		}
		if fixed(q.Lane) || len(w.cursors) >= 8 {
			continue
		}
		if (q.Lane == "meta") != (w.lane == "meta") {
			if full {
				alt = w
			}
			continue
		}
		if len(w.cursors) > 0 && !full && w.lane != q.Lane {
			continue
		}
		if selected == nil || len(w.cursors) < len(selected.cursors) {
			selected = w
		}
	}
	if selected != nil {
		return selected, nil, false, nil
	}
	// A fresh workspace shouldn't launch a second JVM merely to display
	// its object tree or run its first ordinary read. Keep busy work and
	// shared SQL isolated; parallel requests may still grow the pool.
	if !fixed(q.Lane) && main != nil && !main.sharedSQL && len(main.cursors) == 0 && len(s.workers) == 1 {
		return main, nil, false, nil
	}
	if !full {
		return nil, nil, true, nil
	}
	if !fixed(q.Lane) {
		if alt != nil {
			return alt, nil, false, nil
		}
		// Borrow an idle, context-free primary when the node has no spare slots.
		if main != nil {
			return main, nil, false, nil
		}
	}
	// A full node can still have reclaimable connections in another
	// workspace. reserveSlot checks the node budget again before dialing.
	return nil, retire, !poolFull && retire == nil, nil
}

func (s *databaseSession) acquire(ctx context.Context, q *p.DBRequest, cancelProbe context.CancelFunc) (*physicalConnection, bool, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		s.mu.Lock()
		if err := s.ctx.Err(); err != nil {
			s.mu.Unlock()
			return nil, false, err
		}
		if !automaticMonitor(q) {
			s.last = time.Now()
		}
		if q.Action != "instanceMonitor" {
			for _, worker := range s.workers {
				if op := worker.op; op != nil && op.cancelProbe != nil {
					op.cancelProbe()
				}
			}
		}
		w, retire, open, err := s.pick(q)
		if _, lost := s.lost[auxiliaryLane]; lost && open && !fixed(q.Lane) {
			err = errAuxiliaryLost
		}
		if err != nil {
			s.mu.Unlock()
			return nil, false, err
		}
		if retire != nil {
			s.remove(retire, false)
			s.mu.Unlock()
			retire.close()
			continue
		}
		if open {
			s.opening[q.Lane] = true
			s.mu.Unlock()
			w, _, err = s.h.dial(ctx, s.endpoint)
			s.mu.Lock()
			delete(s.opening, q.Lane)
			// A full node did not change local availability. Waking every
			// waiter here would make blocked lanes repeatedly wake each other.
			if !errors.Is(err, errSlots) {
				s.signal()
			}
			if err == nil {
				w.lane = q.Lane
				// A metadata or read request can be the first request after
				// parking. Restore the primary role without another login.
				if !fixed(q.Lane) && len(s.workers) == 0 && !s.opening[""] {
					if _, lost := s.lost[""]; !lost {
						w.lane = ""
					}
				}
				s.workers = append(s.workers, w)
			} else if !errors.Is(err, errSlots) {
				s.mu.Unlock()
				return nil, false, err
			}
		}
		if w != nil {
			if !open && w.dead() {
				s.remove(w, true)
				s.mu.Unlock()
				w.close()
				continue
			}
			// A sample must not turn an idle metadata worker into a query
			// worker, which would force the browser to open another JVM.
			if !fixed(w.lane) && cancelProbe == nil {
				w.lane = q.Lane
			}
			if !automaticMonitor(q) {
				w.label = q.Label
			}
			sql := q.SQL
			if len(sql) > 8192 {
				sql = strings.ToValidUTF8(sql[:8192], "") + "…"
			}
			w.op = &poolOperation{id: q.OperationID, sql: sql, started: time.Now(), ctx: ctx, cancelProbe: cancelProbe}
			s.mu.Unlock()
			return w, open, nil
		}
		changed := s.changed
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-changed:
		case <-time.After(150 * time.Millisecond): // another workspace released a global slot
		}
	}
}
