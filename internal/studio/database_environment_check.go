package studio

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	p "work-studio/pkg/agentprotocol"
)

func (s *Studio) DatabaseInspectEnvironment(ctx context.Context, projectID, envID, revision string) (p.DBResponse, error) {
	e, err := s.environment(ctx, projectID, envID)
	if err != nil {
		return p.DBResponse{}, err
	}
	if e.Revision != revision {
		return p.DBResponse{}, errEnvironmentChanged
	}
	// An inspection cannot inherit the editor's transaction, cursors or
	// default schema. The caller names the exact scope on each request.
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	conn, err := s.openDatabaseProfile(ctx, e.ProfileID, databaseConnectOptions{inspection: true, environment: &e})
	if err != nil {
		return p.DBResponse{}, err
	}
	// Missing or hidden schema metadata must not be interpreted as an
	// empty destination when reviewing a set of CREATE statements.
	if err := s.readEnvironmentCheck(ctx, e, &DatabaseReleaseEvent{Kind: "check"}, conn); err != nil {
		s.closeEnvironmentSession(conn.SessionID)
		return p.DBResponse{}, err
	}
	return conn, nil
}

// DatabaseCheckEnvironment performs a bounded scope check or takes one live
// monitor snapshot. Persist only structured counters and a short outcome,
// never server text, result rows, connection parameters or SQL.
func (s *Studio) DatabaseCheckEnvironment(ctx context.Context, projectID, envID, revision string, monitor bool) (DatabaseReleaseEvent, error) {
	start := time.Now()
	event := DatabaseReleaseEvent{ProjectID: projectID, EnvironmentID: envID, Revision: revision, Kind: "check", Status: Failed}
	if monitor {
		event.Kind = "monitor"
	}
	e, err := s.environment(ctx, projectID, envID)
	if err != nil {
		return event, err
	}
	if e.Revision != revision {
		return event, errEnvironmentChanged
	}
	ctx, stop := context.WithTimeout(ctx, 35*time.Second)
	defer stop()
	err = s.checkEnvironment(ctx, e, &event)
	switch {
	case err == nil:
		event.Status = Succeeded
	case errors.Is(err, context.Canceled):
		event.Status = Cancelled
		event.Summary = "检查已取消"
	case errors.Is(err, context.DeadlineExceeded):
		event.Status = TimedOut
		event.Summary = "检查超时"
	default:
		event.Summary = "检查失败，请核对目标、连接状态及只读权限"
	}
	event.ElapsedMS = time.Since(start).Milliseconds()
	event.At = time.Now().UnixMilli()
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if saveErr := s.recordDatabaseRelease(writeCtx, event); saveErr != nil && err == nil {
		return event, errors.New("检查成功，但未能保存时间线，请刷新项目")
	}
	return event, err
}

func (s *Studio) checkEnvironment(ctx context.Context, e DatabaseEnvironment, event *DatabaseReleaseEvent) error {
	conn, err := s.openDatabaseProfile(ctx, e.ProfileID, databaseConnectOptions{inspection: true, environment: &e})
	if err != nil {
		return err
	}
	defer s.closeEnvironmentSession(conn.SessionID)
	return s.readEnvironmentCheck(ctx, e, event, conn)
}

func (s *Studio) closeEnvironmentSession(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	_ = s.DatabaseClose(ctx, id)
}

// Environment checks start and finish each standalone read outside a
// transaction. A stale, reset or partial reply cannot confirm the scope.
func validEnvironmentSession(reply p.DBResponse, sessionID string) bool {
	return sessionID != "" && reply.SessionID == sessionID && reply.ReadOnly && !reply.InTransaction &&
		reply.Error == "" && !reply.Lost && !reply.TransactionLost && !reply.ResetRequired &&
		!reply.Truncated && !reply.More && reply.Cursor == ""
}

func (s *Studio) readEnvironmentCheck(ctx context.Context, e DatabaseEnvironment, event *DatabaseReleaseEvent, conn p.DBResponse) error {
	if !validEnvironmentSession(conn, conn.SessionID) || e.Engine == "mysql" && conn.Catalog != e.Scope {
		return errors.New("无法确认只读会话")
	}
	req := p.DBRequest{Action: "query", Timeout: 12, Limit: 2, OperationID: p.ID()}
	if event.Kind == "monitor" {
		if conn.Metadata == nil || !conn.Metadata.InstanceMonitor {
			return errors.New("此连接不支持实例监控，请同步升级 Agent")
		}
		req.Action, req.ObjectType = "instanceMonitor", "summary"
	} else {
		req.SQL = "SELECT schema_name FROM information_schema.schemata WHERE schema_name = ?"
		req.Params = []*string{&e.Scope}
	}
	read := environmentRead{check: &e}.reader(s)
	res, err := read(ctx, conn.SessionID, req)
	if err != nil {
		return err
	}
	if !validEnvironmentSession(res, conn.SessionID) || len(res.Rows) != 1 {
		return errors.New("无法确认指定数据库或模式的可见性，请核对名称和账号权限")
	}
	// Do not expose counters or save them in a failure event after a
	// revocation during the request.
	current, err := s.environment(ctx, e.ProjectID, e.ID)
	if err != nil {
		return err
	}
	if current != e {
		return errEnvironmentChanged
	}
	if event.Kind == "monitor" {
		event.Metrics = map[string]int64{}
		for i, col := range res.Columns {
			switch col.Name {
			case "running", "waiting", "sessions", "transactions", "deadlocks", "slow", "queries":
				if i < len(res.Rows[0]) && res.Rows[0][i] != nil {
					n, err := strconv.ParseInt(*res.Rows[0][i], 10, 64)
					if err == nil && n >= 0 {
						event.Metrics[col.Name] = n
					}
				}
			}
		}
		if len(event.Metrics) == 0 {
			return errors.New("未读取到有效的监控指标")
		}
		event.Summary = "实例监控快照"
	} else {
		if len(res.Rows[0]) != 1 || res.Rows[0][0] == nil || *res.Rows[0][0] != e.Scope {
			return errors.New("账号不可见指定的数据库或模式")
		}
		event.Summary = fmt.Sprintf("已建立独立只读连接，%s 范围可见", e.Engine)
	}
	return nil
}
