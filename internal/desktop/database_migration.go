package desktop

import (
	"context"

	"work-studio/internal/studio"
)

func (s *Service) DatabaseMigrationPreview(ctx context.Context, req studio.DatabaseMigrationRequest) (studio.DatabaseMigrationPreview, error) {
	return s.core.DatabaseMigrationPreview(ctx, req)
}

func (s *Service) DatabaseMigrate(ctx context.Context, req studio.DatabaseMigrationRequest) studio.DatabaseMigrationProgress {
	// Preserve the transaction outcome and committed count on failure.
	result, _ := s.core.DatabaseMigrate(ctx, req, func(v studio.DatabaseMigrationProgress) {
		s.app.Event.Emit("database:migration", v)
	})
	return result
}
