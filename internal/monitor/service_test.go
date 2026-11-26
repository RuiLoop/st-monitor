package monitor

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"st-monitor/internal/service"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func newTestHTTPClient() *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			body := ""
			status := http.StatusOK
			switch {
			case strings.HasSuffix(strings.ToLower(req.URL.Path), "/api/front/users/user-ids/bob"):
				body = `{"id": 67890}`
			case strings.Contains(req.URL.Path, "/api/front/users/user-ids/"):
				body = `{"id": 12345}`
			case strings.HasSuffix(req.URL.Path, "/api/front/v2/broadcasts/67890"):
				body = `{"item":{"isLive":true,"status":"public","username":"bob","snapshotTimestamp":1700000000}}`
			case strings.Contains(req.URL.Path, "/api/front/v2/broadcasts/"):
				body = `{"item":{"isLive":true,"status":"public","username":"Alice","snapshotTimestamp":1700000000}}`
			case strings.HasSuffix(req.URL.Path, ".m3u8"):
				body = "#EXTM3U\n#EXT-X-TARGETDURATION:2\n"
			default:
				body = "ok"
			}
			return &http.Response{
				StatusCode: status,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		}),
	}
}

func waitForRecordingState(t *testing.T, ch <-chan []Status, username string, want bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case list, ok := <-ch:
			if !ok {
				t.Fatalf("监控订阅通道意外关闭")
			}
			for _, item := range list {
				if strings.EqualFold(item.Username, username) && item.Recording == want {
					return
				}
			}
		case <-deadline:
			t.Fatalf("等待 %s 的监控录制状态变为 %v 超时", username, want)
		}
	}
}

func TestSyncRecordingStartAndStopWithoutRefresh(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := newTestHTTPClient()
	recSvc := service.NewRecordingService(client, nil, t.TempDir(), time.Hour)
	monSvc := New(client, recSvc)
	monSvc.Start(ctx, time.Hour)

	st, err := monSvc.Add(ctx, "Alice")
	if err != nil {
		t.Fatalf("Add 失败: %v", err)
	}
	if st.Recording {
		t.Fatalf("初始不应处于录制状态")
	}

	ch, unsub := monSvc.Subscribe()
	defer unsub()
	waitForRecordingState(t, ch, "Alice", false)

	_, _, err = recSvc.Start(ctx, service.StartRecordingRequest{
		ModelName:   "alice",
		Resolution:  "720p",
		PlaylistURL: "https://example.com/live/alice.m3u8",
	})
	if err != nil {
		t.Fatalf("启动录制失败: %v", err)
	}

	waitForRecordingState(t, ch, "Alice", true)

	if _, ok := recSvc.Stop("alice"); !ok {
		t.Fatalf("停止录制失败")
	}

	waitForRecordingState(t, ch, "Alice", false)

	list := monSvc.List()
	if len(list) != 1 || list[0].Recording {
		t.Fatalf("停止录制后 List() 仍显示录制中: %+v", list)
	}
}

func TestListResetsStaleCachedRecordingState(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := newTestHTTPClient()
	recSvc := service.NewRecordingService(client, nil, t.TempDir(), time.Hour)
	monSvc := New(client, recSvc)

	_, _, err := recSvc.Start(ctx, service.StartRecordingRequest{
		ModelName:   "Alice",
		Resolution:  "720p",
		PlaylistURL: "https://example.com/live/alice.m3u8",
	})
	if err != nil {
		t.Fatalf("启动录制失败: %v", err)
	}

	st, err := monSvc.Add(ctx, "Alice")
	if err != nil {
		t.Fatalf("Add 失败: %v", err)
	}
	if !st.Recording {
		t.Fatalf("录制进行中时 Add 应返回 Recording=true")
	}

	if _, ok := recSvc.Stop("Alice"); !ok {
		t.Fatalf("停止录制失败")
	}

	list := monSvc.List()
	if len(list) != 1 || list[0].Recording {
		t.Fatalf("录制结束后未重新 Refresh 时 List() 应返回 Recording=false, 实际: %+v", list)
	}

	ch, unsub := monSvc.Subscribe()
	defer unsub()
	waitForRecordingState(t, ch, "Alice", false)
}

func TestRefreshPreservesLastKnownStatusOnError(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("temporarily unavailable")),
			Request:    req,
		}, nil
	})}
	monSvc := New(client, nil)
	monSvc.items["alice"] = Status{
		Username:    "Alice",
		ModelID:     12345,
		Online:      true,
		Public:      true,
		SnapshotURL: "https://example.com/snapshot",
		AutoRecord:  true,
	}

	got, err := monSvc.Refresh(context.Background(), "Alice")
	if err == nil {
		t.Fatal("Refresh should return the upstream error")
	}
	if !got.Online || !got.Public || !got.AutoRecord || got.ModelID != 12345 || got.SnapshotURL != "https://example.com/snapshot" {
		t.Fatalf("Refresh lost last known status after error: %+v", got)
	}
	if got.LastError == "" {
		t.Fatal("Refresh should expose the current error")
	}
}

