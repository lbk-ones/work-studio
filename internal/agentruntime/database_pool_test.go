package agentruntime

import (
	"context"
	"errors"
	"testing"
	"time"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

type poolProbe struct{ closed bool }

func (w *poolProbe) Done() <-chan struct{} { return nil }
func (w *poolProbe) Abort()                {}
func (w *poolProbe) Close()                { w.closed = true }
func (w *poolProbe) Call(context.Context, p.DBRequest) (p.DBResponse, error) {
	return p.DBResponse{}, nil
}

type redisMonitorWorker struct {
	poolProbe
	started chan struct{}
}

func (w *redisMonitorWorker) Call(ctx context.Context, req p.DBRequest) (p.DBResponse, error) {
	if req.Action == "nativeRead" && req.SQL == "INFO" && req.ObjectType == "REDIS MONITOR" {
		close(w.started)
		<-ctx.Done()
		return p.DBResponse{}, ctx.Err()
	}
	return p.DBResponse{Message: req.SQL}, nil
}

func TestPoolRedisProbeYieldsToForeground(t *testing.T) {
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 1)}
	worker := &redisMonitorWorker{started: make(chan struct{})}
	main := newPhysical(worker, p.DBResponse{}, func() {})
	s := newDatabaseSession(h, agentwire.DatabaseEndpoint{Engine: "redis", Pool: p.DBPoolSettings{}.Effective()}, main, false)
	defer s.stop()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := s.run(ctx, p.DBRequest{Action: "redisMonitor", SQL: "ignored"})
		finished <- err
	}()
	select {
	case <-worker.started:
	case <-ctx.Done():
		t.Fatal("probe did not issue the fixed read-only INFO command")
	}
	result, err := s.run(ctx, p.DBRequest{Action: "query", SQL: "PING"})
	if err != nil || result.Message != "PING" || result.WorkerID != main.id || worker.closed {
		t.Fatal("probe interfered with foreground request", result, err)
	}
	if err := <-finished; !errors.Is(err, context.Canceled) {
		t.Fatal("probe was not preempted", err)
	}
}

func TestPoolSelectedScopeStaysOnMain(t *testing.T) {
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 3)}
	main := newPhysical(&poolProbe{}, p.DBResponse{}, func() {})
	s := newDatabaseSession(h, agentwire.DatabaseEndpoint{Engine: "postgresql", Pool: p.DBPoolSettings{}.Effective()}, main, false)
	defer s.stop()
	for _, lane := range []string{"meta", "read:tab"} {
		if _, err := s.run(t.Context(), p.DBRequest{Action: "setScope", Schema: "accounts", Lane: lane}); err == nil {
			t.Fatalf("allowed context switch on %s", lane)
		}
	}
	if _, err := s.run(t.Context(), p.DBRequest{Action: "setScope", Schema: "accounts"}); err != nil || !main.sticky || s.spare(main) {
		t.Fatalf("selected schema not pinned: %v", err)
	}
	if w, _, _, _ := s.pick(&p.DBRequest{Action: "query", Lane: "read:tab"}); w == main {
		t.Fatal("selected context leaked to a pooled reader")
	}
}

func TestPoolColdWorkspaceRouting(t *testing.T) {
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 3)}
	main := newPhysical(&poolProbe{}, p.DBResponse{}, func() {})
	s := newDatabaseSession(h, agentwire.DatabaseEndpoint{Engine: "postgresql", Pool: p.DBPoolSettings{}.Effective()}, main, false)
	defer s.stop()
	for _, req := range []p.DBRequest{{Action: "tables", Lane: "meta"}, {Action: "query", Lane: "read:first", SQL: "SELECT 1"}} {
		if res, err := s.run(t.Context(), req); err != nil || res.WorkerID != main.id || res.Lane != req.Lane || !s.spare(main) || main.lane != "" {
			t.Fatalf("idle primary not reused without changing session state: %s %v", res.WorkerID, err)
		}
	}
	main.op = &poolOperation{}
	if w, _, open, _ := s.pick(&p.DBRequest{Action: "tables", Lane: "meta"}); !open || w != nil {
		t.Fatal("busy primary should not prevent parallel metadata")
	}
	main.op = nil
	if _, err := s.run(t.Context(), p.DBRequest{Action: "query", SQL: "SELECT nextval('counter')"}); err != nil || s.spare(main) {
		t.Fatal("shared SQL state must not be silently discarded", err)
	}
}

