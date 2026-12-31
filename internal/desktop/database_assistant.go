package desktop

import (
	"context"

	"work-studio/internal/studio"
)

func (s *Service) DatabaseAssistantConfig(ctx context.Context) (studio.DatabaseAssistantConfig, error) {
	return s.core.DatabaseAssistantConfig(ctx)
}
func (s *Service) DatabaseAssistantSave(ctx context.Context, in studio.DatabaseAssistantSettings) (studio.DatabaseAssistantConfig, error) {
	return s.core.DatabaseAssistantSave(ctx, in)
}
func (s *Service) DatabaseAssistantClear(ctx context.Context, revision string) error {
	return s.core.DatabaseAssistantClear(ctx, revision)
}
func (s *Service) DatabaseAssistantPreview(ctx context.Context, in studio.DatabaseAssistantInput) (studio.DatabaseAssistantPreview, error) {
	return s.core.DatabaseAssistantPreview(ctx, in)
}
func (s *Service) DatabaseAssistantSend(ctx context.Context, in studio.DatabaseAssistantInput, ticket string, approved bool) (string, error) {
	return s.core.DatabaseAssistantSend(ctx, in, ticket, approved)
}
func (s *Service) DatabaseAssistantCancel(ticket string) {
	s.core.DatabaseAssistantCancel(ticket)
}
