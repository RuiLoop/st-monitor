package stripchat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type cacheTestRoundTripper func(*http.Request) (*http.Response, error)

func (f cacheTestRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func cacheTestClient(t *testing.T, idLookups, previewLookups *atomic.Int32, idResponse func() (int, string)) *http.Client {
	t.Helper()
	return &http.Client{Transport: cacheTestRoundTripper(func(req *http.Request) (*http.Response, error) {
		path := strings.ToLower(req.URL.Path)
		status, body := http.StatusOK, "ok"
		switch {
		case strings.Contains(path, "/api/front/users/user-ids/"):
			idLookups.Add(1)
			status, body = idResponse()
		case strings.Contains(path, "/api/front/v2/models/") && strings.HasSuffix(path, "/cam"):
			previewLookups.Add(1)
			body = `{"user":{"user":{"previewUrl":"https://example.com/avatar-preview"}}}`
		case strings.Contains(path, "/api/front/v2/broadcasts/"):
			body = `{"item":{"isLive":true,"status":"public","username":"Alice"}}`
		}
		return &http.Response{
			StatusCode: status,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})}
}

func TestCheckCachesModelIDAcrossCallsAndRestarts(t *testing.T) {
	var idLookups atomic.Int32
	var previewLookups atomic.Int32
	client := cacheTestClient(t, &idLookups, &previewLookups, func() (int, string) {
		return http.StatusOK, `{"id":12345}`
	})
	cachePath := filepath.Join(t.TempDir(), "nested", "model-ids.json")
	cache := newModelIDCache(cachePath)

	for _, username := range []string{"Alice", "ALICE"} {
		status, err := checkWithIDCache(context.Background(), client, username, cache)
		if err != nil || status.ModelID != 12345 {
			t.Fatalf("Check(%q) = %+v, %v; want model ID 12345", username, status, err)
		}
	}
	if got := idLookups.Load(); got != 1 {
		t.Fatalf("second case-insensitive lookup should hit memory cache, got %d ID requests", got)
	}
	if got := previewLookups.Load(); got != 1 {
		t.Fatalf("cached preview should avoid another cam request, got %d", got)
	}

	data, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read persisted model cache: %v", err)
	}
	var persisted map[string]modelCacheEntry
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatalf("decode persisted model cache: %v", err)
	}
	if got := persisted["alice"]; got.ID != 12345 || got.PreviewURL != "https://example.com/avatar-preview" {
		t.Fatalf("persisted cache entry = %+v, want ID and preview URL", got)
	}

	// A new cache instance simulates restarting the process.
	reloaded := newModelIDCache(cachePath)
	status, err := checkWithIDCache(context.Background(), client, "alice", reloaded)
	if err != nil || status.ModelID != 12345 {
		t.Fatalf("Check after reload = %+v, %v; want model ID 12345", status, err)
	}
	if got := idLookups.Load(); got != 1 {
		t.Fatalf("persisted cache should avoid another ID request, got %d", got)
	}
	if got := previewLookups.Load(); got != 1 {
		t.Fatalf("persisted preview should avoid another cam request, got %d", got)
	}
}

func TestCheckDoesNotCacheFailedIDLookup(t *testing.T) {
	var idLookups atomic.Int32
	var previewLookups atomic.Int32
	client := cacheTestClient(t, &idLookups, &previewLookups, func() (int, string) {
		if idLookups.Load() == 1 {
			return http.StatusServiceUnavailable, "temporary failure"
		}
		return http.StatusOK, `{"id":67890}`
	})
	cache := newModelIDCache(filepath.Join(t.TempDir(), "model-ids.json"))

	if _, err := checkWithIDCache(context.Background(), client, "Alice", cache); err == nil {
		t.Fatal("first Check should return the temporary lookup error")
	}
	status, err := checkWithIDCache(context.Background(), client, "Alice", cache)
	if err != nil || status.ModelID != 67890 {
		t.Fatalf("second Check = %+v, %v; want a successful fresh lookup", status, err)
	}
	if got := idLookups.Load(); got != 2 {
		t.Fatalf("failed lookup must not be cached, got %d ID requests", got)
	}
}

func TestCheckRecoversFromCorruptIDCache(t *testing.T) {
	var idLookups atomic.Int32
	var previewLookups atomic.Int32
	client := cacheTestClient(t, &idLookups, &previewLookups, func() (int, string) {
		return http.StatusOK, `{"id":13579}`
	})
	cachePath := filepath.Join(t.TempDir(), "model-ids.json")
	if err := os.WriteFile(cachePath, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}

	status, err := checkWithIDCache(context.Background(), client, "Alice", newModelIDCache(cachePath))
	if err != nil || status.ModelID != 13579 {
		t.Fatalf("Check with corrupt cache = %+v, %v; want model ID 13579", status, err)
	}
	if got := idLookups.Load(); got != 1 {
		t.Fatalf("corrupt cache should fall back to one ID lookup, got %d", got)
	}
	status, err = checkWithIDCache(context.Background(), client, "alice", newModelIDCache(cachePath))
	if err != nil || status.ModelID != 13579 {
		t.Fatalf("reloaded repaired cache = %+v, %v; want model ID 13579", status, err)
	}
	if got := idLookups.Load(); got != 1 {
		t.Fatalf("repaired cache should avoid another ID request, got %d", got)
	}
}

func TestCheckConcurrentMissesShareLookup(t *testing.T) {
	var idLookups atomic.Int32
	var previewLookups atomic.Int32
	client := cacheTestClient(t, &idLookups, &previewLookups, func() (int, string) {
		return http.StatusOK, `{"id":24680}`
	})
	cache := newModelIDCache(filepath.Join(t.TempDir(), "model-ids.json"))

	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			status, err := checkWithIDCache(context.Background(), client, "Alice", cache)
			if err == nil && status.ModelID != 24680 {
				err = errors.New("unexpected model ID")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Check failed: %v", err)
		}
	}
	if got := idLookups.Load(); got != 1 {
		t.Fatalf("concurrent cache misses should share one ID lookup, got %d", got)
	}
	if got := previewLookups.Load(); got != 1 {
		t.Fatalf("concurrent cache misses should share one cam lookup, got %d", got)
	}
}

func TestFetchBroadcastUsesAvatarWhenOfflineAndSnapshotWhenOnline(t *testing.T) {
	cache := newModelIDCache(filepath.Join(t.TempDir(), "model-cache.json"))
	_, err := cache.getOrFetch(context.Background(), "Alice", func() (int64, error) {
		return 12345, nil
	}, func(int64) (string, error) {
		return "https://example.com/avatar-preview", nil
	})
	if err != nil {
		t.Fatalf("seed model cache: %v", err)
	}

	tests := []struct {
		name    string
		isLive  bool
		wantURL string
	}{
		{
			name:    "offline avatar",
			isLive:  false,
			wantURL: "https://example.com/avatar-preview",
		},
		{
			name:    "online snapshot",
			isLive:  true,
			wantURL: "https://img.doppiocdn.media/snapshot/12345/1700000000",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"item":{"isLive":` + strconv.FormatBool(tt.isLive) + `,"status":"public","username":"Alice","snapshotTimestamp":1700000000}}`
			client := &http.Client{Transport: cacheTestRoundTripper(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    req,
				}, nil
			})}
			status, err := fetchBroadcastWithCache(context.Background(), client, "Alice", 12345, cache)
			if err != nil {
				t.Fatalf("fetchBroadcast: %v", err)
			}
			if status.SnapshotURL != tt.wantURL {
				t.Fatalf("SnapshotURL = %q, want %q", status.SnapshotURL, tt.wantURL)
			}
		})
	}
}
