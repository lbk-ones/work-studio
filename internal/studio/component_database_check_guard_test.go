package studio

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	p "work-studio/pkg/agentprotocol"
)

func TestDatabasePipelineProjectBoundary(t *testing.T) {
	f := newCheckFixture(t)
	s, ctx := f.s, t.Context()
	f.authorized(t)
	other, err := s.DatabaseSaveEnvironment(ctx, DatabaseEnvironment{ProjectID: f.other.ID, Name: "Other", Stage: "test", ProfileID: f.profile.ID, Scope: "sales"})
	if err != nil {
		t.Fatal(err)
	}
	foreign := databaseCheckStep(other, "Foreign", "goods", "id", "", "")
	attempt := f.pipe
	attempt.Stages = []Stage{{Name: "Foreign stage", Steps: []Step{foreign}}}
	attempt.ProjectID = f.other.ID
	if _, err = s.SavePipeline(attempt); err == nil {
		t.Fatal("forged owning project accepted")
	}
	attempt.ID, attempt.Version = "", 0
	if _, err = s.CreateProjectPipeline(f.project.ID, attempt); err == nil {
		t.Fatal("new pipeline bound another project")
	}
	if _, err = s.Import(ctx, ImportRequest{Source: "pipeline", Name: "Import", Pipeline: &attempt}); err == nil {
		t.Fatal("new project bound another project")
	}
	local := databaseCheckStep(f.env, "Primary", "goods", "id", "", "")
	local.Post = &foreign
	attempt.Stages[0].Steps = []Step{local}
	if _, err = s.SavePipeline(attempt); err == nil {
		t.Fatal("foreign project in Post accepted")
	}
	local.Post = nil
	local.Settings["environmentId"] = other.ID
	attempt.Stages[0].Steps = []Step{local}
	if _, err = s.SavePipeline(attempt); err == nil {
		t.Fatal("foreign environment accepted")
	}
	if preview, err := s.Preview(ctx, f.request()); err != nil || len(preview.Problems) > 0 {
		t.Fatal("invalid save affected valid grant", err, preview.Problems)
	}
}

func TestDatabasePipelineRestoreDoesNotRestoreGrant(t *testing.T) {
	f := newCheckFixture(t)
	s, ctx := f.s, t.Context()
	clone := f.pipe
	clone.Name, clone.ID, clone.Version = "Disposable", "", 0
	var err error
	f.pipe, err = s.SavePipeline(clone)
	if err != nil {
		t.Fatal(err)
	}
	plan := f.authorized(t)
	const password = "test-backup-password"
	archive := filepath.Join(t.TempDir(), "environment.zip")
	if err = s.ExportEnvironment(ctx, archive, password); err != nil {
		t.Fatal(err)
	}
	if err = s.DeletePipeline(f.pipe.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.ImportEnvironment(ctx, archive, password); err != nil {
		t.Fatal(err)
	}
	envs, err := s.DatabaseEnvironments(ctx, f.project.ID)
	if err != nil || len(envs) != 1 || envs[0].PipelineID != "" || envs[0].PipelineVersion != 0 || envs[0].Revision == f.env.Revision || envs[0].ProfileID != f.env.ProfileID {
		t.Fatal("deleted grant survived import", err)
	}
	f.denied(t, f.request())
	f.env = envs[0]
	f.authorized(t)
	stale := f.request()
	stale.Approval = plan.Approval
	if _, err = s.Start(ctx, stale); err == nil {
		t.Fatal("approval survived delete/import/re-grant")
	}
	// An unchanged historical definition is allowed after explicit re-grant.
	// Even with matching ID/version, an older different definition is not.
	for _, modified := range []bool{false, true} {
		previous := Execution{ID: id(), ProjectID: f.project.ID, Pipeline: f.pipe.Name, Version: f.pipe.Version, Status: Failed}
		if modified {
			plan.Pipeline.Stages[0].Steps[0].Settings["table"] = "other_table"
		}
		if err = s.insertExecution(&previous, plan); err != nil {
			t.Fatal(err)
		}
		preview, err := s.Preview(ctx, RunRequest{RerunID: previous.ID})
		if modified {
			if !errors.Is(err, errCheckIdentity) {
				t.Fatal("different historic definition could consume a new grant", err)
			}
		} else if err != nil || len(preview.Problems) != 0 || preview.Steps[0].Settings["revision"] != f.env.Revision {
			t.Fatal("valid re-grant", err, preview.Problems)
		}
	}
}

func TestDatabasePipelineBackupIdentity(t *testing.T) {
	ctx := t.Context()
	source, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	const password = "legacy-test-password"
	key := id()
	if _, err = source.db.Exec(ctx, "INSERT INTO pipeline (id,version) VALUES (?,1)", key); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		name, id string
		version  int
		ok       bool
	}{
		{"wrong-id", id(), 1, false},
		{"wrong-version", key, 2, false},
		{"legacy", key, 1, true},
	} {
		// Minimal pre-component definition, without any newer optional fields.
		record := fmt.Sprintf(`{"id":%q,"version":%d,"name":"Legacy","stages":[]}`, item.id, item.version)
		if _, err = source.db.Exec(ctx, "INSERT OR REPLACE INTO pipeline_version (id,version,definition) VALUES (?,1,?)", key, record); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), item.name+".zip")
		if err = source.ExportEnvironment(ctx, path, password); err != nil {
			t.Fatal(err)
		}
		err = target.ImportEnvironment(ctx, path, password)
		if (err == nil) != item.ok {
			t.Fatal(item.name, err)
		}
		rows, err := target.db.GetValue(ctx, "SELECT count(*) FROM pipeline WHERE id=?", key)
		if err != nil || (rows.Int() == 1) != item.ok {
			t.Fatal("unexpected partial import", item.name, err)
		}
	}
}

