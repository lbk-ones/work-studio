package studio

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

// The same disposable server is observed through both paths. The Agent owns
// one row lock, the local session waits for it. Each diagnostic must bypass
// the transaction, preserve the wait, and report the actual two process IDs.
func TestDatabaseInstanceMonitorLocks(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if (cfg.Engine != "mysql" && cfg.Engine != "postgresql") || cfg.ReadOnly || cfg.Probe != "" {
		t.Skip("requires a disposable writable MySQL or PostgreSQL fixture")
	}
	agent, id, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, MaxSessions: 6})
	_, owner := connectTestDatabase(t, agent, id, cfg)
	root := t.TempDir()
	local, err := Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(local.Close)
	_, waiter := connectTestDatabase(t, local, agentruntime.LocalDatabaseID, cfg)
	if waiter.Metadata == nil || !waiter.Metadata.InstanceMonitor {
		t.Fatal("no local monitoring capability")
	}
	type side struct {
		studio *Studio
		sid    string
	}
	sides := []side{{agent, owner.SessionID}, {local, waiter.SessionID}}
	run := func(target side, action, sql, kind string) p.DBResponse {
		t.Helper()
		reply, err := target.studio.DatabaseRun(t.Context(), target.sid, p.DBRequest{
			Action: action, SQL: sql, ObjectType: kind, OperationID: p.ID(), Timeout: 12,
		})
		if err != nil {
			t.Fatalf("%s %s: %v", action, kind, err)
		}
		return reply
	}
	name := "ws_lock_" + p.ID()[:12]
	ddl := "CREATE TABLE " + name + " (id INTEGER PRIMARY KEY)"
	pidSQL := "SELECT pg_catalog.pg_backend_pid()"
	if cfg.Engine == "mysql" {
		ddl += " ENGINE=InnoDB"
		pidSQL = "SELECT CONNECTION_ID()"
	}
	run(sides[0], "query", ddl, "")
	var active [2]bool
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		for i, target := range sides {
			if !active[i] {
				continue
			}
			if _, err := target.studio.DatabaseRun(ctx, target.sid, p.DBRequest{Action: "rollback"}); err != nil {
				t.Errorf("rollback: %v", err)
			}
		}
		if _, err := agent.DatabaseRun(ctx, owner.SessionID, p.DBRequest{Action: "query", SQL: "DROP TABLE " + name}); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}()
	run(sides[0], "query", "INSERT INTO "+name+" VALUES (1)", "")
	var pid [2]string
	for i, target := range sides {
		run(target, "begin", "", "")
		active[i] = true
		pid[i] = *run(target, "query", pidSQL, "").Rows[0][0]
	}
	query := "SELECT id FROM " + name + " WHERE id=1 FOR UPDATE"
	run(sides[0], "query", query, "")
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		_, err := local.DatabaseRun(t.Context(), waiter.SessionID, p.DBRequest{Action: "query", SQL: query, OperationID: p.ID(), Timeout: 30})
		done <- err
	}()
	for _, target := range sides {
		for {
			sample := run(target, "instanceMonitor", "", "locks")
			// PostgreSQL also includes user, database and wait event before
			// its blocking PID array. Resolve the actual result columns.
			blocker := slices.IndexFunc(sample.Columns, func(c p.DBColumn) bool {
				return c.Name == "阻塞进程" || c.Name == "阻塞连接"
			})
			if blocker < 0 {
				t.Fatalf("missing blocker field: %s", sample.Message)
			}
			if slices.ContainsFunc(sample.Rows, func(row []*string) bool {
				return len(row) > blocker && row[0] != nil && *row[0] == pid[1] && row[blocker] != nil &&
					slices.Contains(strings.Split(strings.Trim(*row[blocker], "{}"), ","), pid[0])
			}) {
				break
			}
			select {
			case err := <-done:
				t.Fatalf("wait ended before both monitors observed it: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			if time.Since(started) > 12*time.Second {
				t.Fatalf("waiter/owner not found: %s", sample.Message)
			}
		}
		sample := run(target, "instanceMonitor", "", "sessions")
		if !slices.ContainsFunc(sample.Rows, func(row []*string) bool { return len(row) > 0 && row[0] != nil && *row[0] == pid[1] }) {
			t.Fatal("waiting process not listed in visible sessions")
		}
	}
	// Exercise PostgreSQL's live slow-query fallback without installing
	// extensions, and give MySQL a >1s observation for its digest summary.
	if remaining := 1200*time.Millisecond - time.Since(started); remaining > 0 {
		time.Sleep(remaining)
	}
	if cfg.Engine == "postgresql" {
		slow := run(sides[0], "instanceMonitor", "", "slow")
		if strings.Contains(slow.Message, "当前执行") && !slices.ContainsFunc(slow.Rows, func(row []*string) bool {
			return len(row) > 0 && row[0] != nil && *row[0] == pid[1]
		}) {
			t.Fatal("missing live slow query")
		}
	}
	select {
	case err := <-done:
		t.Fatalf("monitor disturbed the transaction: %v", err)
	default:
	}
	run(sides[0], "rollback", "", "")
	active[0] = false
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("lock not released")
	}
	if kept := run(sides[1], "query", pidSQL, ""); !kept.InTransaction || *kept.Rows[0][0] != pid[1] {
		t.Fatal("lost waiter transaction")
	}
	t.Log("both local and Agent diagnostics confirmed the same real blocker, waiter and live sessions")
}
