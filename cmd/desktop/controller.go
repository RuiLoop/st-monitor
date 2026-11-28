//go:build desktop

package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"st-monitor/internal/config"
	"st-monitor/internal/httpclient"
	"st-monitor/internal/monitor"
	"st-monitor/internal/service"
	"st-monitor/internal/web"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed setup.html
var setupPage embed.FS

type desktopController struct {
	mu             sync.RWMutex
	app            *application.App
	dataDir        string
	initialProxy   string
	initialOutDir  string
	defaultOutDir  string
	consoleHandler http.Handler
	cancel         context.CancelFunc
	recordings     *service.RecordingService
	starting       bool
	closed         bool
}

type desktopSettings struct {
	Proxy  string `json:"proxy"`
	OutDir string `json:"out_dir"`
}

func newDesktopController(dataDir, proxyAddr, outDir, defaultOutDir string) *desktopController {
	return &desktopController{
		dataDir:       dataDir,
		initialProxy:  proxyAddr,
		initialOutDir: outDir,
		defaultOutDir: defaultOutDir,
	}
}

func (c *desktopController) setApp(app *application.App) {
	c.mu.Lock()
	c.app = app
	c.mu.Unlock()
}

func (c *desktopController) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/desktop/select-output-dir":
		c.selectOutputDirectory(w, r)
	case "/desktop/start":
		c.start(w, r)
	case "/desktop/settings":
		c.settings(w, r)
	default:
		c.serveConsoleOrSetup(w, r)
	}
}

func (c *desktopController) serveConsoleOrSetup(w http.ResponseWriter, r *http.Request) {
	c.mu.RLock()
	consoleHandler := c.consoleHandler
	c.mu.RUnlock()
	if consoleHandler != nil {
		consoleHandler.ServeHTTP(w, r)
		return
	}
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "仅支持 GET", http.StatusMethodNotAllowed)
		return
	}

	page, err := template.ParseFS(setupPage, "setup.html")
	if err != nil {
		log.Printf("解析桌面启动设置页面失败: %v", err)
		http.Error(w, "桌面启动设置页面加载失败", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.Execute(w, struct {
		Proxy  string
		OutDir string
	}{Proxy: c.initialProxy, OutDir: c.initialOutDir}); err != nil {
		log.Printf("渲染桌面启动设置页面失败: %v", err)
	}
}

func (c *desktopController) selectOutputDirectory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeDesktopJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 POST"})
		return
	}
	var request struct {
		Directory string `json:"directory"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&request); err != nil {
		writeDesktopJSON(w, http.StatusBadRequest, map[string]string{"error": "目录选择请求格式错误"})
		return
	}

	c.mu.RLock()
	app := c.app
	closed := c.closed
	c.mu.RUnlock()
	if app == nil || closed {
		writeDesktopJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "桌面应用尚未就绪"})
		return
	}

	startDirectory := c.defaultOutDir
	candidate := strings.TrimSpace(request.Directory)
	if candidate != "" {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			startDirectory = candidate
		}
	}
	directory, err := app.Dialog.OpenFile().
		SetTitle("选择录制保存目录").
		SetDirectory(startDirectory).
		CanChooseFiles(false).
		CanChooseDirectories(true).
		PromptForSingleSelection()
	if err != nil {
		writeDesktopJSON(w, http.StatusInternalServerError, map[string]string{"error": "打开目录选择器失败: " + err.Error()})
		return
	}
	writeDesktopJSON(w, http.StatusOK, map[string]any{
		"path":      directory,
		"cancelled": directory == "",
	})
}

func (c *desktopController) start(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeDesktopJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 POST"})
		return
	}
	var request struct {
		Proxy  string `json:"proxy"`
		OutDir string `json:"out_dir"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&request); err != nil {
		writeDesktopJSON(w, http.StatusBadRequest, map[string]string{"error": "启动设置格式错误"})
		return
	}
	if strings.TrimSpace(request.OutDir) == "" {
		writeDesktopJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择录制保存目录"})
		return
	}
	outDir, err := filepath.Abs(strings.TrimSpace(request.OutDir))
	if err != nil {
		writeDesktopJSON(w, http.StatusBadRequest, map[string]string{"error": "录制目录路径无效: " + err.Error()})
		return
	}
	client, err := httpclient.New(strings.TrimSpace(request.Proxy), 20*time.Second)
	if err != nil {
		writeDesktopJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if info, err := os.Stat(outDir); err == nil && !info.IsDir() {
		writeDesktopJSON(w, http.StatusBadRequest, map[string]string{"error": "录制保存路径必须是目录"})
		return
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		writeDesktopJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法检查录制目录: " + err.Error()})
		return
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		writeDesktopJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法创建录制目录: " + err.Error()})
		return
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		writeDesktopJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "桌面应用正在关闭"})
		return
	}
	if c.starting || c.consoleHandler != nil {
		c.mu.Unlock()
		writeDesktopJSON(w, http.StatusConflict, map[string]string{"error": "本地服务已启动或正在启动"})
		return
	}
	c.starting = true
	c.mu.Unlock()

	handler, recordings, cancel, err := c.createBackend(client, outDir)
	if err != nil {
		c.mu.Lock()
		c.starting = false
		c.mu.Unlock()
		writeDesktopJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	settings := desktopSettings{Proxy: strings.TrimSpace(request.Proxy), OutDir: outDir}
	if err := c.saveSettings(settings); err != nil {
		cancel()
		recordings.StopAll()
		c.mu.Lock()
		c.starting = false
		c.mu.Unlock()
		writeDesktopJSON(w, http.StatusInternalServerError, map[string]string{"error": "保存桌面设置失败: " + err.Error()})
		return
	}

	c.mu.Lock()
	if c.closed {
		c.starting = false
		c.mu.Unlock()
		cancel()
		recordings.StopAll()
		writeDesktopJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "桌面应用正在关闭"})
		return
	}
	c.consoleHandler = handler
	c.recordings = recordings
	c.cancel = cancel
	c.initialProxy = settings.Proxy
	c.initialOutDir = settings.OutDir
	c.starting = false
	c.mu.Unlock()

	writeDesktopJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (c *desktopController) settings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		c.mu.RLock()
		settings := desktopSettings{Proxy: c.initialProxy, OutDir: c.initialOutDir}
		c.mu.RUnlock()
		writeDesktopJSON(w, http.StatusOK, settings)
	case http.MethodPost:
		c.updateSettings(w, r)
	default:
		writeDesktopJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 GET、POST"})
	}
}

