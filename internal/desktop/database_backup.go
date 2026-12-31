package desktop

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"work-studio/internal/studio"
)

func (s *Service) DatabaseBackups() studio.DatabaseBackupState { return s.core.DatabaseBackups() }
func (s *Service) DatabaseBackupDefinition(ctx context.Context, id string, index int) (studio.DatabaseBackupDefinition, error) {
	return s.core.DatabaseBackupDefinition(ctx, id, index)
}
func (s *Service) DatabaseBackupStart(ctx context.Context, req studio.DatabaseBackupRequest) (string, error) {
	return s.core.DatabaseBackupStart(ctx, req)
}
func (s *Service) DatabaseBackupCancel(id string) error { return s.core.DatabaseBackupCancel(id) }
func (s *Service) DatabaseBackupDelete(id string) error { return s.core.DatabaseBackupDelete(id) }
func (s *Service) DatabaseBackupScheduleAdd(ctx context.Context, plan studio.DatabaseBackupSchedule) error {
	return s.core.DatabaseBackupScheduleAdd(ctx, plan)
}
func (s *Service) DatabaseBackupScheduleRemove(id string) error {
	return s.core.DatabaseBackupScheduleRemove(id)
}

// Only native selection grants access to one file. Neither paths nor saved
// connection credentials are accepted from the webview for portable backups.
func (s *Service) DatabaseBackupExport(ctx context.Context, archiveID, password string) (string, error) {
	name := "WorkStudio-" + time.Now().Format("20060102-150405") + ".wsbp"
	path, err := dialogSelection(s.app.Dialog.SaveFile().SetFilename(name).
		AddFilter("Work Studio 便携备份", "*.wsbp").AttachToWindow(s.window).PromptForSingleSelection())
	if err != nil || path == "" {
		return "", err
	}
	if !strings.EqualFold(filepath.Ext(path), ".wsbp") {
		path += ".wsbp"
	}
	return s.core.DatabaseBackupExport(ctx, archiveID, path, password)
}

func (s *Service) DatabaseBackupImport(ctx context.Context, password string) (string, error) {
	path, err := dialogSelection(s.app.Dialog.OpenFile().SetTitle("选择便携备份").
		AddFilter("Work Studio 便携备份", "*.wsbp").CanChooseFiles(true).CanChooseDirectories(false).
		AttachToWindow(s.window).PromptForSingleSelection())
	if err != nil || path == "" {
		return "", err
	}
	return s.core.DatabaseBackupImport(ctx, path, password)
}
