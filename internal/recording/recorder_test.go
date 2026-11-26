package recording

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"st-monitor/internal/hls"
)

type recorderTestRoundTripper func(*http.Request) (*http.Response, error)

func (f recorderTestRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestRecordSegmentsReportsPartialFailureAndRetriesNotFound(t *testing.T) {
	client := &http.Client{Transport: recorderTestRoundTripper(func(req *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, "segment"
		if strings.Contains(req.URL.Path, "missing") {
			status, body = http.StatusNotFound, "not found"
		}
		return &http.Response{
			StatusCode: status,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})}
	outPath := filepath.Join(t.TempDir(), "recording.mp4")
	recorder, err := NewRecorder(client, outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer recorder.Close()
	segments := []hls.HlsSegment{
		{URL: "https://example.com/available.mp4", Sequence: 1},
		{URL: "https://example.com/missing.mp4", Sequence: 2},
	}

	written, err := recorder.recordSegments(context.Background(), segments)
	if err == nil || written != 1 {
		t.Fatalf("first recordSegments() = (%d, %v), want partial write and error", written, err)
	}
	if _, skipped := recorder.seen[2]; skipped {
		t.Fatal("404 segment should remain retryable after its first failure")
	}

	written, err = recorder.recordSegments(context.Background(), segments)
	if err == nil || written != 0 {
		t.Fatalf("second recordSegments() = (%d, %v), want exhausted retry and error", written, err)
	}
	if _, skipped := recorder.seen[2]; !skipped {
		t.Fatal("404 segment should be skipped after retries are exhausted")
	}

	if err := recorder.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "segment" {
		t.Fatalf("recorded content = %q, want successful segment only", raw)
	}
}
