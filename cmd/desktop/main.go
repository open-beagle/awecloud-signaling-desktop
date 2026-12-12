package main

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	desktopapp "github.com/open-beagle/awecloud-signaling-desktop/internal/app"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/assets"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/config"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/diagnostics"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/launcheripc"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/netutil"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/singleton"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/telemetry"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/tray"
	appVersion "github.com/open-beagle/awecloud-signaling-desktop/internal/version"
)

func main() {
	// Linux 环境下设置环境变量，跳过 WebView 的 TLS 证书验证
	if runtime.GOOS == "linux" {
		os.Setenv("WEBKIT_IGNORE_TLS_ERRORS", "1")
		log.Printf("[Main] Set WEBKIT_IGNORE_TLS_ERRORS=1 for Linux WebView")
	}

	// 单实例检查
	if !singleton.CheckSingleInstance() {
		log.Println("应用已在运行中，退出当前实例")
		os.Exit(0)
	}
	defer singleton.ReleaseSingleInstance()
	if appDir, err := config.GetAppDir(); err == nil {
		if err := diagnostics.Init(appDir); err == nil {
			log.SetOutput(io.MultiWriter(os.Stderr, diagnostics.Writer{}))
		} else {
			log.Printf("Diagnostic logs unavailable: %v", err)
		}
	}
	log.Printf("[Startup] version=%s commit=%s build=%s", appVersion.Version, appVersion.GitCommit, appVersion.BuildNumber)
	diagnostics.EnableDiscoveryLogging()

	// 加载配置
	cfg, err := config.Load()
	if err != nil {
		log.Printf("Failed to load config: %v", err)
		cfg = &config.Config{
			Telemetry: config.TelemetryConfig{
				Name:      "signaling-desktop",
				Namespace: "default",
				Cluster:   "default",
			},
		}
	}
	go netutil.EnsureProcessSafeResolverForTarget(cfg.ServerAddress)

	// 设置 telemetry 日志记录器
	telemetry.SetLogger(&telemetryLogger{})

	// 初始化 OpenTelemetry
	if err := telemetry.Init(telemetry.Config{
		Endpoint:    cfg.Telemetry.Endpoint,
		ServiceName: cfg.Telemetry.Name,
		Namespace:   cfg.Telemetry.Namespace,
		Cluster:     cfg.Telemetry.Cluster,
	}, &telemetry.BuildInfo{
		Version:   appVersion.Version,
		GitCommit: appVersion.GitCommit,
		BuildDate: appVersion.BuildTime,
		GoVersion: "go1.25+",
	}, &telemetry.ProcessAttributes{
		User: cfg.ClientID, // 使用 ClientID 作为用户标识
	}); err != nil {
		log.Printf("Warning: Failed to initialize OpenTelemetry: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := telemetry.Shutdown(ctx); err != nil {
			log.Printf("Warning: Failed to shutdown OpenTelemetry: %v", err)
		}
	}()

	// 创建应用实例
	app := desktopapp.New()

	frontendFS, err := assets.Frontend()
	if err != nil {
		log.Fatalf("Failed to get embedded frontend assets: %v", err)
	}

	winOpts := application.WindowsOptions{
		DisableQuitOnLastWindowClosed: true,
	}
	windowTitle := "VerdantFlare Signal"
	if customAppDir := strings.TrimSpace(os.Getenv("SIGNAL_DESKTOP_APP_DIR")); customAppDir != "" {
		windowTitle = "VerdantFlare Signal [Staging]"
		if absAppDir, absErr := filepath.Abs(customAppDir); absErr == nil {
			webviewDir := filepath.Join(absAppDir, "webview2")
			if mkErr := os.MkdirAll(webviewDir, 0700); mkErr == nil {
				winOpts.WebviewUserDataPath = webviewDir
			}
		}
	}

	// 创建 Wails v3 应用
	mainApp := application.New(application.Options{
		Name:        "awecloud-signaling",
		Description: "VerdantFlare Signal Desktop Client",
		Icon:        tray.IconPng,
		Services: []application.Service{
			application.NewService(app),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(frontendFS),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: false,
		},
		Linux: application.LinuxOptions{
			DisableQuitOnLastWindowClosed: true,
		},
		Windows: winOpts,
	})

	// 创建主窗口
	mainWindow := mainApp.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:     windowTitle,
		Width:     1024,
		Height:    768,
		MinWidth:  800,
		MinHeight: 600,
		BackgroundColour: application.RGBA{
			Red: 255, Green: 255, Blue: 255, Alpha: 255,
		},
		URL: "/",
	})

	// 设置窗口关闭事件 - 隐藏到托盘而不是关闭
	mainWindow.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		log.Printf("[Main] Window close event, hiding to tray")
		event.Cancel()
		mainWindow.Hide()
	})

	app.SetRuntime(mainApp, mainWindow, tray.IconPng)
	app.Startup()

	// Launcher IPC 握手与就绪上报
	if ipcClient, err := launcheripc.NewClientFromEnv(); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if _, err := ipcClient.Connect(ctx, &launcheripc.ConnectRequest{
			PID:              os.Getpid(),
			Version:          appVersion.Version,
			ProcessStartedAt: time.Now().UTC().Format(time.RFC3339),
		}); err != nil {
			log.Printf("[IPC] Connect to Launcher failed: %v", err)
		} else {
			_ = ipcClient.SendAppReady(ctx, appVersion.Version, os.Getpid())
			log.Printf("[IPC] Connected to Launcher & sent SendAppReady")
		}
		cancel()
	}

	// 运行应用
	err = mainApp.Run()
	if err != nil {
		log.Fatal("Error:", err.Error())
	}
}

// telemetryLogger 实现 telemetry.Logger 接口
type telemetryLogger struct{}

func (l *telemetryLogger) Info(args ...interface{}) {
	log.Println(args...)
}

func (l *telemetryLogger) Infof(format string, args ...interface{}) {
	log.Printf(format, args...)
}

func (l *telemetryLogger) Warn(args ...interface{}) {
	log.Println(args...)
}

func (l *telemetryLogger) Warnf(format string, args ...interface{}) {
	log.Printf(format, args...)
}
