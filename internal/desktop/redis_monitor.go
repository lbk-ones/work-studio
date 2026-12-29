package desktop

import (
	"context"

	"work-studio/internal/studio"
)

func (s *Service) RedisMonitorHistory(ctx context.Context, id string, minutes int, since int64, refresh bool) (studio.RedisMonitorResult, error) {
	return s.core.RedisMonitorHistory(ctx, id, minutes, since, refresh)
}
