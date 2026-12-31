package agentruntime

import (
	"errors"
	"strings"

	"work-studio/internal/dbdrivers"
	p "work-studio/pkg/agentprotocol"
)

const monitorSampleLane = p.DatabaseSampleLane

func automaticMonitor(q *p.DBRequest) bool {
	return q.Action == "instanceMonitor" && q.Lane == monitorSampleLane
}

// Only user-initiated reads may grow a pool. Timer ticks are best effort:
// never evict, open or wait for a worker, and never keep a session alive.
func (s *databaseSession) monitorRequest(q *p.DBRequest) error {
	if !dbdrivers.InstanceMonitorEngine(s.endpoint.Engine) || q.SQL != "" || q.Cursor != "" ||
		len(q.Params)+len(q.ParamTypes)+len(q.Batch)+len(q.Edits) != 0 {
		return errors.New("此连接不支持指定的实例监控请求")
	}
	switch q.ObjectType {
	case "summary", "sessions", "locks", "slow":
	default:
		return errors.New("不支持的诊断类型")
	}
	if q.Lane == monitorSampleLane && q.ObjectType != "summary" {
		return errors.New("自动采样仅支持实例概览")
	}
	if q.Lane != monitorSampleLane {
		q.Lane = "read:monitor"
	}
	*q = p.DBRequest{Action: "instanceMonitor", ObjectType: q.ObjectType, Lane: q.Lane,
		Label: "实例监控", OperationID: q.OperationID, Limit: 100, Timeout: 5}
	return nil
}

func (s *databaseSession) pickMonitor(q *p.DBRequest) (selected, retire *physicalConnection, open bool, err error) {
	busy := errors.New("没有空闲的无状态连接，已跳过本次诊断。请稍后手动刷新或检查连接池上限")
	if _, lost := s.lost[auxiliaryLane]; lost && automaticMonitor(q) {
		return nil, nil, false, errAuxiliaryLost
	}
	if _, lost := s.lost[""]; lost || len(s.opening) > 0 {
		return nil, nil, false, busy
	}
	for _, w := range s.workers {
		if w.op != nil && w.op.cancelProbe != nil {
			return nil, nil, false, busy
		}
		if w.op != nil || w.tx || w.sticky || w.sharedSQL || len(w.cursors) > 0 || w.stream != "" || strings.HasPrefix(w.lane, "pin:") {
			continue
		}
		// Prefer an existing auxiliary. A shared worker may have a sticky
		// SET, a temp table or a transaction, even when it is currently idle.
		// An explicit snapshot may use the clean primary of a dedicated
		// read-only inspection. Its single connection cannot be replaced.
		// Never make this exception for timers, writes or a used SQL lane.
		inspect := s.endpoint.ReadOnly && q.Lane == "read:monitor"
		if w.lane != "" || selected == nil && (!s.endpoint.Pool.DisableReconnect || inspect) {
			selected = w
		}
	}
	if selected != nil {
		return selected, nil, false, nil
	}
	if q.Lane != monitorSampleLane && len(s.workers) < s.endpoint.Pool.MaxConnections && len(s.h.dbSlots) < cap(s.h.dbSlots) {
		return nil, nil, true, nil
	}
	return nil, nil, false, busy
}
