package agentruntime

import (
	"context"
	"errors"
	"testing"
	"time"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

type instanceMonitorWorker struct {
	poolProbe
	probe       chan p.DBRequest
	wait        bool
	validations int
}

func (w *instanceMonitorWorker) Call(ctx context.Context, q p.DBRequest) (p.DBResponse, error) {
	if q.Action == "validate" {
		w.validations++
	}
	if q.Action == "instanceMonitor" {
		w.probe <- q
		if w.wait {
			<-ctx.Done()
			return p.DBResponse{}, ctx.Err()
		}
	}
	return p.DBResponse{Message: q.SQL}, nil
}

func TestPoolInstanceMonitorPriority(t *testing.T) {
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 2)}
	worker := &instanceMonitorWorker{probe: make(chan p.DBRequest, 1), wait: true}
	main := newPhysical(worker, p.DBResponse{}, func() {})
	session := newDatabaseSession(h, agentwire.DatabaseEndpoint{Engine: "mysql", Pool: p.DBPoolSettings{MaxConnections: 1}.Effective()}, main, false)
	defer session.stop()
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	finished := make(chan error, 1)
	go func() {
		_, err := session.run(ctx, p.DBRequest{Action: "instanceMonitor", ObjectType: "summary", Lane: monitorSampleLane, OperationID: "sample", Limit: 3000, Timeout: 900, Sticky: true})
		finished <- err
	}()
	select {
	case q := <-worker.probe:
		if q.Limit != 100 || q.Timeout != 5 || q.Sticky || q.OperationID != "sample" || q.SQL != "" {
			t.Fatal("unbounded probe", q)
		}
	case <-ctx.Done():
		t.Fatal("sample did not start")
	}
	res, err := session.run(ctx, p.DBRequest{Action: "query", SQL: "SELECT 1"})
	if err != nil || res.Message != "SELECT 1" || worker.closed || res.WorkerID != main.id {
		t.Fatal("monitor blocked the foreground", err)
	}
	if err := <-finished; !errors.Is(err, context.Canceled) {
		t.Fatal("probe was not cancelled", err)
	}
}

func TestPoolInstanceMonitorLostAuxiliary(t *testing.T) {
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 2)}
	main := newPhysical(&poolProbe{}, p.DBResponse{}, func() {})
	main.tx = true
	s := newDatabaseSession(h, agentwire.DatabaseEndpoint{Engine: "mysql",
		Pool: p.DBPoolSettings{MaxConnections: 2, DisableReconnect: true}.Effective()}, main, false)
	defer s.stop()
	aux := newPhysical(&poolProbe{}, p.DBResponse{}, func() {})
	aux.lane = "meta"
	s.workers = append(s.workers, aux)
	req := p.DBRequest{Action: "instanceMonitor", ObjectType: "summary", Lane: monitorSampleLane}
	w, _, err := s.acquire(t.Context(), &req, func() {})
	if err != nil || w != aux || w.lane != "meta" {
		t.Fatalf("timer did not borrow the clean auxiliary: %v", err)
	}
	res, _ := s.finish(w, req, p.DBResponse{Lost: true}, errors.New("session lost"))
	if res.TransactionLost || res.ResetRequired || len(res.LostLanes) != 1 || res.LostLanes[0] != auxiliaryLane {
		t.Fatalf("timer reported an unrelated loss %+v", res)
	}
	if _, err := s.run(t.Context(), req); !errors.Is(err, errAuxiliaryLost) {
		t.Fatalf("timer tried to resume before acknowledgement: %v", err)
	}
	if _, err := s.manage(p.DBRequest{Action: "resetLane", Lane: auxiliaryLane}); err != nil {
		t.Fatal(err)
	}
	if !main.tx || len(s.lost) != 0 || len(s.workers) != 1 || s.workers[0] != main {
		t.Fatal("auxiliary recovery disturbed the active transaction")
	}
}

