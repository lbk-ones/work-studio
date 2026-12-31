package studio

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
)

func environmentProject(t *testing.T, s *Studio, name string) Project {
	t.Helper()
	p, err := s.Import(t.Context(), ImportRequest{Source: "local", Name: name, Value: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDatabaseEnvironmentBinding(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	ctx := t.Context()
	a, b := environmentProject(t, s, "Alpha"), environmentProject(t, s, "Bravo")
	profile, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: DatabaseProfile{
		Name: "Live", AgentID: agentruntime.LocalDatabaseID, Engine: "mysql", DriverID: "mysql@9.7.0", Host: "internal.invalid", Port: 3306,
		User: "private-user", Database: "sales", Production: true}, Password: "unique-password"})
	if err != nil {
		t.Fatal(err)
	}
	base := DatabaseEnvironment{ProjectID: a.ID, Name: "  Stage A ", Stage: "staging", ProfileID: profile.ID, Scope: "sales"}
	reject := func(edit func(*DatabaseEnvironment)) {
		t.Helper()
		draft := base
		edit(&draft)
		if _, err := s.DatabaseSaveEnvironment(ctx, draft); err == nil {
			t.Fatal("accepted invalid binding")
		}
	}
	reject(func(d *DatabaseEnvironment) { d.ProjectID = id() })
	reject(func(d *DatabaseEnvironment) { d.Stage = "arbitrary" })
	reject(func(d *DatabaseEnvironment) { d.Scope = "secret" })
	reject(func(d *DatabaseEnvironment) { d.Name = "night\nshift" })
	reject(func(d *DatabaseEnvironment) { d.PipelineVersion = 1 })
	reject(func(d *DatabaseEnvironment) { d.ProfileID = strings.Repeat("f", 32) })
	env, err := s.DatabaseSaveEnvironment(ctx, base)
	if err != nil || !env.Production || env.Name != "Stage A" || env.Engine != "mysql" || env.Revision == "" {
		t.Fatal("create", env, err)
	}
	reject(func(d *DatabaseEnvironment) { d.Name = "stage A" })
	if _, err = s.databasePipelineEnvironment(ctx, a.ID, env.ID, id()); err == nil {
		t.Fatal("ungranted use")
	}
	if _, err = s.environment(ctx, b.ID, env.ID); err == nil {
		t.Fatal("cross project access")
	}
	definition := Pipeline{Name: "Validate scope", Stages: []Stage{{Name: "Check", Steps: []Step{{Name: "Build", Component: processComponent, Command: "go", ToolVersion: "1.99.0"}}}}}
	other, err := s.CreateProjectPipeline(b.ID, definition)
	if err != nil {
		t.Fatal(err)
	}
	definition.Name = "Generic pipeline"
	shared, err := s.SavePipeline(definition)
	if err != nil {
		t.Fatal(err)
	}
	base = env
	reject(func(d *DatabaseEnvironment) {
		d.Approval = d.Name
		d.PipelineID, d.PipelineVersion = other.ID, other.Version
	})
	base.PipelineID, base.PipelineVersion = shared.ID, shared.Version
	reject(func(d *DatabaseEnvironment) { d.Approval = "Stage B" })
	reject(func(d *DatabaseEnvironment) { d.Approval = d.Name; d.PipelineVersion++ })
	base.Approval = env.Name
	granted, err := s.DatabaseSaveEnvironment(ctx, base)
	if err != nil || granted.Approval != "" || granted.Revision == env.Revision {
		t.Fatal("grant", granted, err)
	}
	if _, err = s.DatabaseSaveEnvironment(ctx, base); !errors.Is(err, errEnvironmentChanged) {
		t.Fatal("stale edit", err)
	}
	if err = s.DatabaseDeleteEnvironment(ctx, a.ID, env.ID, env.Revision); !errors.Is(err, errEnvironmentChanged) {
		t.Fatal("stale delete", err)
	}
	if _, err = s.DatabaseInspectEnvironment(ctx, a.ID, env.ID, env.Revision); !errors.Is(err, errEnvironmentChanged) {
		t.Fatal("stale compare", err)
	}
	if _, err = s.DatabaseCheckEnvironment(ctx, a.ID, env.ID, env.Revision, false); !errors.Is(err, errEnvironmentChanged) {
		t.Fatal("stale preflight", err)
	}
	if _, err = s.databasePipelineEnvironment(ctx, a.ID, env.ID, other.ID); err == nil {
		t.Fatal("wrong pipeline")
	}
	if _, err = s.DatabaseRename(ctx, profile.ID, "Renamed", "Display only"); err != nil {
		t.Fatal(err)
	}
	actual, err := s.databasePipelineEnvironment(ctx, a.ID, env.ID, shared.ID)
	if err != nil || actual != granted {
		t.Fatal("labels changed authority", err)
	}
	// Full-form edits also leave the credential intact when the password
	// input is blank. A profile's display settings and pool are not grants.
	profile.Name, profile.Group, profile.Color = "Renamed again", "Group", "#123456"
	profile.Pool.IdleMinutes = 7
	before, err := s.db.GetValue(ctx, "SELECT secret FROM agent_database_profile WHERE id=?", profile.ID)
	if err != nil || before.String() == "" {
		t.Fatal("missing bound credential", err)
	}
	if profile, err = s.DatabaseSave(ctx, DatabaseSettings{Profile: profile}); err != nil || !profile.HasPassword {
		t.Fatal("metadata edit", err)
	}
	after, err := s.db.GetValue(ctx, "SELECT secret FROM agent_database_profile WHERE id=?", profile.ID)
	if err != nil || after.String() != before.String() {
		t.Fatal("credential replaced during metadata edit", err)
	}
	if actual, err = s.databasePipelineEnvironment(ctx, a.ID, env.ID, shared.ID); err != nil || actual != granted {
		t.Fatal("metadata edit revoked grant", err)
	}
	retarget := profile
	retarget.Host = "elsewhere.invalid"
	if _, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: retarget}); err == nil {
		t.Fatal("blank password followed a changed endpoint")
	}
	data, _ := json.Marshal(actual)
	for _, value := range []string{"private-user", "unique-password", "internal.invalid", "approval", "secret"} {
		if strings.Contains(string(data), value) {
			t.Fatal("sensitive field in response")
		}
	}
	if _, err = s.DatabaseSave(ctx, DatabaseSettings{Profile: profile, Password: "rotated-secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.databasePipelineEnvironment(ctx, a.ID, env.ID, shared.ID); err == nil {
		t.Fatal("credential rotation did not invalidate authorization")
	}
	envs, err := s.DatabaseEnvironments(ctx, a.ID)
	if err != nil || len(envs) != 1 || envs[0].Problem == "" {
		t.Fatal("missing problem", err)
	}
	if granted.Revision == envs[0].Revision {
		t.Fatal("credential rotation accepted stale approval")
	}
	envs[0].PipelineID, envs[0].PipelineVersion = "", 0
	newEnv, err := s.DatabaseSaveEnvironment(ctx, envs[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.databasePipelineEnvironment(ctx, a.ID, newEnv.ID, shared.ID); err == nil {
		t.Fatal("revocation ignored")
	}
	if err = s.DatabaseRemove(profile.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.environment(ctx, a.ID, newEnv.ID); err == nil {
		t.Fatal("deleted connection still authorized")
	}
	if err = s.DatabaseDeleteEnvironment(ctx, a.ID, newEnv.ID, newEnv.Revision); err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseEnvironmentRetargetDoesNotRevive(t *testing.T) {
	for _, field := range []string{"read-only", "production", "endpoint"} {
		t.Run(field, func(t *testing.T) {
			f := newCheckFixture(t)
			s, ctx := f.s, t.Context()
			if field == "endpoint" {
				// Create the grant on a connection without a saved password.
				var err error
				f.profile, err = s.DatabaseSave(ctx, DatabaseSettings{Profile: f.profile, ClearPassword: true})
				if err != nil {
					t.Fatal(err)
				}
				rows, e := s.DatabaseEnvironments(ctx, f.project.ID)
				if e != nil || len(rows) != 1 {
					t.Fatal(e)
				}
				f.env = rows[0]
			}
			f.authorized(t)
			changed := f.profile
			switch field {
			case "read-only":
				changed.ReadOnly = !changed.ReadOnly
			case "production":
				changed.Production = !changed.Production
			case "endpoint":
				changed.Host = "another.invalid"
			}
			for _, v := range []DatabaseProfile{changed, f.profile} {
				if _, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: v}); err != nil {
					t.Fatal(err)
				}
				if _, err := s.databasePipelineEnvironment(ctx, f.project.ID, f.env.ID, f.pipe.ID); err == nil {
					t.Error("a reverted profile revived a previous authorization")
				}
			}
			stale := f.env
			stale.Approval = stale.Name
			if _, err := s.DatabaseSaveEnvironment(ctx, stale); !errors.Is(err, errEnvironmentChanged) {
				t.Fatal("accepted stale grant after profile change", err)
			}
			rows, err := s.DatabaseEnvironments(ctx, f.project.ID)
			if err != nil || len(rows) != 1 || rows[0].Problem == "" || rows[0].Revision == f.env.Revision {
				t.Fatal("missing invalidation", err)
			}
			f.env = rows[0]
			f.authorized(t)
		})
	}
}

func TestDatabaseEnvironmentRetargetAtomic(t *testing.T) {
	f := newCheckFixture(t)
	s, ctx := f.s, t.Context()
	f.authorized(t)
	if _, err := s.db.Exec(ctx, `CREATE TRIGGER fail_grant BEFORE UPDATE ON database_environment
		BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	changed := f.profile
	changed.ReadOnly = !changed.ReadOnly
	if _, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: changed}); err == nil {
		t.Fatal("connection edit committed without grant invalidation")
	}
	if current, err := s.databasePipelineEnvironment(ctx, f.project.ID, f.env.ID, f.pipe.ID); err != nil || current != f.env {
		t.Fatal("failed profile edit changed existing grant", err)
	}
}

func TestDatabaseEnvironmentAgentIdentity(t *testing.T) {
	f := newCheckFixture(t)
	s, ctx := f.s, t.Context()
	req := AgentNodeRequest{ID: id(), Name: "Disabled", Address: "https://localhost:443", Password: "test-password-only", MaxConcurrency: 1}
	if _, err := s.AddAgent(req); err != nil {
		t.Fatal(err)
	}
	f.profile.AgentID = req.ID
	var err error
	f.profile, err = s.DatabaseSave(ctx, DatabaseSettings{Profile: f.profile, ClearPassword: true})
	if err != nil {
		t.Fatal(err)
	}
	review := func() {
		t.Helper()
		items, err := s.DatabaseEnvironments(ctx, f.project.ID)
		if err != nil || len(items) != 1 || items[0].Problem == "" || items[0].Revision == f.env.Revision {
			t.Fatal("missing Agent identity invalidation", err)
		}
		f.env = items[0]
		f.authorized(t)
	}
	review()
	req.Name = "Updated label"
	req.Password = ""
	if _, err = s.SaveAgent(req); err != nil {
		t.Fatal(err)
	}
	if got, err := s.databasePipelineEnvironment(ctx, f.project.ID, f.env.ID, f.pipe.ID); err != nil || got != f.env {
		t.Fatal("a label change revoked authorization", err)
	}
	changed := req
	changed.Address = "https://127.0.0.1:9443"
	for _, v := range []AgentNodeRequest{changed, req} {
		if _, err = s.SaveAgent(v); err != nil {
			t.Fatal(err)
		}
		if _, err = s.databasePipelineEnvironment(ctx, f.project.ID, f.env.ID, f.pipe.ID); err == nil {
			t.Error("restoring an Agent address revived authorization")
		}
	}
	review()
	if err = s.DeleteAgent(req.ID); err != nil {
		t.Fatal(err)
	}
	req.Password = "replacement-test-password"
	if _, err = s.AddAgent(req); err != nil {
		t.Fatal(err)
	}
	review()
}

func TestDatabaseEnvironmentTimeline(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	ctx := t.Context()
	project := environmentProject(t, s, "Release history")
	profile, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: DatabaseProfile{
		AgentID: agentruntime.LocalDatabaseID, Name: "PG", Engine: "postgresql", DriverID: "postgresql@42.7.15",
		Host: "offline.invalid", Port: 5432, Database: "data"}})
	if err != nil {
		t.Fatal(err)
	}
	env, err := s.DatabaseSaveEnvironment(ctx, DatabaseEnvironment{ProjectID: project.ID, Name: "Alpha", Stage: "production", ProfileID: profile.ID, Scope: "public"})
	if err != nil || !env.Production {
		t.Fatal("environment", err)
	}
	event := DatabaseReleaseEvent{ProjectID: id(), EnvironmentID: env.ID, Kind: "check", Status: Succeeded}
	if err = s.recordDatabaseRelease(ctx, event); err == nil {
		t.Fatal("foreign event")
	}
	event.ProjectID = project.ID
	for i := range 203 {
		event.Summary = fmt.Sprintf("Check %d", i)
		if err = s.recordDatabaseRelease(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	history, err := s.DatabaseReleaseHistory(ctx, project.ID, env.ID)
	if err != nil || len(history) != 200 || history[0].Summary != "Check 202" || history[199].Summary != "Check 3" || history[0].Revision != env.Revision {
		t.Fatal("bounded release history", len(history), err)
	}
	if others, err := s.DatabaseReleaseHistory(ctx, id(), env.ID); err != nil || len(others) != 0 {
		t.Fatal("foreign read", err)
	}
	if err = s.DeleteProject(project.ID); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"database_environment", "database_release"} {
		count, err := s.db.GetValue(ctx, "SELECT COUNT(*) FROM "+table)
		if err != nil || count.Int() != 0 {
			t.Fatal("orphaned", table, err)
		}
	}
}
