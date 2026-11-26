package web

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"st-monitor/internal/monitor"
	"st-monitor/internal/service"
)

//go:embed index.html assets
var assets embed.FS

func NewHandler(appCtx context.Context, svc *service.RecordingService, monitors *monitor.Service) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", serveIndex)
	mux.Handle("/assets/", http.FileServer(http.FS(assets)))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, map[string]any{"ok": true}) })
	mux.HandleFunc("/api/recordings/stream", streamRecordings(appCtx, svc))
	mux.HandleFunc("/api/recordings/stop", stopRecording(svc))
	mux.HandleFunc("/api/recordings", listRecordings(svc))
	mux.HandleFunc("/api/monitors", monitorsHandler(appCtx, monitors))
	mux.HandleFunc("/api/monitors/record", recordMonitor(appCtx, monitors))
	mux.HandleFunc("/api/monitors/auto-record", autoRecordMonitor(appCtx, monitors))
	mux.HandleFunc("/api/monitors/stream", streamMonitors(appCtx, monitors))
	return withCORS(mux)
}

func streamMonitors(appCtx context.Context, monitors *monitor.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "仅支持 GET"})
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "当前响应不支持流式推送", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		ch, unsubscribe := monitors.Subscribe()
		defer unsubscribe()
		for {
			select {
			case <-appCtx.Done():
				return
			case <-r.Context().Done():
				return
			case list, ok := <-ch:
				if !ok {
					return
				}
				payload, err := json.Marshal(map[string]any{"monitors": list})
				if err != nil {
					return
				}
				if _, err = fmt.Fprintf(w, "event: monitors\ndata: %s\n\n", payload); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}
}

func monitorsHandler(appCtx context.Context, monitors *monitor.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]any{"monitors": monitors.List()})
		case http.MethodPost:
			var req struct {
				Username string `json:"username"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求体 JSON 格式错误"})
				return
			}
			item, err := monitors.Add(appCtx, req.Username)
			if err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{"monitor": item})
		case http.MethodDelete:
			username := r.URL.Query().Get("username")
			if strings.TrimSpace(username) == "" {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请提供 username"})
				return
			}
			monitors.RemoveAsync(username)
			w.WriteHeader(http.StatusNoContent)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "仅支持 GET、POST、DELETE"})
		}
	}
}

func recordMonitor(appCtx context.Context, monitors *monitor.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "仅支持 POST"})
			return
		}
		var req struct {
			Username string `json:"username"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Username) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请提供有效的 username"})
			return
		}
		snap, exists, err := monitors.StartRecording(appCtx, req.Username)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		if exists {
			writeJSON(w, http.StatusConflict, map[string]any{"message": "该模特已在录制中，已跳过重复添加", "recording": snap})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"message": "录制任务已启动", "recording": snap})
	}
}

func autoRecordMonitor(appCtx context.Context, monitors *monitor.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "仅支持 POST"})
			return
		}
		var req struct {
			Username   string `json:"username"`
			AutoRecord bool   `json:"auto_record"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Username) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请提供有效的 username"})
			return
		}
		item, err := monitors.SetAutoRecord(appCtx, req.Username, req.AutoRecord)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "未找到") {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"monitor": item})
	}
}

func serveIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data, err := assets.ReadFile("index.html")
	if err != nil {
		http.Error(w, "页面加载失败", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(data)
}

func streamRecordings(appCtx context.Context, svc *service.RecordingService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "仅支持 GET"})
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "当前响应不支持流式推送", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		ch, unsubscribe := svc.Subscribe()
		defer unsubscribe()
		keepalive := time.NewTicker(15 * time.Second)
		defer keepalive.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-appCtx.Done():
				return
			case list, open := <-ch:
				if !open || !sendEvent(w, flusher, list) {
					return
				}
			case <-keepalive.C:
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}
}

func sendEvent(w http.ResponseWriter, flusher http.Flusher, list []service.RecordingStatus) bool {
	payload, err := json.Marshal(map[string]any{"recordings": list})
	if err != nil {
		return false
	}
	if _, err := fmt.Fprintf(w, "event: recordings\ndata: %s\n\n", payload); err != nil {
		return false
	}
	flusher.Flush()
	return true
}

func stopRecording(svc *service.RecordingService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "仅支持 POST"})
			return
		}
		var req service.StopRecordingRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.ModelName) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请提供有效的 model_name"})
			return
		}
		snap, ok := svc.StopAsync(req.ModelName)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "未找到该模特的活跃录制任务"})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"message": "录制任务正在停止并封装", "recording": snap})
	}
}

func listRecordings(svc *service.RecordingService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "仅支持 GET"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"recordings": svc.List()})
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
