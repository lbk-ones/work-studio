package studio

import (
	"slices"
	"testing"

	"work-studio/internal/agentruntime"
	"work-studio/internal/dbdrivers"
	p "work-studio/pkg/agentprotocol"
)

// Run against the explicitly supplied disposable instance. Only system
// metadata is read; no test users, extensions, logs or tables are created.
func TestDatabaseInstanceMonitorServer(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if !dbdrivers.InstanceMonitorEngine(dbdrivers.ProfileEngine(cfg.Engine, cfg.DriverID)) {
		t.Skip("no monitor for this engine")
	}
	s, agentID, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, FileAccess: true})
	_, conn := connectTestDatabase(t, s, agentID, cfg)
	if conn.Metadata == nil || !conn.Metadata.InstanceMonitor {
		t.Fatal("missing monitor capability")
	}
	for _, kind := range []string{"summary", "sessions", "slow", "locks", "sample"} {
		t.Run(kind, func(t *testing.T) {
			q := p.DBRequest{Action: "instanceMonitor", ObjectType: kind, OperationID: p.ID()}
			if kind == "sample" {
				q.Lane, q.ObjectType = "read:sample", "summary"
			}
			res, err := s.DatabaseRun(t.Context(), conn.SessionID, q)
			if err != nil {
				t.Fatal(err)
			}
			if res.Error != "" || res.Cursor != "" || res.More || len(res.Rows) > 100 || len(res.Columns) < 2 || res.Message == "" {
				t.Fatalf("invalid monitor response: %d rows %d fields %q", len(res.Rows), len(res.Columns), res.Error)
			}
			if q.ObjectType == "summary" && (len(res.Rows) != 1 || len(res.Rows[0]) < 3 || res.Rows[0][0] == nil ||
				!slices.ContainsFunc(res.Columns, func(c p.DBColumn) bool { return c.Name == "running" })) {
				t.Fatalf("missing monitor counters: %+v", res.Columns)
			}
			for _, row := range res.Rows {
				if len(row) != len(res.Columns) {
					t.Fatal("unexpected sample width")
				}
				for _, val := range row {
					if val != nil && len([]rune(*val)) > 257 {
						t.Fatal("unbounded cell")
					}
				}
			}
			t.Logf("%s: %d rows, %d columns, elapsed %dms, %s", kind, len(res.Rows), len(res.Columns), res.ElapsedMS, res.Message)
		})
	}
	for _, bad := range []p.DBRequest{
		{Action: "instanceMonitor", ObjectType: "other"},
		{Action: "instanceMonitor", ObjectType: "summary", SQL: "SELECT 1"},
		{Action: "instanceMonitor", ObjectType: "sessions", Lane: "read:sample"},
	} {
		if _, err := s.DatabaseRun(t.Context(), conn.SessionID, bad); err == nil {
			t.Fatal("accepted an unsupported diagnostic request")
		}
	}
	if after, err := s.DatabaseRun(t.Context(), conn.SessionID, p.DBRequest{Action: "query", SQL: "SELECT 1"}); err != nil || len(after.Rows) != 1 {
		t.Fatal("normal query after monitoring", err)
	}
}
