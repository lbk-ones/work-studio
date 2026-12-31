package desktop

import (
	"context"

	"work-studio/internal/studio"
)

// These calls are strictly desktop-local and never use the remote Agent.
func (s *Service) DatabaseRecovery(ctx context.Context, id string) (studio.SQLRecovery, error) {
	return s.core.DatabaseRecovery(ctx, id)
}

func (s *Service) DatabaseRecoveredHistory(ctx context.Context, id string) ([]studio.SQLHistoryEntry, error) {
	return s.core.DatabaseRecoveredHistory(ctx, id)
}

func (s *Service) DatabaseSaveRecovery(ctx context.Context, id string, change studio.SQLRecoveryChange) (string, error) {
	return s.core.DatabaseSaveRecovery(ctx, id, change)
}
