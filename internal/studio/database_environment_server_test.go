package studio

import (
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

// Requires a disposable MySQL or PostgreSQL instance via WORK_STUDIO_DATABASE_TEST.
func TestDatabaseEnvironmentServer(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if cfg.Probe != "" || cfg.Engine != "mysql" && cfg.Engine != "postgresql" {
		t.Skip("requires a disposable MySQL or PostgreSQL database")
	}
	endpoint := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	s, node, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, AllowedHosts: []string{endpoint}, MaxSessions: 4})
	ctx := t.Context()
	project := environmentProject(t, s, "Release check")
	for _, route := range []string{agentruntime.LocalDatabaseID, node} {
		t.Run(route, func(t *testing.T) {
			profile, writer := connectTestDatabase(t, s, route, cfg)
			scope := cfg.Database
			if cfg.Engine == "postgresql" {
				scope = "public"
			}
			env, err := s.DatabaseSaveEnvironment(ctx, DatabaseEnvironment{ProjectID: project.ID, Name: route, ProfileID: profile.ID, Stage: "production", Scope: scope})
			if err != nil {
				t.Fatal(err)
			}
			inspection, err := s.DatabaseInspectEnvironment(ctx, project.ID, env.ID, env.Revision)
			if err != nil || inspection.SessionID == "" || !inspection.ReadOnly || inspection.InTransaction || inspection.SessionID == writer.SessionID {
				t.Fatal("isolation", err)
			}
			_, err = s.DatabaseRun(ctx, inspection.SessionID, p.DBRequest{Action: "query", SQL: "CREATE TABLE ws_forbidden_" + p.ID()[:8] + " (id INTEGER)"})
			if !errors.Is(err, errEnvironmentScope) {
				t.Fatal("unexpected write result", err)
			}
			if !cfg.ReadOnly {
				env = testEnvironmentInspection(t, s, env, profile, writer, inspection)
			}
			if err = s.DatabaseClose(ctx, inspection.SessionID); err != nil {
				t.Fatal(err)
			}
			for _, monitor := range []bool{false, true} {
				event, err := s.DatabaseCheckEnvironment(ctx, project.ID, env.ID, env.Revision, monitor)
				if err != nil || event.Status != Succeeded || (len(event.Metrics) > 0) != monitor {
					t.Fatal("preflight", event, err)
				}
				t.Logf("%s completed in %d ms with %d counters", event.Kind, event.ElapsedMS, len(event.Metrics))
			}
			history, err := s.DatabaseReleaseHistory(ctx, project.ID, env.ID)
			if err != nil || len(history) != 2 || history[0].Kind != "monitor" || history[1].Kind != "check" {
				t.Fatal("history", err)
			}
			data, _ := json.Marshal(history)
			for _, sensitive := range []string{endpoint, cfg.Password, "information_schema", "SELECT ", "ws_forbidden_"} {
				if sensitive != "" && strings.Contains(string(data), sensitive) {
					t.Fatal("unexpected data in release history")
				}
			}
			if cfg.Engine == "postgresql" {
				env.Scope = "missing_" + p.ID()
				missing, err := s.DatabaseSaveEnvironment(ctx, env)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.DatabaseInspectEnvironment(ctx, project.ID, env.ID, missing.Revision); err == nil {
					t.Fatal("a missing schema could appear empty in a comparison")
				}
				event, err := s.DatabaseCheckEnvironment(ctx, project.ID, env.ID, missing.Revision, false)
				if err == nil || event.Status != Failed {
					t.Fatal("missing schema was accepted")
				}
				history, err = s.DatabaseReleaseHistory(ctx, project.ID, env.ID)
				if err != nil || len(history) != 3 || history[0].Status != Failed || history[0].Revision != missing.Revision || history[1].Revision != env.Revision {
					t.Fatal("revision history", err)
				}
			}
			if _, err = s.DatabaseRun(ctx, writer.SessionID, p.DBRequest{Action: "query", SQL: "SELECT 1"}); err != nil {
				t.Fatal("writer no longer usable")
			}
		})
	}
}

func testEnvironmentInspection(t *testing.T, s *Studio, env DatabaseEnvironment, profile DatabaseProfile, writer, inspection p.DBResponse) DatabaseEnvironment {
	t.Helper()
	ctx := t.Context()
	if profile.Production || profile.ReadOnly || !env.Production {
		t.Fatal("expected production environment on ordinary writable profile")
	}
	other, err := s.DatabaseInspect(ctx, profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer s.closeEnvironmentSession(other.SessionID)
	table := DatabaseRowTable{SessionID: inspection.SessionID, Catalog: profile.Database, Table: "ws_env_" + p.ID()[:12]}
	if env.Engine == "postgresql" {
		table.Schema = env.Scope
	}
	name, _ := databaseTargetName(env.Engine, "", table.object())
	run := func(sql string) {
		t.Helper()
		if _, err := s.DatabaseRun(ctx, writer.SessionID, p.DBRequest{Action: "query", SQL: sql}); err != nil {
			t.Fatal("test fixture", err)
		}
	}
	run("CREATE TABLE " + name + " (id INT PRIMARY KEY)")
	defer run("DROP TABLE " + name)
	run("INSERT INTO " + name + " VALUES (1)")
	meta := p.DBRequest{Action: "tables", Catalog: table.Catalog, Schema: table.Schema, Search: table.Table, ObjectType: "TABLE"}
	if result, err := s.DatabaseRun(ctx, inspection.SessionID, meta); err != nil || len(result.Objects) != 1 {
		t.Fatal("table picker", err)
	}
	if result, err := s.DatabaseSchemaPage(ctx, table.SessionID, table.Catalog, table.Schema, "tables", []string{table.Table}); err != nil || len(result.Rows) != 1 {
		t.Fatal("schema comparison", err)
	}
	if _, err := s.DatabaseSchemaPage(ctx, table.SessionID, "other", "other", "tables", nil); !errors.Is(err, errEnvironmentScope) {
		t.Fatal("outside environment", err)
	}
	regular := table
	regular.SessionID = other.SessionID
	rows := DatabaseRowComparison{Source: table, Target: regular}
	if result, err := s.DatabaseCompareRows(ctx, rows, nil); err != nil || result.Equal != 1 {
		t.Fatal("row comparison", err)
	}
	for _, m := range []DatabaseMigrationRequest{{Source: table, Target: regular}, {Source: regular, Target: table}} {
		m.SourceProfileID, m.TargetProfileID = profile.ID, profile.ID
		if _, err := s.DatabaseMigrationPreview(ctx, m); !errors.Is(err, errEnvironmentMigration) {
			t.Fatal("migration on environment connection", err)
		}
	}
	updated, err := s.DatabaseSaveEnvironment(ctx, env)
	if err != nil || updated.Revision == env.Revision {
		t.Fatal("revision update", err)
	}
	if _, err := s.DatabaseRun(ctx, inspection.SessionID, meta); !errors.Is(err, errEnvironmentChanged) {
		t.Fatal("stale table picker", err)
	}
	if _, err := s.DatabaseCompareRows(ctx, rows, nil); !errors.Is(err, errEnvironmentChanged) {
		t.Fatal("stale row comparison", err)
	}
	if result, err := s.DatabaseRun(ctx, other.SessionID, p.DBRequest{Action: "query", SQL: "SELECT 1"}); err != nil || len(result.Rows) != 1 {
		t.Fatal("ordinary inspection was affected", err)
	}
	return updated
}