func TestDatabasePipelineReader(t *testing.T) {
	ctx := t.Context()
	auth := true
	var actions []string
	reader := databaseCheckReader{engine: "postgresql", scope: "public", session: "private", authorized: func(context.Context) bool { return auth },
		run: func(_ context.Context, session string, req p.DBRequest) (p.DBResponse, error) {
			if session != "private" || !req.Sticky || req.Timeout < 1 || req.Timeout > 30 {
				t.Fatal("unexpected query state")
			}
			actions = append(actions, req.Action)
			response := p.DBResponse{SessionID: session, WorkerID: "worker1", ReadOnly: true, InTransaction: req.Action != "rollback"}
			if req.Action == "query" {
				scope, name, kind, column, typ, namespace := "public", "items", "BASE TABLE", "id", "integer", "pg_catalog"
				switch {
				case strings.Contains(req.SQL, "information_schema.schemata"):
					response.Rows = [][]*string{{&scope}}
				case strings.Contains(req.SQL, "pg_catalog.pg_attribute"):
					response.Rows = [][]*string{{&column, &typ, &namespace}}
					auth = false
				case strings.Contains(req.SQL, "pg_catalog.pg_class"):
					response.Rows = [][]*string{{&name, &kind}}
				case strings.HasPrefix(req.SQL, "SELECT 1 FROM ONLY ") && strings.HasSuffix(req.SQL, " LIMIT 0"):
				default:
					t.Fatal("query ran after revocation")
				}
			}
			return response, nil
		}}
	if _, err := reader.call(ctx, "beginSnapshot", "", 0, 1); err != nil {
		t.Fatal(err)
	}
	spec := databaseRequirements{table: "items", fields: []databaseCheckField{{name: "id", typ: "integer"}}, minimum: 1, maximum: 3}
	var result DatabaseCheckResult
	if err := reader.inspect(ctx, spec, &result); !errors.Is(err, errCheckIdentity) || result.Review != "" {
		t.Fatal("revoked read", err, result)
	}
	if _, err := reader.call(ctx, "rollback", "", 0, 1); err != nil || strings.Join(actions, ",") != "beginSnapshot,query,query,query,query,rollback" {
		t.Fatal("revoked snapshot not cleaned", actions, err)
	}
}

func TestDatabasePipelineReaderRejectsInvalidReply(t *testing.T) {
	value := "sensitive"
	for _, code := range []string{"readonly", "worker", "transaction", "session", "lost", "cursor", "truncated", "more", "nil", "width", "limit", "driver", "error"} {
		reader := databaseCheckReader{session: "s", worker: "w", authorized: func(context.Context) bool { return true },
			run: func(context.Context, string, p.DBRequest) (p.DBResponse, error) {
				v := p.DBResponse{SessionID: "s", WorkerID: "w", ReadOnly: true, InTransaction: true, Rows: [][]*string{{&value}}}
				switch code {
				case "readonly":
					v.ReadOnly = false
				case "worker":
					v.WorkerID = "other"
				case "transaction":
					v.InTransaction = false
				case "session":
					v.SessionID = "other"
				case "lost":
					v.TransactionLost = true
				case "cursor":
					v.Cursor = "cursor"
				case "truncated":
					v.Truncated = true
				case "more":
					v.More = true
				case "nil":
					v.Rows[0][0] = nil
				case "width":
					v.Rows[0] = append(v.Rows[0], &value)
				case "limit":
					v.Rows = append(v.Rows, v.Rows[0])
				case "driver":
					v.Error = value
				case "error":
					return v, errors.New(value)
				}
				return v, nil
			}}
		if rows, err := reader.call(t.Context(), "query", "SELECT 1", 1, 1); err == nil || rows != nil || strings.Contains(err.Error(), value) {
			t.Fatal("untrusted response accepted or disclosed", code)
		}
	}
}
