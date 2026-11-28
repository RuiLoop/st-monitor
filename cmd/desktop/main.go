//go:build desktop

package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"st-monitor/internal/appdata"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

func main() {
	dataDir, err := appdata.Directory()
	if err != nil {
		log.Fatalf("初始化桌面应用数据目录失败: %v", err)
	}
	defaultOutDir := filepath.Join(dataDir, "recordings")
	if err := os.MkdirAll(defaultOutDir, 0o700); err != nil {
		log.Fatalf("创建默认录制目录失败: %v", err)
	}

	outDir := flag.String("out-dir", defaultOutDir, "录制文件保存目录")
	proxyAddr := flag.String("proxy", "", "HTTP/HTTPS 代理地址")
	flag.Parse()

	explicitProxy, explicitOutDir := false, false
	flag.Visit(func(value *flag.Flag) {
		switch value.Name {
		case "proxy":
			explicitProxy = true
		case "out-dir":
			explicitOutDir = true
		}
	})
	settings, hasSavedSettings, err := loadDesktopSettings(dataDir)
	if err != nil {
		log.Printf("加载桌面设置失败，将显示设置页面: %v", err)
		hasSavedSettings = false
	}
	if hasSavedSettings {
		if !explicitProxy {
			*proxyAddr = settings.Proxy
		}
		if !explicitOutDir {
			*outDir = settings.OutDir
		}
	}
	controller := newDesktopController(dataDir, *proxyAddr, *outDir, defaultOutDir)
	app := application.New(application.Options{
		Name:        "ST Monitor",
		Description: "直播监控与录制",
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
		Linux: application.LinuxOptions{
			ApplicationID: "com.ruiloop.stmonitor",
		},
		Assets: application.AssetOptions{
			Handler:    controller,
			Middleware: routeWailsAssets(controller),
		},
	})
	controller.setApp(app)
	if hasSavedSettings {
		if err := controller.startSavedSettings(); err != nil {
			log.Printf("使用已保存设置启动失败，将显示设置页面: %v", err)
		}
	}
	window := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:  "ST Monitor",
		Width:  1100,
		Height: 760,
		URL:    "/",
	})
	var quitOnce sync.Once
	window.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		event.Cancel()
		quitOnce.Do(func() {
			window.SetTitle("正在停止录制并封装 MP4…")
			go func() {
				controller.shutdown()
				app.Quit()
			}()
		})
	})

	runErr := app.Run()
	controller.shutdown()
	if runErr != nil {
		log.Fatal(runErr)
	}
}

func routeWailsAssets(handler http.Handler) application.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/wails/") {
				next.ServeHTTP(w, r)
				return
			}
			handler.ServeHTTP(w, r)
		})
	}
}
