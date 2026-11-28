//go:build desktop

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStartupPagePrefillsProxyAndOutputDirectory(t *testing.T) {
	controller := newDesktopController("/data", `http://proxy.example:8080`, `/recordings`, `/default`)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)

	controller.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("GET / returned status %d, want %d", recorder.Code, http.StatusOK)
	}
	for _, value := range []string{`value="http://proxy.example:8080"`, `value="/recordings"`, "选择目录", "保存并启动"} {
		if !strings.Contains(recorder.Body.String(), value) {
			t.Errorf("startup page does not contain %q", value)
		}
	}
}

func TestStartRequiresOutputDirectory(t *testing.T) {
	controller := newDesktopController("/data", "", "", "/default")
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/desktop/start", strings.NewReader(`{"proxy":""}`))
	request.Header.Set("Content-Type", "application/json")

	controller.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("POST /desktop/start returned status %d, want %d", recorder.Code, http.StatusBadRequest)
	}
	if !strings.Contains(recorder.Body.String(), "请选择录制保存目录") {
		t.Fatalf("unexpected start error: %s", recorder.Body.String())
	}
}

func TestDirectoryPickerRequiresRunningDesktopApp(t *testing.T) {
	controller := newDesktopController("/data", "", "", "/default")
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/desktop/select-output-dir", strings.NewReader(`{"directory":"/default"}`))

	controller.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("directory picker returned status %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}
}

func TestStartPersistsSettingsAndSettingsUpdateRestartsBackend(t *testing.T) {
	dataDir := t.TempDir()
	outDir := filepath.Join(dataDir, "recordings")
	controller := newDesktopController(dataDir, "", "", filepath.Join(dataDir, "default"))
	defer controller.shutdown()

	startRecorder := httptest.NewRecorder()
	startRequest := httptest.NewRequest(http.MethodPost, "/desktop/start", strings.NewReader(
		`{"proxy":"","out_dir":"`+outDir+`"}`,
	))
	controller.ServeHTTP(startRecorder, startRequest)
	if startRecorder.Code != http.StatusOK {
		t.Fatalf("POST /desktop/start returned status %d: %s", startRecorder.Code, startRecorder.Body.String())
	}

	settingsPath := filepath.Join(dataDir, "desktop-settings.json")
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("reading persisted settings: %v", err)
	}
	var persisted desktopSettings
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatalf("decoding persisted settings: %v", err)
	}
	if persisted.OutDir != outDir {
		t.Fatalf("persisted output directory = %q, want %q", persisted.OutDir, outDir)
	}

	unchangedRecorder := httptest.NewRecorder()
	unchangedRequest := httptest.NewRequest(http.MethodPost, "/desktop/settings", strings.NewReader(
		`{"proxy":"","out_dir":"`+outDir+`"}`,
	))
	controller.ServeHTTP(unchangedRecorder, unchangedRequest)
	var unchangedResult map[string]bool
	if err := json.Unmarshal(unchangedRecorder.Body.Bytes(), &unchangedResult); err != nil {
		t.Fatalf("decoding unchanged settings response: %v", err)
	}
	if unchangedRecorder.Code != http.StatusOK || unchangedResult["changed"] {
		t.Fatalf("unchanged settings response = status %d, body %s", unchangedRecorder.Code, unchangedRecorder.Body.String())
	}

	newOutDir := filepath.Join(dataDir, "recordings-updated")
	updateRecorder := httptest.NewRecorder()
	updateRequest := httptest.NewRequest(http.MethodPost, "/desktop/settings", strings.NewReader(
		`{"proxy":"","out_dir":"`+newOutDir+`"}`,
	))
	controller.ServeHTTP(updateRecorder, updateRequest)
	if updateRecorder.Code != http.StatusOK {
		t.Fatalf("POST /desktop/settings returned status %d: %s", updateRecorder.Code, updateRecorder.Body.String())
	}
	var result map[string]bool
	if err := json.Unmarshal(updateRecorder.Body.Bytes(), &result); err != nil {
		t.Fatalf("decoding settings update response: %v", err)
	}
	if !result["changed"] || !result["restarted"] {
		t.Fatalf("settings update response = %v, want changed and restarted", result)
	}
	if _, err := os.Stat(newOutDir); err != nil {
		t.Fatalf("updated output directory was not created: %v", err)
	}
	savedSettings, ok, err := loadDesktopSettings(dataDir)
	if err != nil {
		t.Fatalf("loading updated settings: %v", err)
	}
	if !ok || savedSettings.OutDir != newOutDir {
		t.Fatalf("loaded settings = %+v, exists %v; want output directory %q", savedSettings, ok, newOutDir)
	}

	controller.shutdown()
	restartedController := newDesktopController(dataDir, savedSettings.Proxy, savedSettings.OutDir, filepath.Join(dataDir, "default"))
	if err := restartedController.startSavedSettings(); err != nil {
		t.Fatalf("starting from persisted settings: %v", err)
	}
	defer restartedController.shutdown()
	pageRecorder := httptest.NewRecorder()
	restartedController.ServeHTTP(pageRecorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if pageRecorder.Code != http.StatusOK || !strings.Contains(pageRecorder.Body.String(), "ST 录制控制台") {
		t.Fatalf("saved settings did not open the recording console: status %d", pageRecorder.Code)
	}
}
