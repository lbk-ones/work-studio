package studio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

type checkFixture struct {
	s              *Studio
	project, other Project
	env            DatabaseEnvironment
	profile        DatabaseProfile
	pipe           Pipeline
}

func newCheckFixture(t *testing.T) *checkFixture {
	t.Helper()
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	project := func(name string) Project {
		entry, err := s.Import(t.Context(), ImportRequest{Source: "local", Value: t.TempDir(), Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	f := &checkFixture{s: s, project: project("One"), other: project("Two")}
	f.profile, err = s.DatabaseSave(t.Context(), DatabaseSettings{Profile: DatabaseProfile{Name: "secret-connection-label", AgentID: agentruntime.LocalDatabaseID, Engine: "mysql",
		DriverID: "mysql@9.7.0", Host: "127.0.0.1", Port: 1, Database: "sales", User: "privateuser", ReadOnly: true}, Password: "test-only-credential"})
	if err != nil {
		t.Fatal(err)
	}
	f.env, err = s.DatabaseSaveEnvironment(t.Context(), DatabaseEnvironment{ProjectID: f.project.ID, Name: "Live", Stage: "production", ProfileID: f.profile.ID, Scope: "sales"})
	if err != nil {
		t.Fatal(err)
	}
	step := databaseCheckStep(f.env, "Database", "goods", "id int\nlabel varchar(90)\namount numeric(10, 2)", "1", "200")
	f.pipe, err = s.CreateProjectPipeline(f.project.ID, Pipeline{Name: "Policy", Stages: []Stage{{Name: "Check", Steps: []Step{step}}}})
	if err != nil {
		t.Fatal(err)
	}
	return f
}
func (f *checkFixture) request() RunRequest {
	return RunRequest{ProjectID: f.project.ID, PipelineID: f.pipe.ID}
}
func (f *checkFixture) authorized(t *testing.T) Plan {
	t.Helper()
	f.env = grantDatabaseCheck(t, f.s, f.env, f.pipe)
	preview, err := f.s.Preview(t.Context(), f.request())
	if err != nil || len(preview.Problems) != 0 {
		t.Fatal("authorized preview", preview.Problems, err)
	}
	return preview
}
func (f *checkFixture) denied(t *testing.T, req RunRequest) {
	t.Helper()
	plan, err := f.s.Preview(t.Context(), req)
	if err == nil && len(plan.Problems) == 0 {
		t.Fatal("unexpected grant")
	}
	if err == nil {
		req.Approval = plan.Approval
		if _, err = f.s.Start(t.Context(), req); err == nil {
			t.Fatal("failed preview accepted")
		}
	}
}

func TestDatabasePipelineAuthorization(t *testing.T) {
	f := newCheckFixture(t)
	s, ctx := f.s, t.Context()
	f.denied(t, f.request())
	e := f.env
	e.PipelineID, e.PipelineVersion = f.pipe.ID, f.pipe.Version
	if _, err := s.DatabaseSaveEnvironment(ctx, e); err == nil {
		t.Fatal("production grant without name accepted")
	}
	plan := f.authorized(t)
	snapshot, _ := json.Marshal(plan)
	for _, v := range []string{"secret-connection-label", "privateuser", "test-only-credential", "127.0.0.1", f.profile.ID, "SELECT "} {
		if strings.Contains(string(snapshot), v) {
			t.Fatal("private connection detail in plan")
		}
	}
	step := plan.Steps[0]
	if step.Timeout != 30 || step.Version != databaseCheckVersion || step.Settings["revision"] != f.env.Revision ||
		step.Settings["production"] != "true" || step.Tool != "" || step.Path != "" || !strings.Contains(step.Detail, "amount decimal(10,2)") {
		t.Fatal("incomplete preview")
	}
	f.denied(t, RunRequest{PipelineID: f.pipe.ID})
	f.denied(t, RunRequest{ProjectID: f.other.ID, PipelineID: f.pipe.ID})
	other := DatabaseEnvironment{Name: "Other", ProjectID: f.other.ID, Stage: "test", ProfileID: f.profile.ID, Scope: "sales",
		PipelineID: f.pipe.ID, PipelineVersion: f.pipe.Version}
	if _, err := s.DatabaseSaveEnvironment(ctx, other); err == nil {
		t.Fatal("other project acquired owner-only pipeline")
	}
	clone := f.pipe
	clone.ID, clone.Version, clone.Name = "", 0, "Clone"
	clone, err := s.SavePipeline(clone)
	if err != nil {
		t.Fatal(err)
	}
	f.denied(t, RunRequest{ProjectID: f.project.ID, PipelineID: clone.ID})
	// Even assigning another project's own grant cannot give a step bound to
	// the original project access to that environment.
	other.PipelineID, other.PipelineVersion = clone.ID, clone.Version
	other, err = s.DatabaseSaveEnvironment(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	f.denied(t, RunRequest{ProjectID: f.other.ID, PipelineID: clone.ID})
	if _, err = s.databasePipelineEnvironment(ctx, f.project.ID, other.ID, clone.ID); err == nil {
		t.Fatal("cross-project lookup bypass")
	}
	req := f.request()
	req.Approval = plan.Approval
	next := grantDatabaseCheck(t, s, f.env, f.pipe)
	if next.Revision == f.env.Revision {
		t.Fatal("grant revision did not advance")
	}
	if _, err = s.Start(ctx, req); err == nil {
		t.Fatal("stale approval started a build")
	}
	if _, err = s.DatabaseSave(ctx, DatabaseSettings{Profile: f.profile, Password: "different-test-credential"}); err != nil {
		t.Fatal(err)
	}
	f.denied(t, f.request())
}

func TestDatabasePipelineNoRemote(t *testing.T) {
	f := newCheckFixture(t)
	preview := f.authorized(t)
	worker := WorkerSelection{Mode: "agent", AgentID: p.ID(), SourceMode: p.SourceBundle}
	req := f.request()
	req.Worker = &worker
	f.denied(t, req)
	req.Approval = preview.Approval
	if _, err := f.s.Start(t.Context(), req); err == nil {
		t.Fatal("worker override accepted")
	}
	pipe := f.pipe
	pipe.Worker = &worker
	if _, err := f.s.SavePipeline(pipe); !errors.Is(err, errCheckLocal) {
		t.Fatal("remote pipeline", err)
	}
	pipe.Worker = nil
	db := pipe.Stages[0].Steps[0]
	db.Local = true
	if err := f.s.normalizePipelineStep(&db); !errors.Is(err, errCheckLocal) {
		t.Fatal("local-prefix bypass", err)
	}
	db.Local = false
	pipe.Stages = []Stage{{Name: "Post", Steps: []Step{{Name: "Main", Component: "process", Command: "go", Local: true, Post: &db}}}}
	if _, err := f.s.SavePipeline(pipe); !errors.Is(err, errCheckLocal) {
		t.Fatal("local post bypass", err)
	}
	pipe.Stages[0].Steps[0].Local = false
	pipe.Worker = &worker
	if _, err := f.s.SavePipeline(pipe); !errors.Is(err, errCheckLocal) {
		t.Fatal("remote post bypass", err)
	}
	for _, local := range []bool{false, true} {
		// Last line of defence at dispatch, without a connected build Agent.
		preview.Steps[0].Local = local
		preview.Worker = worker
		if err := f.s.startRemote(t.Context(), &Execution{ID: id()}, preview, 10); !errors.Is(err, errCheckLocal) {
			t.Fatal("remote dispatch", err)
		}
	}
}

func TestDatabasePipelineQueuedRevision(t *testing.T) {
	for _, mutation := range []string{"version", "regrant", "revoke", "credentials", "reverted", "delete", "cancel"} {
		t.Run(mutation, func(t *testing.T) {
			f := newCheckFixture(t)
			preview := f.authorized(t)
			s, ctx := f.s, t.Context()
			// Hold exactly this workspace in the real scheduler, preventing any
			// connection attempt until the previewed grant is invalidated.
			key := pathKey(preview.Dir)
			s.mu.Lock()
			s.active[key] = true
			s.mu.Unlock()
			req := f.request()
			req.Approval = preview.Approval
			run, err := s.Start(ctx, req)
			if err != nil || run.Status != Queued {
				t.Fatal("queue", err)
			}
			switch mutation {
			case "version":
				changed := f.pipe
				changed.Name = "New"
				changed, err = s.SavePipeline(changed)
				if err == nil {
					f.env = grantDatabaseCheck(t, s, f.env, changed)
				}
			case "regrant":
				f.env = grantDatabaseCheck(t, s, f.env, f.pipe)
			case "revoke":
				e := f.env
				e.PipelineID, e.PipelineVersion = "", 0
				_, err = s.DatabaseSaveEnvironment(ctx, e)
			case "credentials":
				_, err = s.DatabaseSave(ctx, DatabaseSettings{Profile: f.profile, Password: "changed-after-approval"})
			case "reverted":
				changed := f.profile
				changed.Production = !changed.Production
				if _, err = s.DatabaseSave(ctx, DatabaseSettings{Profile: changed}); err == nil {
					_, err = s.DatabaseSave(ctx, DatabaseSettings{Profile: f.profile})
				}
			case "delete":
				err = s.DatabaseDeleteEnvironment(ctx, f.project.ID, f.env.ID, f.env.Revision)
			case "cancel":
				err = s.Cancel(run.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			delete(s.active, key)
			s.pump()
			s.mu.Unlock()
			final := waitDatabaseCheckRun(t, s, run.ID)
			if mutation == "cancel" {
				if final.Status != Cancelled || final.Steps[0].Status != Skipped {
					t.Fatal("queued cancellation", final.Status)
				}
				return
			}
			result := final.Steps[0].DatabaseCheck
			if final.Status != Failed || result == nil || result.Review != "blocked" || !strings.HasPrefix(result.Summary, errCheckIdentity.Error()) || len(result.Suggestions) > 0 {
				t.Fatal("stale queued environment was not rejected before connection", final.Status, result)
			}
			if mutation == "version" {
				f.denied(t, RunRequest{RerunID: run.ID})
			}
		})
	}
}
func TestDatabasePipelineCancellation(t *testing.T) {
	f := newCheckFixture(t)
	plan := f.authorized(t)
	for _, status := range []string{Cancelled, TimedOut} {
		ctx, cancel := context.WithCancel(t.Context())
		if status == TimedOut {
			cancel()
			ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		}
		cancel()
		var record StepResult
		in := stepExecution{studio: f.s, plan: plan, run: Execution{ProjectID: f.project.ID, ID: id(), Version: f.pipe.Version}, step: plan.Steps[0], result: &record}
		if err := (componentDatabaseCheck{}).execute(ctx, in); !errors.Is(err, ctx.Err()) {
			t.Fatal("wrong cancellation", err)
		}
		if record.DatabaseCheck == nil || len(record.DatabaseCheck.Suggestions) > 0 {
			t.Fatal("no cancellation record")
		}
		events, err := f.s.DatabaseReleaseHistory(t.Context(), f.project.ID, f.env.ID)
		if err != nil || len(events) == 0 || events[0].Status != status || events[0].Revision != f.env.Revision {
			t.Fatal("missing interruption audit", events, err)
		}
	}
}

func TestDatabasePipelineSettings(t *testing.T) {
	e := DatabaseEnvironment{ID: id(), ProjectID: id()}
	model := componentDatabaseCheck{}
	bad := []func(*Step){
		func(s *Step) { s.Settings["sql"] = "SELECT 1" },
		func(s *Step) { s.Settings["password"] = "forbidden" },
		func(s *Step) { s.Settings["table"] = "users.id" },
		func(s *Step) { s.Settings["table"] = "users; DELETE" },
		func(s *Step) { s.Settings["columns"] = "id int DEFAULT 7" },
		func(s *Step) { s.Settings["columns"] = "id int\nid text" },
		func(s *Step) { s.Settings["columns"] = "a text); DROP TABLE t" },
		func(s *Step) { s.Settings["columns"] = "a varchar(0)" },
		func(s *Step) { s.Settings["columns"] = "a decimal(1,2)" },
		func(s *Step) { s.Settings["columns"] = "a " + "$" + "{params.secret}" },
		func(s *Step) { s.Settings["minRows"] = "2"; s.Settings["maxRows"] = "1" },
		func(s *Step) { s.Settings["maxRows"] = "10001" },
		func(s *Step) { s.Settings["minRows"] = "-1" },
		func(s *Step) { s.Settings["table"] = "" },
		func(s *Step) { s.Timeout = 121 }, func(s *Step) { s.Command = "go" }, func(s *Step) { s.CredentialID = id() },
		func(s *Step) {
			s.Settings["columns"] = ""
			for i := range 33 {
				s.Settings["columns"] += fmt.Sprintf("f%d\n", i)
			}
		},
	}
	for i, mutate := range bad {
		step := databaseCheckStep(e, "Check", "users", "id int", "", "")
		mutate(&step)
		if err := model.normalize(nil, &step); err == nil {
			t.Fatal("unsafe settings accepted", i)
		}
	}
	settings := databaseCheckStep(e, "Check", "用户", "id int\n标题 varchar(30)\nsince timestamp\namount numeric(16, 2)", "0", "10000").Settings
	spec, err := parseCheckSettings(settings, "postgresql")
	if err != nil || !spec.fields[1].matches("postgresql", "character varying(30)", "pg_catalog") ||
		!spec.fields[2].matches("postgresql", "timestamp(6) without time zone", "pg_catalog") || spec.fields[0].matches("postgresql", "integer", "custom") {
		t.Fatal("type matching", err)
	}
	if !strings.Contains(databaseCheckAggregate(spec, "t"), "LIMIT 10001") || spec.fields[3].suggestedType("mysql") != "DECIMAL(16,2)" {
		t.Fatal("invalid SQL allowance")
	}
	if _, err = parseCheckSettings(databaseCheckStep(e, "Check", "t", "id uuid", "", "").Settings, "mysql"); err == nil {
		t.Fatal("unsupported engine accepted")
	}
}

func TestDatabasePipelineScalarTypeFamilies(t *testing.T) {
	for _, tc := range []struct{ expected, actual string }{
		{"char", "character(8)"},
		{"varchar", "character varying(12)"},
		{"varchar", "character varying(250000)"},
		{"decimal", "numeric(10,2)"},
		{"decimal", "numeric(15,-2)"},
	} {
		f := databaseCheckField{name: "code", typ: tc.expected}
		if !f.matches("postgresql", tc.actual, "pg_catalog") {
			t.Errorf("rejected %s", tc.actual)
		}
		if f.matches("postgresql", tc.actual+"[]", "pg_catalog") {
			t.Errorf("accepted %s[] as a scalar", tc.actual)
		}
	}
}
