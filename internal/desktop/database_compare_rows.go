package desktop

import (
	"context"

	"work-studio/internal/studio"
)

func (s *Service) DatabaseCompareRows(ctx context.Context, req studio.DatabaseRowComparison) (studio.DatabaseRowComparisonResult, error) {
	return s.core.DatabaseCompareRows(ctx, req, func(progress studio.DatabaseRowProgress) {
		s.app.Event.Emit("database:compare-rows", progress)
	})
}
