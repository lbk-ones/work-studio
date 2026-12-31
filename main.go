package main

import (
	"embed"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"

	"work-studio/internal/desktop"
	"work-studio/internal/studio"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed build/appicon.png
var icon []byte

func main() {
	startHidden := isAutostartLaunch(os.Args)
	root := os.Getenv("WORK_STUDIO_HOME")
	if startHidden && len(os.Args) > 2 && filepath.IsAbs(os.Args[2]) {
		root = os.Args[2]
	}
	if root == "" {
		config, err := os.UserConfigDir()
		if err != nil {
			log.Fatal(err)
		}
		root = filepath.Join(config, "WorkStudio")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		log.Fatal(err)
	}

	output := io.Writer(os.Stderr)
	logFile, err := openAppLog(root)
	if err != nil {
		log.Printf("打开应用日志失败: %v", err)
	} else {
		defer logFile.Close()
		output = io.MultiWriter(logFile, os.Stderr)
		log.SetOutput(output)
	}

	var window *application.WebviewWindow
	var core *studio.Studio
	var quitting atomic.Bool
	// Only opted-in, open editors need a final save before a native quit.
	// The renderer calls Service.Quit after the local writes complete.
	var hasRecovery atomic.Bool
	flushEditors := func() bool {
		if window == nil || !hasRecovery.Load() {
			return false
		}
		window.EmitEvent("studio:flush-quit")
		return true
	}
	instanceID := "com.workstudio.desktop"
	if os.Getenv("WORK_STUDIO_DEV") == "1" {
		instanceID = "com.workstudio.desktop.dev"
	}
	// Some Linux desktop environments have no system tray.
	traySupported := runtime.GOOS != "linux"
	app := application.New(application.Options{
		Name:        "Work Studio",
		Description: "本地构建与发布工作台",
		Icon:        icon,
		Logger:      slog.New(slog.NewTextHandler(output, nil)),
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: instanceID,
			OnSecondInstanceLaunch: func(data application.SecondInstanceData) {
				if window != nil && !isAutostartLaunch(data.Args) {
					window.Show()
					window.Focus()
				}
			},
		},
		ShouldQuit: func() bool {
			if quitting.Load() || core == nil {
				return true
			}
			if !core.Busy() {
				return !flushEditors()
			}
			window.Show()
			appEventClose(window)
			return false
		},
	})
	core, err = studio.Open(root, func() { app.Event.Emit("studio:changed") })
	if err != nil {
		log.Fatalf("启动 Work Studio v%s 失败: %v", desktop.Version, err)
	}
	defer core.Close()
	if err := desktop.ConfigureUpdater(app); err != nil {
		log.Printf("初始化更新器: %v", err)
	}
	core.SetDesktopNotifier(func(title, message string) {
		go app.Dialog.Info().SetTitle(title).SetMessage(message).Show()
	})

	window = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "Work Studio",
		URL:              "/",
		Width:            1352,
		Height:           900,
		MinWidth:         920,
		MinHeight:        620,
		Hidden:           startHidden,
		Frameless:        runtime.GOOS != "darwin",
		BackgroundColour: application.NewRGB(247, 248, 252),
		Mac: application.MacWindow{
			TitleBar: application.MacTitleBarHiddenInset,
		},
	})
	app.Event.On("studio:recovery-active", func(event *application.CustomEvent) {
		if enabled, ok := event.Data.(bool); ok {
			hasRecovery.Store(enabled)
		}
	})
	window.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		if quitting.Load() {
			return
		}
		if traySupported && !core.QuitOnClose() {
			event.Cancel()
			window.Hide()
		} else if core.Busy() {
			event.Cancel()
			appEventClose(window)
		} else if flushEditors() {
			event.Cancel()
		}
	})

	quit := func() {
		quitting.Store(true)
		app.Quit()
	}
	if traySupported {
		showWindow := func() {
			window.Show()
			if window.IsMinimised() {
				window.UnMinimise()
			}
			window.Focus()
		}
		menu := app.NewMenu()
		menu.Add("打开 Work Studio").OnClick(func(*application.Context) { showWindow() })
		menu.Add("退出").OnClick(func(*application.Context) {
			if !flushEditors() {
				quit()
			}
		})
		app.SystemTray.New().SetIcon(icon).SetMenu(menu).OnClick(showWindow)
	}
	service := desktop.New(core, app, window, traySupported, quit)
	app.RegisterService(application.NewService(service))
	if err := app.Run(); err != nil {
		log.Printf("Work Studio 运行失败: %v", err)
	}
}

func isAutostartLaunch(args []string) bool {
	return runtime.GOOS == "windows" && len(args) > 1 && args[1] == desktop.AutostartArgument
}

func openAppLog(root string) (*os.File, error) {
	dir := filepath.Join(root, "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(dir, "app.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
}

func appEventClose(window *application.WebviewWindow) {
	window.EmitEvent("studio:close-request")
}
