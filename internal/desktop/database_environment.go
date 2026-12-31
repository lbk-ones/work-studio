package desktop

import (
	"context"
	"work-studio/internal/studio"
	p "work-studio/pkg/agentprotocol"
)

func (s *Service) DatabaseEnvironments(ctx context.Context, projectID string) ([]studio.DatabaseEnvironment, error) {
	return s.core.DatabaseEnvironments(ctx, projectID)
}
func (s *Service) DatabaseSaveEnvironment(ctx context.Context, e studio.DatabaseEnvironment) (studio.DatabaseEnvironment, error) {
	return s.core.DatabaseSaveEnvironment(ctx, e)
}
func (s *Service) DatabaseDeleteEnvironment(ctx context.Context, projectID, envID, revision string) error {
	return s.core.DatabaseDeleteEnvironment(ctx, projectID, envID, revision)
}
func (s *Service) DatabaseCheckEnvironment(ctx context.Context, projectID, envID, revision string, monitor bool) (studio.DatabaseReleaseEvent, error) {
	return s.core.DatabaseCheckEnvironment(ctx, projectID, envID, revision, monitor)
}
func (s *Service) DatabaseInspectEnvironment(ctx context.Context, projectID, envID, revision string) (p.DBResponse, error) {
	return s.core.DatabaseInspectEnvironment(ctx, projectID, envID, revision)
}
func (s *Service) DatabaseReleaseHistory(ctx context.Context, projectID, envID string) ([]studio.DatabaseReleaseEvent, error) {
	return s.core.DatabaseReleaseHistory(ctx, projectID, envID)
}