func TestPoolKeepsSelectedJDKOnExpansionAndReconnect(t *testing.T) {
	const version = "corretto-21.0.7+6"
	// Intercept each physical dial before driver resolution or network I/O.
	intercepted := errors.New("dial intercepted")
	var selected string
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 2),
		target: func(e agentwire.DatabaseEndpoint) (string, error) {
			selected = e.JDKVersion
			return "", intercepted
		}}
	ep := agentwire.DatabaseEndpoint{Engine: "postgresql", JDKVersion: version, Pool: p.DBPoolSettings{MaxConnections: 2}.Effective()}
	main := newPhysical(&poolProbe{}, p.DBResponse{}, func() {})
	s := newDatabaseSession(h, ep, main, false)
	defer s.stop()
	check := func(lane string) {
		t.Helper()
		selected = ""
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, _, err := s.acquire(ctx, &p.DBRequest{Action: "query", Lane: lane}, nil); !errors.Is(err, intercepted) || selected != version {
			t.Fatalf("physical dial on lane %q used JDK %q, want %q: %v", lane, selected, version, err)
		}
	}
	main.op = &poolOperation{}
	check("pin:script")
	main.op = nil
	s.remove(main, true)
	main.close()
	check("")
}

func TestPoolPressureReclaimsOldestEligibleWorker(t *testing.T) {
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 3), sessions: map[string]*databaseSession{}}
	var workers []*physicalConnection
	for i, lane := range []string{"", "meta", "read:b"} {
		h.dbSlots <- struct{}{}
		w := newPhysical(&poolProbe{}, p.DBResponse{}, func() { <-h.dbSlots })
		w.lane, w.last = lane, time.Unix(int64(i), 0)
		s := newDatabaseSession(h, agentwire.DatabaseEndpoint{Engine: "postgresql"}, w, false)
		t.Cleanup(s.stop)
		h.sessions[w.id] = s
		workers = append(workers, w)
	}
	for _, i := range []int{1, 2, 0} {
		if err := h.reserveSlot(t.Context()); err != nil || len(h.dbSlots) != 3 {
			t.Fatal("slot budget changed", err)
		}
		if !workers[i].worker.(*poolProbe).closed || len(h.sessions[workers[i].id].workers) != 0 {
			t.Fatalf("did not reclaim expected worker %d", i)
		}
	}
	if err := h.reserveSlot(t.Context()); !errors.Is(err, errSlots) {
		t.Fatal("physical limit was not enforced", err)
	}
}

func TestPoolPressureProtectsState(t *testing.T) {
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 1)}
	h.dbSlots <- struct{}{}
	w := newPhysical(&poolProbe{}, p.DBResponse{}, func() { t.Fatal("protected worker released") })
	s := newDatabaseSession(h, agentwire.DatabaseEndpoint{Engine: "postgresql"}, w, false)
	defer s.stop()
	h.sessions = map[string]*databaseSession{"open": s}
	check := func() {
		t.Helper()
		if err := h.reserveSlot(t.Context()); !errors.Is(err, errSlots) || w.worker.(*poolProbe).closed {
			t.Fatal("protected connection was reclaimed", err)
		}
	}
	s.opening["read:active"] = true
	check()
	delete(s.opening, "read:active")
	w.sticky = true
	check()
	w.sticky = false
	s.endpoint.Pool.DisableReconnect = true
	check()
	s.endpoint.Pool.DisableReconnect = false
	for _, file := range []string{"h2", "sqlite", "duckdb"} {
		s.endpoint.Engine = file
		check()
	}
	s.endpoint.Engine = "postgresql"
	w.lane = "pin:script"
	check()
	for _, lane := range []string{"", "meta", "read:tab"} {
		w.lane = lane
		w.op = &poolOperation{}
		check()
		w.op = nil
		w.tx = true
		check()
		w.tx = false
		w.cursors["cursor"] = lane
		check()
		clear(w.cursors)
	}
}

func TestPoolRefusedOpenPreservesExistingConnection(t *testing.T) {
	denied := errors.New("target denied")
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 1),
		target:   func(agentwire.DatabaseEndpoint) (string, error) { return "", denied },
		sessions: make(map[string]*databaseSession)}
	h.dbSlots <- struct{}{}
	w := newPhysical(&poolProbe{}, p.DBResponse{}, func() { t.Fatal("existing workspace lost its slot") })
	ep := agentwire.DatabaseEndpoint{Engine: "postgresql"}
	s := newDatabaseSession(h, ep, w, false)
	defer s.stop()
	h.sessions[w.id] = s
	if _, err := h.open(t.Context(), p.ID(), ep, false); !errors.Is(err, denied) {
		t.Fatal("target policy not checked", err)
	}
	for len(h.sessions) < maxDatabaseWorkspaces {
		h.sessions[p.ID()] = &databaseSession{}
	}
	if _, err := h.open(t.Context(), p.ID(), ep, false); err == nil || errors.Is(err, denied) {
		t.Fatal("workspace limit not enforced before dialing", err)
	}
}

