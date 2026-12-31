package studio

import (
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

func waitDatabaseCheckRun(t *testing.T, s *Studio, executionID string) Execution {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		record, err := s.Execution(executionID)
		if err != nil {
			t.Fatal(err)
		}
		if !Active(record.Status) {
			return record
		}
		time.Sleep(15 * time.Millisecond)
	}
	_ = s.Cancel(executionID)
	t.Fatal("pipeline execution timeout")
	return Execution{}
}
func startDatabaseCheckRun(t *testing.T, s *Studio, projectID, pipelineID string) Execution {
	t.Helper()
	req := RunRequest{ProjectID: projectID, PipelineID: pipelineID}
	plan, err := s.Preview(t.Context(), req)
	if err != nil || len(plan.Problems) != 0 {
		t.Fatal("preview", err, plan.Problems)
	}
	req.Approval = plan.Approval
	run, err := s.Start(t.Context(), req)
	if err != nil {
		t.Fatal("start", err)
	}
	return waitDatabaseCheckRun(t, s, run.ID)
}
func databaseCheckStep(e DatabaseEnvironment, name, table, columns, minRows, maxRows string) Step {
	return Step{Name: name, Component: databaseCheckComponent, Settings: map[string]string{
		"projectId": e.ProjectID, "environmentId": e.ID, "table": table, "columns": columns, "minRows": minRows, "maxRows": maxRows,
	}}
}
func grantDatabaseCheck(t *testing.T, s *Studio, e DatabaseEnvironment, pipe Pipeline) DatabaseEnvironment {
	t.Helper()
	e.PipelineID, e.PipelineVersion = pipe.ID, pipe.Version
	if e.Production {
		e.Approval = e.Name
	}
	granted, err := s.DatabaseSaveEnvironment(t.Context(), e)
	if err != nil {
		t.Fatal("grant", err)
	}
	return granted
}

// Requires explicit disposable credentials. There are no connection details
// in the pipeline definition, plan, execution record, timeline or build log.
func TestDatabasePipelineServer(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if cfg.Probe != "" || cfg.ReadOnly || cfg.Engine != "mysql" && cfg.Engine != "postgresql" {
		t.Skip("requires disposable MySQL or PostgreSQL")
	}
	host := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	s, node, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, MaxSessions: 4, AllowedHosts: []string{host}})
	for _, route := range []string{agentruntime.LocalDatabaseID, node} {
		t.Run(route, func(t *testing.T) {
			ctx := t.Context()
			profile, writer := connectTestDatabase(t, s, route, cfg)
			query := func(sql string) p.DBResponse {
				t.Helper()
				r, err := s.DatabaseRun(ctx, writer.SessionID, p.DBRequest{Action: "query", SQL: sql})
				if err != nil || r.Error != "" {
					t.Fatal("fixture SQL failed")
				}
				return r
			}
			scope := cfg.Database
			if cfg.Engine == "postgresql" {
				scope = writer.Schema
				if scope == "" {
					scope = "public"
				}
			}
			table := "ws_pipeline_" + strings.ToLower(p.ID()[:10])
			secret := "private-row-" + p.ID()
			query("CREATE TABLE " + table + " (id INTEGER PRIMARY KEY, note VARCHAR(64), price DECIMAL(14,2))")
			defer query("DROP TABLE IF EXISTS " + table)
			query("INSERT INTO " + table + " (id,note,price) VALUES (1,'" + secret + "',1.23),(2,NULL,2.34)")
			project, err := s.Import(ctx, ImportRequest{Source: "local", Value: t.TempDir(), Name: "Check fixture"})
			if err != nil {
				t.Fatal(err)
			}
			e, err := s.DatabaseSaveEnvironment(ctx, DatabaseEnvironment{ProjectID: project.ID, Name: "Test stage", Stage: "test", ProfileID: profile.ID, Scope: scope})
			if err != nil {
				t.Fatal(err)
			}
			pipe, err := s.CreateProjectPipeline(project.ID, Pipeline{Name: "Database integration", Stages: []Stage{{Name: "Checks", Steps: []Step{
				databaseCheckStep(e, "Ping", "", "", "", ""),
				databaseCheckStep(e, "Shape and range", table, "id int\nnote varchar(64)\nprice numeric(14, 2)", "2", "2"),
			}}}})
			if err != nil {
				t.Fatal(err)
			}
			e = grantDatabaseCheck(t, s, e, pipe)
			ok := startDatabaseCheckRun(t, s, project.ID, pipe.ID)
			if ok.Status != Succeeded || len(ok.Steps) != 2 {
				t.Fatal("valid pipeline", ok.Status, ok.Error)
			}
			for _, step := range ok.Steps {
				if step.DatabaseCheck == nil || step.DatabaseCheck.Review != "passed" || len(step.DatabaseCheck.Suggestions) != 0 {
					t.Fatal("missing check result")
				}
			}
			missing := databaseCheckStep(e, "Schema review", table, "id varchar(40)\nmissing_note text\nalso_missing", "", "")
			bounds := databaseCheckStep(e, "Row bound", table, "id", "0", "1")
			bounds.Always = true
			pipe.Stages[0].Steps = []Step{missing, bounds}
			pipe, err = s.SavePipeline(pipe)
			if err != nil {
				t.Fatal(err)
			}
			beforeGrant, err := s.Preview(ctx, RunRequest{ProjectID: project.ID, PipelineID: pipe.ID})
			if err != nil || len(beforeGrant.Problems) == 0 {
				t.Fatal("new version inherited stale grant", err)
			}
			e = grantDatabaseCheck(t, s, e, pipe)
			bad := startDatabaseCheckRun(t, s, project.ID, pipe.ID)
			if bad.Status != Failed || len(bad.Steps) != 2 {
				t.Fatal("unexpected bad pipeline result", bad.Error)
			}
			diff := bad.Steps[0].DatabaseCheck
			if diff == nil || diff.Review != "required" || len(diff.Missing) != 2 || len(diff.Mismatched) != 1 ||
				len(diff.Suggestions) != 1 || !strings.HasPrefix(diff.Suggestions[0], "-- ALTER TABLE ") || !strings.Contains(diff.Suggestions[0], "missing_note") {
				t.Fatal("schema review", diff)
			}
			if count := bad.Steps[1].DatabaseCheck; count == nil || count.Review != "required" || !strings.Contains(count.Summary, "行数") {
				t.Fatal("row bound", count)
			}
			rows := query("SELECT * FROM " + table + " ORDER BY id")
			if len(rows.Columns) != 3 || len(rows.Rows) != 2 || cellAt(rows, 0, 1) != secret {
				t.Fatal("read-only check changed data or schema")
			}
			events, err := s.DatabaseReleaseHistory(ctx, project.ID, e.ID)
			if err != nil || len(events) != 4 || events[0].Status != Failed || events[3].Status != Succeeded || events[0].Revision != e.Revision {
				t.Fatal("release history", err, len(events))
			}
			for _, execution := range []Execution{ok, bad} {
				log, err := s.ReadLog(execution.ID, 0)
				if err != nil {
					t.Fatal(err)
				}
				data, _ := json.Marshal([]any{execution, events, log.Text})
				if strings.Contains(string(data), secret) || strings.Contains(log.Text, "ALTER TABLE") || strings.Contains(log.Text, "COUNT(*)") {
					t.Fatal("sensitive data or SQL found in history")
				}
			}
			t.Logf("database-check passed stable version, blocked stale grant, reviewed missing columns and bounded rows, %d events", len(events))
		})
	}
}