func TestPersistAndReloadMonitors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := newTestHTTPClient()
	recSvc := service.NewRecordingService(client, nil, t.TempDir(), time.Hour)
	storePath := filepath.Join(t.TempDir(), "nested", "monitors.json")

	monSvc, err := NewWithStore(client, recSvc, storePath)
	if err != nil {
		t.Fatalf("首次初始化 NewWithStore 失败: %v", err)
	}
	if len(monSvc.List()) != 0 {
		t.Fatalf("初始应为空列表")
	}

	if _, err := monSvc.Add(ctx, "bob"); err != nil {
		t.Fatalf("Add bob 失败: %v", err)
	}
	if _, err := monSvc.Add(ctx, "alice"); err != nil {
		t.Fatalf("Add alice 失败: %v", err)
	}

	raw, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatalf("读取持久化文件失败: %v", err)
	}
	if !strings.Contains(string(raw), `"Alice"`) || !strings.Contains(string(raw), `"bob"`) {
		t.Fatalf("持久化内容不符合预期: %s", string(raw))
	}

	// 模拟服务重启：使用同一路径重新创建 Service，应自动恢复已保存主播
	reloaded, err := NewWithStore(client, recSvc, storePath)
	if err != nil {
		t.Fatalf("重启加载 NewWithStore 失败: %v", err)
	}
	list := reloaded.List()
	if len(list) != 2 || list[0].Username != "Alice" || list[0].ModelID != 12345 || list[1].Username != "bob" || list[1].ModelID != 67890 {
		t.Fatalf("重启后恢复列表不符合预期: %+v", list)
	}

	// 移除一位后应同步持久化更新
	reloaded.Remove("bob")
	reloadedAgain, err := NewWithStore(client, recSvc, storePath)
	if err != nil {
		t.Fatalf("再次加载 NewWithStore 失败: %v", err)
	}
	list = reloadedAgain.List()
	if len(list) != 1 || list[0].Username != "Alice" {
		t.Fatalf("移除后持久化结果不符合预期: %+v", list)
	}
}

func TestStartRecordingUsesCachedModelIDAndParsesMasterM3U8(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var userIDLookups atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			body := "ok"
			switch {
			case strings.Contains(req.URL.Path, "/api/front/users/user-ids/"):
				userIDLookups.Add(1)
				body = `{"id": 185693539}`
			case strings.Contains(req.URL.Path, "/api/front/v2/broadcasts/185693539"):
				body = `{"item":{"isLive":true,"status":"public","username":"Alice","snapshotTimestamp":1700000000}}`
			case req.URL.Host == "edge-hls.doppiocdn.net" && strings.Contains(req.URL.Path, "/hls/185693539/master/185693539_auto.m3u8"):
				body = `#EXTM3U
#EXT-X-VERSION:6
#EXT-X-MOUFLON:PSCH:v2:1Dzcc6OjP73LKbtI
#EXT-X-MOUFLON:PSCH:v2:NTK9aqcLmNFMWrpQ
#EXT-X-STREAM-INF:BANDWIDTH=4859289,CODECS="avc1.42c028,mp4a.40.2",RESOLUTION=1920x1080,NAME="source"
https://media-hls.doppiocdn.net/b-hls-26/185693539/185693539.m3u8?playlistType=lowLatency&preferredVideoCodec=h264
#EXT-X-STREAM-INF:BANDWIDTH=2553548,CODECS="avc1.4d6028,mp4a.40.2",RESOLUTION=1920x1080,NAME="720p"
https://media-hls.doppiocdn.net/b-hls-26/185693539/185693539_720p.m3u8?playlistType=lowLatency&preferredVideoCodec=h264
`
			case strings.HasSuffix(req.URL.Path, ".m3u8"):
				body = "#EXTM3U\n#EXT-X-TARGETDURATION:2\n"
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		}),
	}

	storePath := filepath.Join(t.TempDir(), "monitors.json")
	if err := os.WriteFile(storePath, []byte(`{"items":[{"username":"Alice","model_id":185693539}]}`), 0o644); err != nil {
		t.Fatalf("写入预设缓存失败: %v", err)
	}

	keys := map[string]string{"NTK9aqcLmNFMWrpQ": "tOcYOap4Ty1l9Jzb"}
	recSvc := service.NewRecordingService(client, keys, t.TempDir(), time.Hour)
	monSvc, err := NewWithStore(client, recSvc, storePath)
	if err != nil {
		t.Fatalf("NewWithStore 失败: %v", err)
	}

	// 验证 Refresh 复用缓存 model_id，不调用 user-ids 接口
	if _, err := monSvc.Refresh(ctx, "Alice"); err != nil {
		t.Fatalf("Refresh 失败: %v", err)
	}
	if got := userIDLookups.Load(); got != 0 {
		t.Fatalf("已有缓存 model_id 时不应调用 user-ids 接口，实际调用次数: %d", got)
	}

	// 验证 StartRecording 复用缓存 model_id，首选 720p，提取 RESOLUTION，拼接 psch & pkey
	snap, exists, err := monSvc.StartRecording(ctx, "Alice")
	if err != nil || exists {
		t.Fatalf("StartRecording 失败: snap=%+v exists=%v err=%v", snap, exists, err)
	}
	defer recSvc.Stop("Alice")

	if got := userIDLookups.Load(); got != 0 {
		t.Fatalf("StartRecording 也不应调用 user-ids 接口，实际调用次数: %d", got)
	}
	wantURL := "https://media-hls.doppiocdn.net/b-hls-26/185693539/185693539_720p.m3u8?playlistType=lowLatency&preferredVideoCodec=h264&psch=v2&pkey=NTK9aqcLmNFMWrpQ"
	if snap.ModelName != "Alice" || snap.Resolution != "1920x1080" || snap.PlaylistURL != wantURL {
		t.Fatalf("启动参数不符合预期: %+v", snap)
	}
}