func TestPoolRoutingAndLimits(t *testing.T) {
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 3)}
	main := &physicalConnection{id: "main"}
	s := newDatabaseSession(h, agentwire.DatabaseEndpoint{Pool: p.DBPoolSettings{MaxConnections: 3}}, main, false)
	defer s.stop()
	read := &physicalConnection{id: "read", lane: "read:a", cursors: map[string]string{"page": "read:a"}}
	s.workers = append(s.workers, read)
	if w, _, open, err := s.pick(&p.DBRequest{Action: "query", Lane: "read:b"}); err != nil || !open || w != nil {
		t.Fatal("a new read should use a free slot before borrowing an active cursor's worker")
	}
	pin := &physicalConnection{id: "private", lane: "pin:c", tx: true}
	s.workers = append(s.workers, pin)
	if w, _, _, _ := s.pick(&p.DBRequest{Action: "query", Lane: "read:b"}); w != read {
		t.Fatal("read workers must stay reusable when the pool is full")
	}
	read.op = &poolOperation{}
	if w, _, _, _ := s.pick(&p.DBRequest{Action: "query", Lane: "read:b"}); w != main {
		t.Fatal("idle primary should be available at the node-wide limit")
	}
	main.tx = true
	if w, retire, open, _ := s.pick(&p.DBRequest{Action: "query", Lane: "read:b"}); w != nil || retire != nil || open {
		t.Fatal("busy, transactional and pinned connections cannot be borrowed or evicted")
	}
	if w, _, _, _ := s.pick(&p.DBRequest{Action: "fetch", Cursor: "page"}); w != nil {
		t.Fatal("fetch should wait on busy owner")
	}
	read.op = nil
	req := p.DBRequest{Action: "fetch", Lane: pin.lane, Cursor: "page"}
	if w, _, _, _ := s.pick(&req); w != read || req.Lane != "read:a" {
		t.Fatal("cursor routed to wrong connection")
	}
	s.remove(read, true)
	if _, _, open, err := s.pick(&req); open || !errors.Is(err, errCursor) {
		t.Fatal("dead cursor was recycled")
	}
	s.remove(pin, true)
	if _, _, open, err := s.pick(&p.DBRequest{Action: "commit", Lane: pin.lane}); open || err == nil {
		t.Fatal("lost transaction reconnected")
	}
	if _, err := s.manage(p.DBRequest{Action: "resetLane", Lane: pin.lane}); err != nil {
		t.Fatal(err)
	}
	if _, _, open, err := s.pick(&p.DBRequest{Action: "query", Lane: pin.lane}); err != nil || !open {
		t.Fatal("confirmed recovery blocked")
	}
}

func TestPoolReleaseAndRecoveryGuards(t *testing.T) {
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 2)}
	w := &physicalConnection{id: "worker", last: time.Now()}
	s := newDatabaseSession(h, agentwire.DatabaseEndpoint{Pool: p.DBPoolSettings{MaxConnections: 2, DisableReconnect: true}}, w, false)
	defer s.stop()
	q := p.DBRequest{Action: "closeWorker", WorkerID: w.id, LastActive: w.last.UnixMilli() - 1}
	blocked := func() {
		t.Helper()
		if _, err := s.manage(q); err == nil {
			t.Fatal("accepted stale or unsafe release")
		}
	}
	blocked()
	q.LastActive++
	w.tx = true
	blocked()
	w.tx = false
	w.cursors = map[string]string{"page": ""}
	blocked()
	clear(w.cursors)
	w.op = &poolOperation{id: "active"}
	blocked()
	if _, err := s.manage(p.DBRequest{Action: "forceOperation", OperationID: "old"}); err == nil || w.op.forced {
		t.Fatal("old stop targeted next query")
	}
	w.op = nil
	s.remove(w, true)
	for _, lane := range []string{"", "read:a", "meta"} {
		action := "query"
		if lane == "meta" {
			action = "describe"
		}
		res, err := s.run(t.Context(), p.DBRequest{Action: action, Lane: lane})
		if err == nil || !res.ResetRequired || res.TransactionLost {
			t.Fatalf("unexpected reconnect %s: %+v", lane, res)
		}
	}
}

