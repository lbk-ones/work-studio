package desktop

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

// Version is replaced by the linker in release builds.
var Version = "0.1.0"

type UpdateInfo struct {
	Version    string `json:"version"`
	Notes      string `json:"notes"`
	Prerelease bool   `json:"prerelease"`
}

// Wails forwards the check context to the provider. Keep the user's choice
// scoped to that check, even when they switch channels before the next one.
type includePrereleaseKey struct{}

func isReleaseBuild() bool {
	return productionBuild && os.Getenv("WORK_STUDIO_DEV") != "1"
}

// ConfigureUpdater connects production builds to the project's GitHub Releases.
func ConfigureUpdater(app *application.App) error {
	if !isReleaseBuild() {
		return nil
	}
	return app.Updater.Init(updater.Config{
		CurrentVersion: Version,
		Providers:      []updater.Provider{releaseProvider{}},
		Window:         updater.WindowNone,
	})
}

func (s *Service) CheckForUpdate(ctx context.Context, includePrerelease bool) (*UpdateInfo, error) {
	if !s.updateMu.TryLock() {
		return nil, fmt.Errorf("更新操作正在进行")
	}
	defer s.updateMu.Unlock()
	if s.app.Updater.State() == updater.StateReady {
		return nil, fmt.Errorf("已有下载并校验完成的更新，请先重试安装")
	}
	s.updateDigest = ""
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	release, err := s.app.Updater.Check(context.WithValue(ctx, includePrereleaseKey{}, includePrerelease))
	if err != nil || release == nil {
		return nil, err
	}
	s.updateDigest = hex.EncodeToString(release.Verification.Digest)
	return &UpdateInfo{Version: release.Version, Notes: release.Notes, Prerelease: release.Channel == "prerelease"}, nil
}

func (s *Service) DownloadUpdate(ctx context.Context) error {
	if !s.updateMu.TryLock() {
		return fmt.Errorf("更新操作正在进行")
	}
	defer s.updateMu.Unlock()
	if s.app.Updater.State() != updater.StateAvailable {
		return fmt.Errorf("请先检查可用的更新")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	return s.app.Updater.DownloadAndInstall(ctx)
}

func (s *Service) RestartForUpdate(ctx context.Context) error {
	if !s.updateMu.TryLock() {
		return fmt.Errorf("更新操作正在进行")
	}
	defer s.updateMu.Unlock()
	if s.app.Updater.State() != updater.StateReady {
		return fmt.Errorf("请先下载并校验更新")
	}
	return s.core.RestartWhenIdle(func() error { return s.restartStagedUpdate(ctx) })
}