func (c *desktopController) updateSettings(w http.ResponseWriter, r *http.Request) {
	var request desktopSettings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&request); err != nil {
		writeDesktopJSON(w, http.StatusBadRequest, map[string]string{"error": "设置格式错误"})
		return
	}
	request.Proxy = strings.TrimSpace(request.Proxy)
	request.OutDir = strings.TrimSpace(request.OutDir)
	if request.OutDir == "" {
		writeDesktopJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择录制保存目录"})
		return
	}
	outDir, err := filepath.Abs(request.OutDir)
	if err != nil {
		writeDesktopJSON(w, http.StatusBadRequest, map[string]string{"error": "录制目录路径无效: " + err.Error()})
		return
	}
	client, err := httpclient.New(request.Proxy, 20*time.Second)
	if err != nil {
		writeDesktopJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if info, err := os.Stat(outDir); err == nil && !info.IsDir() {
		writeDesktopJSON(w, http.StatusBadRequest, map[string]string{"error": "录制保存路径必须是目录"})
		return
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		writeDesktopJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法检查录制目录: " + err.Error()})
		return
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		writeDesktopJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法创建录制目录: " + err.Error()})
		return
	}
	request.OutDir = outDir

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		writeDesktopJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "桌面应用正在关闭"})
		return
	}
	if c.starting {
		c.mu.Unlock()
		writeDesktopJSON(w, http.StatusConflict, map[string]string{"error": "设置正在更新"})
		return
	}
	if request.Proxy == c.initialProxy && request.OutDir == c.initialOutDir {
		c.mu.Unlock()
		writeDesktopJSON(w, http.StatusOK, map[string]bool{"ok": true, "changed": false})
		return
	}
	if c.consoleHandler == nil {
		c.mu.Unlock()
		writeDesktopJSON(w, http.StatusConflict, map[string]string{"error": "本地服务尚未启动"})
		return
	}
	c.starting = true
	oldProxy, oldOutDir := c.initialProxy, c.initialOutDir
	oldCancel, oldRecordings := c.cancel, c.recordings
	c.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
	}
	if oldRecordings != nil {
		oldRecordings.StopAll()
	}
	handler, recordings, cancel, err := c.createBackend(client, request.OutDir)
	if err == nil {
		err = c.saveSettings(request)
	}
	if err != nil {
		if cancel != nil {
			cancel()
			recordings.StopAll()
		}
		oldClient, restoreErr := httpclient.New(oldProxy, 20*time.Second)
		if restoreErr == nil {
			var oldHandler http.Handler
			var restoredRecordings *service.RecordingService
			var restoredCancel context.CancelFunc
			oldHandler, restoredRecordings, restoredCancel, restoreErr = c.createBackend(oldClient, oldOutDir)
			if restoreErr == nil {
				c.mu.Lock()
				c.consoleHandler = oldHandler
				c.recordings = restoredRecordings
				c.cancel = restoredCancel
				c.starting = false
				c.mu.Unlock()
			}
		}
		if restoreErr != nil {
			c.mu.Lock()
			c.consoleHandler = nil
			c.recordings = nil
			c.cancel = nil
			c.starting = false
			c.mu.Unlock()
			writeDesktopJSON(w, http.StatusInternalServerError, map[string]string{"error": "更新设置失败: " + err.Error() + "；恢复原服务失败: " + restoreErr.Error()})
			return
		}
		c.mu.Lock()
		c.starting = false
		c.mu.Unlock()
		writeDesktopJSON(w, http.StatusInternalServerError, map[string]string{"error": "更新设置失败，已恢复原服务: " + err.Error()})
		return
	}

	c.mu.Lock()
	if c.closed {
		c.starting = false
		c.mu.Unlock()
		cancel()
		recordings.StopAll()
		writeDesktopJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "桌面应用正在关闭"})
		return
	}
	c.consoleHandler = handler
	c.recordings = recordings
	c.cancel = cancel
	c.initialProxy = request.Proxy
	c.initialOutDir = request.OutDir
	c.starting = false
	c.mu.Unlock()
	writeDesktopJSON(w, http.StatusOK, map[string]bool{"ok": true, "changed": true, "restarted": true})
}

