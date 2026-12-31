package studio

import (
	"context"
	"errors"

	p "work-studio/pkg/agentprotocol"
)

// Immutable for the lifetime of a dedicated environment connection.
// Kept separate from the profile used to authorize a migration writer.
type databaseEnvironmentLease struct {
	DatabaseEnvironment
	catalog string
}

func (l *databaseEnvironmentLease) matchesScope(catalog, schema string) bool {
	switch l.Engine {
	case "mysql":
		return catalog == l.Scope && (schema == "" || schema == l.Scope)
	case "postgresql":
		return schema == l.Scope && (catalog == "" || catalog == l.catalog)
	default:
		return false
	}
}

// Only server-generated requests can carry this marker. In particular it
// must never be sourced from a public DBRequest or the caller's SQL text.
type environmentReadKey struct{}
type environmentRead struct {
	check           *DatabaseEnvironment
	catalog, schema string
}

func (r environmentRead) reader(s *Studio) compareRead {
	return func(ctx context.Context, id string, q p.DBRequest) (p.DBResponse, error) {
		return s.DatabaseRun(context.WithValue(ctx, environmentReadKey{}, r), id, q)
	}
}

var errEnvironmentScope = errors.New("项目环境检查连接仅支持授权范围内的只读校验和对比")

func (s *Studio) checkEnvironmentRequest(ctx context.Context, lease *databaseEnvironmentLease, q *p.DBRequest) error {
	if q == nil {
		return errEnvironmentScope
	}
	r, internal := ctx.Value(environmentReadKey{}).(environmentRead)
	check := internal && r.check != nil && *r.check == lease.DatabaseEnvironment
	compare := internal && r.check == nil && lease.matchesScope(r.catalog, r.schema)
	if !check && !compare && (q.SQL != "" || len(q.Params)+len(q.Batch)+len(q.Edits) != 0) {
		return errEnvironmentScope
	}
	switch q.Action {
	case "release":
		// Cleanup remains available even after a revocation.
		if q.Cursor != "" {
			return nil
		}
		return errEnvironmentScope
	case "rollback":
		if check {
			return nil
		}
		return errEnvironmentScope
	case "fetch":
		if q.Cursor == "" {
			return errEnvironmentScope
		}
	case "tables", "describe":
		if q.ObjectType != "TABLE" || !lease.matchesScope(q.Catalog, q.Schema) {
			return errEnvironmentScope
		}
	case "beginSnapshot", "instanceMonitor":
		if !check {
			return errEnvironmentScope
		}
	case "query":
		if !check && !compare {
			return errEnvironmentScope
		}
	case "export":
		if !compare {
			return errEnvironmentScope
		}
	default:
		return errEnvironmentScope
	}
	current, err := s.environment(ctx, lease.ProjectID, lease.ID)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || current != lease.DatabaseEnvironment {
		return errEnvironmentChanged
	}
	return nil
}