func TestRecordingRemuxTransitionRefreshesMonitorStatus(t *testing.T) {
	var statusLookups atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		status := http.StatusOK
		body := "ok"
		switch {
		case strings.Contains(req.URL.Path, "/api/front/v2/broadcasts/12345"):
			statusLookups.Add(1)
			body = `{"item":{"isLive":false,"status":"off","username":"Alice"}}`
		case strings.Contains(req.URL.Path, "/playlist.m3u8"):
			status = http.StatusServiceUnavailable
			body = "temporarily unavailable"
		}
		return &http.Response{
			StatusCode: status,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recSvc := service.NewRecordingService(client, nil, t.TempDir(), time.Hour)
	monSvc := New(client, recSvc)
	monSvc.items["alice"] = Status{
		Username: "Alice",
		ModelID:  12345,
		Online:   true,
		Public:   true,
	}
	updates, unsubscribe := monSvc.Subscribe()
	defer unsubscribe()
	<-updates

	if _, exists, err := recSvc.Start(ctx, service.StartRecordingRequest{
		ModelName:   "Alice",
		PlaylistURL: "https://example.com/playlist.m3u8",
	}); err != nil || exists {
		t.Fatalf("Start recording: exists=%v err=%v", exists, err)
	}
	go monSvc.watchRecordings(ctx)

	deadline := time.Now().Add(3 * time.Second)
	for {
		monSvc.mu.RLock()
		watching := monSvc.hasRecStream
		monSvc.mu.RUnlock()
		if watching {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("recording watcher did not start")
		}
		time.Sleep(time.Millisecond)
	}

	if _, ok := recSvc.StopAsync("Alice"); !ok {
		t.Fatal("StopAsync did not find active recording")
	}

	for {
		select {
		case list := <-updates:
			if len(list) == 1 && !list[0].Online && list[0].Detail == "off" {
				if got := statusLookups.Load(); got != 1 {
					t.Fatalf("got %d immediate status lookups, want 1", got)
				}
				recSvc.StopAll()
				return
			}
		case <-time.After(3 * time.Second):
			t.Fatal("monitor status was not refreshed and pushed after remux began")
		}
	}
}

func TestRemoveStopsActiveRecording(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := newTestHTTPClient()
	recSvc := service.NewRecordingService(client, nil, t.TempDir(), time.Hour)
	storePath := filepath.Join(t.TempDir(), "monitors.json")

	monSvc, err := NewWithStore(client, recSvc, storePath)
	if err != nil {
		t.Fatalf("NewWithStore 失败: %v", err)
	}
	monSvc.Start(ctx, time.Hour)

	if _, err := monSvc.Add(ctx, "Alice"); err != nil {
		t.Fatalf("Add 失败: %v", err)
	}

	if _, _, err := recSvc.Start(ctx, service.StartRecordingRequest{
		ModelName:   "Alice",
		Resolution:  "720p",
		PlaylistURL: "https://example.com/live/alice.m3u8",
	}); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	if len(recSvc.List()) != 1 {
		t.Fatalf("移除前应有 1 个活跃录制任务")
	}

	monSvc.Remove("alice")

	if len(monSvc.List()) != 0 {
		t.Fatalf("移除后监控列表应为空")
	}
	if len(recSvc.List()) != 0 {
		t.Fatalf("移除后应已停止并完成收尾，实际活跃任务数: %d", len(recSvc.List()))
	}
}
