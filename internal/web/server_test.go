package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPageAndEmbeddedAssetsAreServed(t *testing.T) {
	handler := NewHandler(context.Background(), nil, nil)

	tests := []struct {
		path        string
		contentType string
		contains    string
	}{
		{path: "/", contentType: "text/html; charset=utf-8", contains: `/assets/style.css`},
		{path: "/assets/style.css", contentType: "text/css", contains: ".monitor-grid"},
		{path: "/assets/app.js", contentType: "text/javascript", contains: "connectMonitorStream();"},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, tt.path, nil))

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
			}
			if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, tt.contentType) {
				t.Errorf("Content-Type = %q, want prefix %q", got, tt.contentType)
			}
			if !strings.Contains(recorder.Body.String(), tt.contains) {
				t.Errorf("response body does not contain %q", tt.contains)
			}
		})
	}
}

func TestUnusedStartRecordingEndpointIsNotRegistered(t *testing.T) {
	handler := NewHandler(context.Background(), nil, nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/recordings/start", strings.NewReader(`{}`)))

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
}