// A lane can borrow the primary. Recovery must follow the physical worker
// that failed, not the request's label or the other workers in the pool.
func TestPoolManualReconnectSeparatesAuxiliaryLoss(t *testing.T) {
	for _, lane := range []string{"meta", "read:page"} {
		t.Run(lane, func(t *testing.T) {
			h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 2),
				target: func(agentwire.DatabaseEndpoint) (string, error) {
					t.Fatal("a dead auxiliary was automatically redialed")
					return "", errors.New("unexpected dial")
				}}
			main := newPhysical(&poolProbe{}, p.DBResponse{}, func() {})
			main.tx, main.sticky = true, true
			main.cursors["shared"] = ""
			aux := newPhysical(&poolProbe{}, p.DBResponse{}, func() {})
			aux.lane, aux.op = lane, &poolOperation{}
			aux.cursors["own"] = lane
			s := newDatabaseSession(h, agentwire.DatabaseEndpoint{Engine: "postgresql",
				Pool: p.DBPoolSettings{MaxConnections: 2, DisableReconnect: true}.Effective()}, main, false)
			defer s.stop()
			s.workers = append(s.workers, aux)
			failure := errors.New("connection lost")
			res, err := s.finish(aux, p.DBRequest{Action: "fetch", Lane: lane, Cursor: "own"}, p.DBResponse{Lost: true}, failure)
			if !errors.Is(err, failure) || !res.Lost || res.TransactionLost || len(res.InvalidCursors) != 1 || res.InvalidCursors[0] != "own" {
				t.Fatalf("incorrect loss response %+v %v", res, err)
			}
			if _, lost := s.lost[""]; lost {
				t.Fatal("a live shared transaction was reported as lost")
			}
			if res.ResetRequired || len(res.LostLanes) != 1 || res.LostLanes[0] != auxiliaryLane {
				t.Fatalf("incorrect auxiliary loss acknowledgement %+v", res)
			}
			meta := p.DBRequest{Action: "tables", Lane: "meta"}
			if refused, err := s.run(t.Context(), meta); !errors.Is(err, errAuxiliaryLost) || refused.ResetRequired {
				t.Fatalf("a live transaction must not be reset for an auxiliary request: %+v %v", refused, err)
			}
			if !main.tx || !main.sticky || len(main.cursors) != 1 {
				t.Fatal("primary state changed")
			}
			res, err = s.run(t.Context(), p.DBRequest{Action: "rollback"})
			if err != nil || res.WorkerID != main.id || res.Lost || main.tx {
				t.Fatalf("rollback did not reach the original primary: %+v %v", res, err)
			}
			if refused, err := s.run(t.Context(), meta); !errors.Is(err, errAuxiliaryLost) || !refused.ResetRequired {
				t.Fatalf("missing legacy recovery prompt after rollback: %+v %v", refused, err)
			}
			if _, err := s.manage(p.DBRequest{Action: "resetLane"}); err != nil {
				t.Fatal(err)
			}
			if _, _, open, err := s.pick(&p.DBRequest{Action: "tables", Lane: "meta"}); !open || err != nil {
				t.Fatalf("legacy recovery failed to re-enable auxiliary connections: %v", err)
			}
		})
	}
}

func TestPoolManualReconnectTracksBorrowedPrimary(t *testing.T) {
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 2)}
	main := newPhysical(&poolProbe{}, p.DBResponse{}, func() {})
	main.op = &poolOperation{}
	s := newDatabaseSession(h, agentwire.DatabaseEndpoint{
		Pool: p.DBPoolSettings{MaxConnections: 2, DisableReconnect: true}.Effective()}, main, false)
	defer s.stop()
	res, _ := s.finish(main, p.DBRequest{Action: "tables", Lane: "meta"}, p.DBResponse{Lost: true}, errors.New("lost"))
	if !res.ResetRequired || len(res.LostLanes) != 0 {
		t.Fatal("borrowed primary loss did not require a shared reset")
	}
	if _, err := s.manage(p.DBRequest{Action: "resetLane", Lane: auxiliaryLane}); err != nil {
		t.Fatal(err)
	}
	if _, _, open, err := s.pick(&p.DBRequest{Action: "query"}); open || err == nil {
		t.Fatal("auxiliary acknowledgement unblocked the lost shared connection")
	}
}

type poolValidationLoss struct{ poolProbe }

func (w *poolValidationLoss) Call(context.Context, p.DBRequest) (p.DBResponse, error) {
	return p.DBResponse{Lost: true}, errors.New("validation connection lost")
}

