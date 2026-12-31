package desktop

import (
	"context"

	p "work-studio/pkg/agentprotocol"
)

// The caller reads subsequent pages through the normal cursor API.
func (s *Service) DatabaseSchemaPage(ctx context.Context, sessionID, catalog, schema, section string, tables []string) (p.DBResponse, error) {
	return databaseResponse(s.core.DatabaseSchemaPage(ctx, sessionID, catalog, schema, section, tables))
}