func (c *desktopController) startSavedSettings() error {
	client, err := httpclient.New(strings.TrimSpace(c.initialProxy), 20*time.Second)
	if err != nil {
		return err
	}
	outDir, err := filepath.Abs(strings.TrimSpace(c.initialOutDir))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return err
	}
	handler, recordings, cancel, err := c.createBackend(client, outDir)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.initialOutDir = outDir
	c.consoleHandler = handler
	c.recordings = recordings
	c.cancel = cancel
	c.mu.Unlock()
	return nil
}

func loadDesktopSettings(dataDir string) (desktopSettings, bool, error) {
	data, err := os.ReadFile(filepath.Join(dataDir, "desktop-settings.json"))
	if errors.Is(err, os.ErrNotExist) {
		return desktopSettings{}, false, nil
	}
	if err != nil {
		return desktopSettings{}, false, err
	}
	var settings desktopSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		return desktopSettings{}, false, err
	}
	if strings.TrimSpace(settings.OutDir) == "" {
		return desktopSettings{}, false, errors.New("桌面设置中缺少录制保存目录")
	}
	return settings, true, nil
}

func (c *desktopController) saveSettings(settings desktopSettings) error {
	file, err := os.CreateTemp(c.dataDir, ".desktop-settings-*")
	if err != nil {
		return err
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	if err := file.Chmod(0o600); err != nil {
		file.Close()
		return err
	}
	if err := json.NewEncoder(file).Encode(settings); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(tempPath, filepath.Join(c.dataDir, "desktop-settings.json"))
}

func (c *desktopController) createBackend(client *http.Client, outDir string) (http.Handler, *service.RecordingService, context.CancelFunc, error) {
	ctx, cancel := context.WithCancel(context.Background())
	recordings := service.NewRecordingService(client, config.MouflonKeys(), outDir, 3*time.Second)
	storePath := filepath.Join(c.dataDir, "monitors.json")
	monitors, err := monitor.NewWithStore(client, recordings, storePath)
	if err != nil {
		cancel()
		return nil, nil, nil, err
	}
	monitors.Start(ctx, 3*time.Minute)
	return web.NewHandler(ctx, recordings, monitors), recordings, cancel, nil
}

func (c *desktopController) shutdown() {
	c.mu.Lock()
	c.closed = true
	cancel := c.cancel
	recordings := c.recordings
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if recordings != nil {
		recordings.StopAll()
	}
}

func writeDesktopJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