func TestPoolManualReconnectValidationFailure(t *testing.T) {
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 3)}
	main := newPhysical(&poolProbe{}, p.DBResponse{}, func() {})
	main.tx = true
	s := newDatabaseSession(h, agentwire.DatabaseEndpoint{Engine: "postgresql",
		Pool: p.DBPoolSettings{MaxConnections: 3, DisableReconnect: true}.Effective()}, main, false)
	defer s.stop()
	aux := newPhysical(&poolValidationLoss{}, p.DBResponse{}, func() {})
	aux.lane, aux.last = "meta", time.Now().Add(-time.Minute)
	other := newPhysical(&poolProbe{}, p.DBResponse{}, func() {})
	other.lane = "meta"
	s.workers = append(s.workers, aux, other)
	req := p.DBRequest{Action: "tables", Lane: "meta"}
	res, err := s.run(t.Context(), req)
	if err == nil || res.WorkerID != aux.id || res.ResetRequired || len(res.LostLanes) != 1 || res.LostLanes[0] != auxiliaryLane {
		t.Fatalf("failed preflight was retried or misreported: %+v %v", res, err)
	}
	// A fresh explicit request can use an existing healthy worker.
	if res, err = s.run(t.Context(), req); err != nil || res.WorkerID != other.id {
		t.Fatalf("healthy reader became unavailable: %+v %v", res, err)
	}
	s.remove(main, true)
	_, _ = s.manage(p.DBRequest{Action: "resetLane"})
	if _, pending := s.lost[auxiliaryLane]; !pending || len(s.lost) != 1 {
		t.Fatalf("recovery of a real primary loss acknowledged an unrelated failure: %v", s.lost)
	}
}

func TestPoolSettings(t *testing.T) {
	defaults := p.DBPoolSettings{}.Effective()
	if defaults.MaxConnections != 5 || defaults.IdleMinutes != 5 || defaults.ValidationSeconds != 3 || defaults.AcquireSeconds != 10 || defaults.CancelSeconds != 10 || defaults.DisableReconnect {
		t.Fatal(defaults)
	}
	for _, v := range []p.DBPoolSettings{{MaxConnections: 13}, {IdleMinutes: -1}, {AcquireSeconds: 61}, {CancelSeconds: 61}, {ValidationSeconds: 11}} {
		if v.Validate() == nil {
			t.Fatalf("accepted out-of-range settings %+v", v)
		}
	}
}

func TestDorisStreamingWorker(t *testing.T) {
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 3)}
	probe := &poolProbe{}
	main := newPhysical(probe, p.DBResponse{}, func() {})
	s := newDatabaseSession(h, agentwire.DatabaseEndpoint{Engine: "doris", Pool: p.DBPoolSettings{MaxConnections: 3}.Effective()}, main, false)
	defer s.stop()
	main.op = &poolOperation{}
	s.finish(main, p.DBRequest{Lane: "read:sql", Action: "pooledRead"}, p.DBResponse{Cursor: "a", More: true, Streaming: true}, nil)
	for _, lane := range []string{"read:sql", "read:other", "meta", ""} {
		if w, retire, open, err := s.pick(&p.DBRequest{Lane: lane, Action: "query"}); w != nil || retire != nil || !open || err != nil {
			t.Fatalf("lane %q reused or evicted an unread stream", lane)
		}
	}
	q := p.DBRequest{Action: "fetch", Cursor: "a"}
	if w, _, _, err := s.pick(&q); w != main || err != nil || q.Lane != "read:sql" {
		t.Fatal("fetch lost the original socket")
	}
	if _, err := s.run(t.Context(), p.DBRequest{Action: "release", Cursor: "a"}); err != nil || !probe.closed || len(s.workers) != 0 {
		t.Fatal("early release of a disposable stream should abort the worker", err)
	}

	// A pinned editor must keep its connection and must not accidentally
	// send another SQL statement while a streaming response is outstanding.
	pin := newPhysical(&poolProbe{}, p.DBResponse{}, func() {})
	pin.lane = "pin:tab"
	s.workers = append(s.workers, pin)
	pin.op = &poolOperation{}
	s.finish(pin, p.DBRequest{Lane: pin.lane, Action: "query"}, p.DBResponse{Cursor: "b", More: true, Streaming: true}, nil)
	if w, _, open, err := s.pick(&p.DBRequest{Action: "query", Lane: pin.lane}); err == nil || w != nil || open {
		t.Fatal("pinned query ran over a stream")
	}
	if _, err := s.run(t.Context(), p.DBRequest{Action: "fetch", Cursor: "b"}); err != nil {
		t.Fatal(err)
	}
	if w, _, _, err := s.pick(&p.DBRequest{Action: "query", Lane: pin.lane}); err != nil || w != pin || pin.stream != "" {
		t.Fatal("pin still blocked after EOF")
	}
}