func TestPoolInstanceMonitorSampling(t *testing.T) {
	h := &DatabaseExecutor{ctx: t.Context(), dbSlots: make(chan struct{}, 4)}
	worker := &instanceMonitorWorker{probe: make(chan p.DBRequest, 2)}
	w := newPhysical(worker, p.DBResponse{}, func() {})
	session := newDatabaseSession(h, agentwire.DatabaseEndpoint{Engine: "postgresql", Pool: p.DBPoolSettings{}.Effective()}, w, true)
	defer session.stop()
	session.last = time.Now().Add(-30 * time.Minute)
	old := session.last
	q := p.DBRequest{Action: "instanceMonitor", ObjectType: "summary", Lane: monitorSampleLane}
	if _, err := session.run(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if !session.last.Equal(old) {
		t.Fatal("automatic sampling prolonged the session")
	}
	if w.op != nil || w.sharedSQL || w.sticky || w.tx || len(w.cursors) > 0 || w.lane != "" {
		t.Fatal("sample changed shared connection state")
	}
	for _, bad := range []p.DBRequest{
		{Action: "instanceMonitor", ObjectType: "summary", SQL: "SELECT 1"},
		{Action: "instanceMonitor", ObjectType: "sessions", Cursor: "other"},
		{Action: "instanceMonitor", ObjectType: "sessions", Lane: monitorSampleLane},
		{Action: "instanceMonitor", ObjectType: "missing"},
		{Action: "instanceMonitor", ObjectType: "locks", Edits: []p.DBGridEdit{{SQL: "SELECT 1"}}},
	} {
		if _, err := session.run(t.Context(), bad); err == nil {
			t.Fatal("accepted unsafe request", bad)
		}
	}
	for _, busy := range []*physicalConnection{
		{op: &poolOperation{}}, {tx: true}, {sharedSQL: true}, {sticky: true}, {stream: "s"},
		{lane: "pin:user"}, {cursors: map[string]string{"page": "read:user"}},
	} {
		session.workers = []*physicalConnection{busy}
		selected, retire, open, err := session.pick(&q)
		if selected != nil || retire != nil || open || err == nil {
			t.Fatal("automatic probe acquired, opened or evicted a worker")
		}
	}
	session.workers = []*physicalConnection{{tx: true}}
	manual := p.DBRequest{Action: "instanceMonitor", ObjectType: "locks", Lane: "pin:user"}
	if err := session.monitorRequest(&manual); err != nil || manual.Lane != "read:monitor" {
		t.Fatal("wrong manual lane", manual, err)
	}
	if selected, retire, open, err := session.pick(&manual); selected != nil || retire != nil || !open || err != nil {
		t.Fatal("manual monitoring should use a separate worker", err)
	}
	w.lane = "meta"
	session.workers = append(session.workers, w)
	if selected, _, _, err := session.pick(&q); selected != w || err != nil {
		t.Fatal("idle auxiliary was not reused", err)
	}
	if _, err := session.run(t.Context(), q); err != nil || w.lane != "meta" {
		t.Fatal("monitor reassigned the metadata worker", err)
	}
	t.Run("sampling does not retain idle auxiliaries", func(t *testing.T) {
		probe := &instanceMonitorWorker{probe: make(chan p.DBRequest, 1)}
		auxiliary := newPhysical(probe, p.DBResponse{}, func() {})
		idle := time.Now().Add(-2 * time.Minute)
		auxiliary.lane, auxiliary.label, auxiliary.last = "meta", "metadata", idle
		endpoint := session.endpoint
		endpoint.Pool.IdleMinutes = 1
		pool := newDatabaseSession(h, endpoint, auxiliary, true)
		defer pool.stop()
		if _, err := pool.run(t.Context(), q); err != nil {
			t.Fatal(err)
		}
		if probe.validations != 0 || len(probe.probe) != 1 {
			t.Error("sampling should issue just one monitor request")
		}
		if auxiliary.label != "metadata" || !auxiliary.last.Equal(idle) {
			t.Error("timer replaced last foreground activity on the worker")
		}
		if pool.sweep(time.Hour) || len(pool.workers) != 0 || !probe.closed {
			t.Error("automatic sampling kept an idle auxiliary alive")
		}
	})
	t.Run("isolated inspection", func(t *testing.T) {
		endpoint := session.endpoint
		workers := session.workers
		defer func() { session.endpoint = endpoint; session.workers = workers }()
		session.endpoint.Pool.MaxConnections = 1
		session.endpoint.Pool.DisableReconnect = true
		session.endpoint.ReadOnly = true
		primary := &physicalConnection{}
		session.workers = []*physicalConnection{primary}
		if selected, _, _, err := session.pick(&manual); selected != primary || err != nil {
			t.Fatal("manual inspection should reuse a clean read-only primary", err)
		}
		if selected, _, _, err := session.pick(&q); selected != nil || err == nil {
			t.Fatal("timer used a non-replaceable primary")
		}
		primary.sharedSQL = true
		if selected, _, _, err := session.pick(&manual); selected != nil || err == nil {
			t.Fatal("manual inspection used a stateful primary")
		}
	})
	session.endpoint.Engine = "sqlite"
	if _, err := session.run(t.Context(), q); err == nil {
		t.Fatal("unsupported product accepted")
	}
}
