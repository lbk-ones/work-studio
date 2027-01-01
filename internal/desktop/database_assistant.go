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
func (s *Service) DatabaseAssistantSwitch(ctx context.Context, revision, id string) (studio.DatabaseAssistantConfig, error) {
	return s.core.DatabaseAssistantSwitch(ctx, revision, id)
}
func (s *Service) DatabaseAssistantDelete(ctx context.Context, revision string) (studio.DatabaseAssistantConfig, error) {
	return s.core.DatabaseAssistantDelete(ctx, revision)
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
func (s *Service) DatabaseAssistantChat(ctx context.Context, req studio.DatabaseAssistantChatRequest) (studio.DatabaseAssistantChatResult, error) {
	return s.core.DatabaseAssistantChat(ctx, req)
}
func (s *Service) DatabaseAssistantOpenThread(ctx context.Context, scope studio.DatabaseAssistantScope, threadID string) (studio.DatabaseAssistantThread, error) {
	return s.core.DatabaseAssistantOpenThread(ctx, scope, threadID)
}
func (s *Service) DatabaseAssistantThreads(ctx context.Context, scope studio.DatabaseAssistantScope) ([]studio.DatabaseAssistantThreadInfo, error) {
	return s.core.DatabaseAssistantThreads(ctx, scope)
}
func (s *Service) DatabaseAssistantDeleteThread(ctx context.Context, scope studio.DatabaseAssistantScope, threadID, version string) error {
	return s.core.DatabaseAssistantDeleteThread(ctx, scope, threadID, version)
}
