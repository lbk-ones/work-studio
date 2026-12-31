package studio

import (
	"context"
	"errors"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

func TestDatabaseEnvironmentInspectionUsage(t *testing.T) {
	ctx := t.Context()
	profile := DatabaseProfile{ID: p.ID(), AgentID: agentruntime.LocalDatabaseID, Engine: "mysql", Database: "sales"}
	env := DatabaseEnvironment{ID: id(), ProjectID: id(), ProfileID: profile.ID, Revision: id(), Stage: "production", Production: true, Engine: profile.Engine, Scope: profile.Database}
	link := &agentSession{ctx: ctx, databases: make(map[string]*databaseHandle)}
	s := &Studio{agents: &agentConnections{localDB: link}}
	bind := func(opts databaseConnectOptions) DatabaseRowTable {
		h := &databaseHandle{profileID: profile.ID, engine: profile.Engine, active: make(map[string]*databasePending)}
		h.bindInspection(profile, profile.AgentID, opts)
		table := DatabaseRowTable{SessionID: p.ID(), Catalog: profile.Database, Table: "orders"}
		link.databases[table.SessionID] = h
		return table
	}
	regular := bind(databaseConnectOptions{inspection: true})
	protected := bind(databaseConnectOptions{inspection: true, environment: &env})
	h := link.databases[protected.SessionID]
	if h.inspected != nil || h.environment == nil || h.environment.DatabaseEnvironment != env {
		t.Fatal("environment inspection carried standalone migration authority")
	}
	env.Revision = id()
	if h.environment.Revision == env.Revision {
		t.Fatal("environment handle followed a later edit")
	}
	for _, table := range []DatabaseRowTable{regular, protected} {
		engine, err := s.databaseInspectionEngine(table.SessionID)
		if err != nil || engine != profile.Engine {
			t.Fatal("inspection unavailable for comparison", err)
		}
	}
	for _, req := range []DatabaseMigrationRequest{{Source: regular, Target: protected}, {Source: protected, Target: regular}} {
		req.SourceProfileID, req.TargetProfileID = profile.ID, profile.ID
		if _, err := s.DatabaseMigrationPreview(ctx, req); !errors.Is(err, errEnvironmentMigration) {
			t.Fatal("preview accepted an environment handle", err)
		}
		req.Confirmed, req.ConfirmTable, req.Token = true, req.Target.Table, p.ID()
		if result, err := s.DatabaseMigrate(ctx, req, nil); !errors.Is(err, errEnvironmentMigration) || result.Outcome != "none" {
			t.Fatal("migration accepted an environment handle", err)
		}
	}
	_, transfer, err := s.beginDatabaseTransfer(ctx, regular.SessionID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer transfer.finish()
	if got, err := s.migrationProfile(transfer, profile.ID, true); err != nil || got.ID != profile.ID {
		t.Fatal("ordinary inspection lost migration eligibility", err)
	}
	// All invalid requests must fail at the desktop boundary, even when
	// the underlying read-only driver would accept the supplied SELECT.
	for _, req := range []p.DBRequest{
		{Action: "query", SQL: "SELECT 1"},
		{Action: "tables", ObjectType: "TABLE", Catalog: "other"},
		{Action: "describe", ObjectType: "TABLE", Catalog: profile.Database, Schema: "other"},
		{Action: "export", SQL: "SELECT 1"},
		{Action: "beginSnapshot"},
	} {
		if _, err := s.DatabaseRun(ctx, protected.SessionID, req); !errors.Is(err, errEnvironmentScope) {
			t.Fatal("unexpected access", req.Action, err)
		}
	}
	if len(h.active) != 0 || len(link.dbPending) != 0 {
		t.Fatal("denied access left a reservation")
	}
}

func TestDatabaseEnvironmentInspectionRevoked(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	ctx := t.Context()
	project := environmentProject(t, s, "Inspection lease")
	profile, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: DatabaseProfile{
		Name: "Ordinary", Host: "offline.invalid", Port: 5432, Database: "sales",
		AgentID: agentruntime.LocalDatabaseID, Engine: "postgresql", DriverID: "postgresql@42.7.15"}})
	if err != nil {
		t.Fatal(err)
	}
	pipe, err := s.SavePipeline(Pipeline{Name: "Grant", Stages: []Stage{{Name: "Check", Steps: []Step{
		{Name: "Build", Component: processComponent, Command: "go", ToolVersion: "1.99.0"},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	env, err := s.DatabaseSaveEnvironment(ctx, DatabaseEnvironment{
		ProjectID: project.ID, Name: "Live", Stage: "production", ProfileID: profile.ID, Scope: "public",
		PipelineID: pipe.ID, PipelineVersion: pipe.Version, Approval: "Live"})
	if err != nil || !env.Production || profile.Production || profile.ReadOnly {
		t.Fatal("production binding", err)
	}
	lease := &databaseEnvironmentLease{DatabaseEnvironment: env, catalog: profile.Database}
	check := context.WithValue(ctx, environmentReadKey{}, environmentRead{check: &env})
	compare := context.WithValue(ctx, environmentReadKey{}, environmentRead{catalog: profile.Database, schema: env.Scope})
	query := p.DBRequest{Action: "query", SQL: "SELECT 1"}
	meta := p.DBRequest{Action: "tables", ObjectType: "TABLE", Catalog: profile.Database, Schema: env.Scope}
	access := func(want error) {
		t.Helper()
		for _, req := range []struct {
			ctx context.Context
			q   p.DBRequest
		}{{ctx, meta}, {ctx, p.DBRequest{Action: "fetch", Cursor: "c"}}, {check, query}, {compare, query}, {compare, p.DBRequest{Action: "export"}}} {
			if err := s.checkEnvironmentRequest(req.ctx, lease, &req.q); !errors.Is(err, want) {
				t.Fatalf("action %s: got %v, want %v", req.q.Action, err, want)
			}
		}
	}
	access(nil)
	for _, denied := range []environmentRead{
		{catalog: "other", schema: env.Scope}, {catalog: profile.Database, schema: "other"}, {check: &DatabaseEnvironment{}},
	} {
		if err := s.checkEnvironmentRequest(context.WithValue(ctx, environmentReadKey{}, denied), lease, &query); !errors.Is(err, errEnvironmentScope) {
			t.Fatal("cross-scope request", err)
		}
	}
	revoked := env
	revoked.PipelineID, revoked.PipelineVersion = "", 0
	revoked, err = s.DatabaseSaveEnvironment(ctx, revoked)
	if err != nil || revoked.Revision == env.Revision {
		t.Fatal("revoke", err)
	}
	access(errEnvironmentChanged)
	if err := s.checkEnvironmentRequest(check, lease, &p.DBRequest{Action: "rollback"}); err != nil {
		t.Fatal("snapshot cleanup blocked", err)
	}
	if err := s.DatabaseDeleteEnvironment(ctx, project.ID, env.ID, revoked.Revision); err != nil {
		t.Fatal(err)
	}
	access(errEnvironmentChanged)
	if err := s.checkEnvironmentRequest(ctx, lease, &p.DBRequest{Action: "release", Cursor: "c"}); err != nil {
		t.Fatal("cursor cleanup blocked", err)
	}
}

func TestDatabaseEnvironmentRequiresFreshReply(t *testing.T) {
	id := p.ID()
	valid := p.DBResponse{SessionID: id, ReadOnly: true}
	if !validEnvironmentSession(valid, id) {
		t.Fatal("fresh read-only reply rejected")
	}
	for _, mutate := range []func(*p.DBResponse){
		func(v *p.DBResponse) { v.SessionID = p.ID() },
		func(v *p.DBResponse) { v.ReadOnly = false },
		func(v *p.DBResponse) { v.InTransaction = true },
		func(v *p.DBResponse) { v.Error = "failed" },
		func(v *p.DBResponse) { v.Lost = true },
		func(v *p.DBResponse) { v.TransactionLost = true },
		func(v *p.DBResponse) { v.ResetRequired = true },
		func(v *p.DBResponse) { v.Truncated = true },
		func(v *p.DBResponse) { v.More = true },
		func(v *p.DBResponse) { v.Cursor = "open" },
	} {
		r := valid
		mutate(&r)
		if validEnvironmentSession(r, id) {
			t.Errorf("unexpected confirmation: %+v", r)
		}
	}
}
