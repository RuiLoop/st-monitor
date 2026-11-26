package monitor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"st-monitor/internal/hls"
	"st-monitor/internal/httpclient"
	"st-monitor/internal/service"
	"st-monitor/internal/stripchat"
)

type Status struct {
	Username    string    `json:"username"`
	ModelID     int64     `json:"model_id,omitempty"`
	Online      bool      `json:"online"`
	Public      bool      `json:"public"`
	Recording   bool      `json:"recording"`
	AutoRecord  bool      `json:"auto_record"`
	SnapshotURL string    `json:"snapshot_url,omitempty"`
	Detail      string    `json:"detail,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
	CheckedAt   time.Time `json:"checked_at"`
}
type Service struct {
	client       *http.Client
	recordings   *service.RecordingService
	storePath    string
	saveMu       sync.Mutex
	mu           sync.RWMutex
	items        map[string]Status
	subscribers  map[chan []Status]struct{}
	hasRecStream bool
	recSet       map[string]struct{}
}

type persistedMonitorItem struct {
	Username   string `json:"username"`
	ModelID    int64  `json:"model_id,omitempty"`
	AutoRecord bool   `json:"auto_record,omitempty"`
}

type persistedMonitors struct {
	Items    []persistedMonitorItem `json:"items,omitempty"`
	Monitors []string               `json:"monitors,omitempty"`
}

func New(client *http.Client, recordings *service.RecordingService) *Service {
	return &Service{
		client:      client,
		recordings:  recordings,
		items:       map[string]Status{},
		subscribers: map[chan []Status]struct{}{},
		recSet:      map[string]struct{}{},
	}
}

// NewWithStore creates a monitor service backed by a JSON file for persisting monitored usernames across restarts.
func NewWithStore(client *http.Client, recordings *service.RecordingService, storePath string) (*Service, error) {
	s := New(client, recordings)
	s.storePath = strings.TrimSpace(storePath)
	if s.storePath == "" {
		return s, nil
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// Start runs one shared monitor loop and watches recording updates. Browser clients receive its updates over SSE.
func (s *Service) Start(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		log.Printf("监控轮询间隔必须大于 0，已跳过启动")
		return
	}
	if s.recordings != nil {
		go s.watchRecordings(ctx)
	}
	go func() {
		s.refreshAll(ctx)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.refreshAll(ctx)
			}
		}
	}()
}
func (s *Service) Add(ctx context.Context, username string) (Status, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return Status{}, errors.New("username 不能为空")
	}
	key := strings.ToLower(username)
	s.mu.Lock()
	_, exists := s.items[key]
	if !exists {
		s.items[key] = Status{Username: username}
	}
	s.mu.Unlock()
	if !exists {
		s.save()
	}
	return s.Refresh(ctx, username)
}
func (s *Service) Refresh(ctx context.Context, username string) (Status, error) {
	username = strings.TrimSpace(username)
	key := strings.ToLower(username)
	s.mu.RLock()
	cached := s.items[key]
	s.mu.RUnlock()

	st, err := stripchat.CheckWithModelID(ctx, s.client, username, cached.ModelID)
	result := cached
	result.Username = username
	result.CheckedAt = time.Now()
	result.LastError = ""
	if err != nil {
		result.LastError = err.Error()
	} else {
		result.Username = st.Username
		result.ModelID = st.ModelID
		result.Online = st.Online
		result.Public = st.Public
		result.SnapshotURL = st.SnapshotURL
		result.Detail = st.Detail
	}
	recSet := recordingSet(s.currentRecordings())
	key = strings.ToLower(strings.TrimSpace(result.Username))
	s.mu.Lock()
	if s.hasRecStream {
		recSet = s.recSet
	}
	if prev, ok := s.items[key]; ok {
		result.AutoRecord = prev.AutoRecord
	}
	_, result.Recording = recSet[key]
	prev, existed := s.items[key]
	s.items[key] = result
	s.notifySubscribersLocked(recSet)
	s.mu.Unlock()
	if !existed || prev.Username != result.Username || prev.ModelID != result.ModelID {
		s.save()
	}
	if err == nil {
		s.reconcileAutoRecord(ctx, result)
	}
	return result, err
}

var ErrMonitorNotFound = errors.New("未找到该监控主播")

func (s *Service) SetAutoRecord(ctx context.Context, username string, enabled bool) (Status, error) {
	key := strings.ToLower(strings.TrimSpace(username))
	if key == "" {
		return Status{}, errors.New("username 不能为空")
	}

	recSet := recordingSet(s.currentRecordings())
	s.mu.Lock()
	if s.hasRecStream {
		recSet = s.recSet
	}
	item, exists := s.items[key]
	if !exists {
		s.mu.Unlock()
		return Status{}, ErrMonitorNotFound
	}
	changed := item.AutoRecord != enabled
	item.AutoRecord = enabled
	_, item.Recording = recSet[key]
	s.items[key] = item
	if changed {
		s.notifySubscribersLocked(recSet)
	}
	s.mu.Unlock()

	if changed {
		s.save()
	}
	if enabled && item.Public {
		go s.reconcileAutoRecord(ctx, item)
	}
	return item, nil
}

func (s *Service) reconcileAutoRecord(ctx context.Context, st Status) {
	if !st.AutoRecord || s.recordings == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(st.Username))
	if st.Public {
		for _, r := range s.currentRecordings() {
			if strings.EqualFold(r.ModelName, key) && (r.Status == "recording" || r.Status == "remuxing") {
				return
			}
		}
		if _, _, err := s.StartRecording(ctx, st.Username); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("自动录制启动失败 (%s): %v", st.Username, err)
		}
		return
	}

	for _, r := range s.currentRecordings() {
		if strings.EqualFold(r.ModelName, key) && r.Status == "recording" {
			s.recordings.StopAsync(st.Username)
			log.Printf("主播已下线或离开公开房，已自动停止并封装录制 (%s)", st.Username)
			return
		}
	}
}

func (s *Service) StartRecording(ctx context.Context, username string) (service.RecordingStatus, bool, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return service.RecordingStatus{}, false, errors.New("username 不能为空")
	}
	if s.recordings == nil {
		return service.RecordingStatus{}, false, errors.New("录制服务未初始化")
	}

	for _, r := range s.currentRecordings() {
		if strings.EqualFold(r.ModelName, username) {
			return r, true, nil
		}
	}

	key := strings.ToLower(username)
	s.mu.RLock()
	cached, ok := s.items[key]
	s.mu.RUnlock()

	modelName := username
	if ok && strings.TrimSpace(cached.Username) != "" {
		modelName = cached.Username
	}
	modelID := cached.ModelID
	if modelID <= 0 {
		st, err := s.Refresh(ctx, modelName)
		if err != nil {
			return service.RecordingStatus{}, false, fmt.Errorf("获取主播 ID 失败: %w", err)
		}
		if st.ModelID <= 0 {
			return service.RecordingStatus{}, false, fmt.Errorf("未获取到主播 %q 的 ID", modelName)
		}
		modelID = st.ModelID
		if strings.TrimSpace(st.Username) != "" {
			modelName = st.Username
		}
	}

	masterURL := fmt.Sprintf("https://edge-hls.doppiocdn.net/hls/%d/master/%d_auto.m3u8?playlistType=lowLatency", modelID, modelID)
	rawMaster, err := httpclient.FetchBytes(ctx, s.client, masterURL)
	if err != nil {
		return service.RecordingStatus{}, false, fmt.Errorf("获取直播流列表失败: %w", err)
	}
	variant, err := hls.ParseMasterPlaylist(string(rawMaster), masterURL, s.recordings.Keys())
	if err != nil {
		return service.RecordingStatus{}, false, fmt.Errorf("解析直播流列表失败: %w", err)
	}
	return s.recordings.Start(ctx, service.StartRecordingRequest{
		ModelName:   modelName,
		Resolution:  variant.Resolution,
		PlaylistURL: variant.URL,
	})
}
func (s *Service) List() []Status {
	recSet := recordingSet(s.currentRecordings())
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshotLocked(recSet)
}
func (s *Service) Remove(username string) {
	s.remove(username, false)
}

func (s *Service) RemoveAsync(username string) {
	s.remove(username, true)
}

func (s *Service) remove(username string, async bool) {
	name := strings.TrimSpace(username)
	key := strings.ToLower(name)
	if key == "" {
		return
	}
	recSet := recordingSet(s.currentRecordings())
	s.mu.Lock()
	if s.hasRecStream {
		recSet = s.recSet
	}
	_, existed := s.items[key]
	delete(s.items, key)
	s.notifySubscribersLocked(recSet)
	s.mu.Unlock()
	if existed {
		s.save()
	}
	if s.recordings != nil {
		if async {
			s.recordings.StopAsync(name)
		} else {
			// 停止该主播的活跃录制任务，RecordingService.Stop 会等待关闭文件并完成 MP4 封装
			s.recordings.Stop(name)
		}
	}
}

func (s *Service) Subscribe() (<-chan []Status, func()) {
	ch := make(chan []Status, 4)
	recSet := recordingSet(s.currentRecordings())
	s.mu.Lock()
	s.subscribers[ch] = struct{}{}
	initial := s.snapshotLocked(recSet)
	ch <- initial
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		if _, ok := s.subscribers[ch]; ok {
			delete(s.subscribers, ch)
			close(ch)
		}
		s.mu.Unlock()
	}
}

func (s *Service) watchRecordings(ctx context.Context) {
	ch, unsubscribe := s.recordings.Subscribe()
	defer unsubscribe()
	previousStatuses := make(map[string]string)
	for {
		select {
		case <-ctx.Done():
			return
		case recs, ok := <-ch:
			if !ok {
				return
			}
			currentStatuses := make(map[string]string, len(recs))
			var refreshNames []string
			for _, rec := range recs {
				key := strings.ToLower(strings.TrimSpace(rec.ModelName))
				currentStatuses[key] = rec.Status
				if key != "" && rec.Status == "remuxing" && previousStatuses[key] == "recording" {
					if name, ok := s.monitoredUsername(key); ok {
						refreshNames = append(refreshNames, name)
					}
				}
			}
			previousStatuses = currentStatuses
			s.syncRecordings(recs)
			for _, name := range refreshNames {
				go s.refreshAfterRecordingStop(ctx, name)
			}
		}
	}
}

func (s *Service) monitoredUsername(key string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	item, ok := s.items[key]
	return item.Username, ok
}

func (s *Service) refreshAfterRecordingStop(ctx context.Context, username string) {
	if _, err := s.Refresh(ctx, username); err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("录制停止后刷新主播状态失败 (%s): %v", username, err)
	}
}

func (s *Service) syncRecordings(recs []service.RecordingStatus) {
	nextSet := recordingSet(recs)
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for key, item := range s.items {
		_, isRec := nextSet[key]
		if item.Recording != isRec {
			item.Recording = isRec
			s.items[key] = item
			changed = true
		}
	}
	s.hasRecStream = true
	s.recSet = nextSet
	if changed {
		s.notifySubscribersLocked(nextSet)
	}
}

func (s *Service) currentRecordings() []service.RecordingStatus {
	if s.recordings == nil {
		return nil
	}
	return s.recordings.List()
}

func recordingSet(list []service.RecordingStatus) map[string]struct{} {
	set := make(map[string]struct{}, len(list))
	for _, r := range list {
		if r.Status == "recording" {
			set[strings.ToLower(strings.TrimSpace(r.ModelName))] = struct{}{}
		}
	}
	return set
}

const refreshConcurrency = 4

func (s *Service) refreshAll(ctx context.Context) {
	s.mu.RLock()
	names := make([]string, 0, len(s.items))
	for _, item := range s.items {
		names = append(names, item.Username)
	}
	s.mu.RUnlock()
	if len(names) == 0 {
		return
	}

	workers := refreshConcurrency
	if len(names) < workers {
		workers = len(names)
	}

	jobs := make(chan string, len(names))
	for _, name := range names {
		jobs <- name
	}
	close(jobs)

	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for name := range jobs {
				if ctx.Err() != nil {
					return
				}
				_, _ = s.Refresh(ctx, name)
			}
		}()
	}
	wg.Wait()
}

func (s *Service) snapshotLocked(recSet map[string]struct{}) []Status {
	out := make([]Status, 0, len(s.items))
	for key, item := range s.items {
		_, item.Recording = recSet[key]
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Username) < strings.ToLower(out[j].Username)
	})
	return out
}

func (s *Service) notifySubscribersLocked(recSet map[string]struct{}) {
	if len(s.subscribers) == 0 {
		return
	}
	list := s.snapshotLocked(recSet)
	for ch := range s.subscribers {
		select {
		case ch <- list:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- list:
			default:
			}
		}
	}
}

func (s *Service) load() error {
	data, err := os.ReadFile(s.storePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("读取监控列表失败 (%s): %w", s.storePath, err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	var items []persistedMonitorItem
	if trimmed[0] == '[' {
		var names []string
		if err := json.Unmarshal(trimmed, &names); err != nil {
			return fmt.Errorf("解析监控列表 JSON 失败 (%s): %w", s.storePath, err)
		}
		for _, n := range names {
			items = append(items, persistedMonitorItem{Username: n})
		}
	} else {
		var file persistedMonitors
		if err := json.Unmarshal(trimmed, &file); err != nil {
			return fmt.Errorf("解析监控列表 JSON 失败 (%s): %w", s.storePath, err)
		}
		items = append(items, file.Items...)
		for _, n := range file.Monitors {
			items = append(items, persistedMonitorItem{Username: n})
		}
	}
	recSet := recordingSet(s.currentRecordings())
	s.mu.Lock()
	for _, entry := range items {
		name := strings.TrimSpace(entry.Username)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		_, isRec := recSet[key]
		if prev, exists := s.items[key]; exists && prev.ModelID > 0 && entry.ModelID == 0 {
			entry.ModelID = prev.ModelID
		}
		s.items[key] = Status{
			Username:   name,
			ModelID:    entry.ModelID,
			AutoRecord: entry.AutoRecord,
			Recording:  isRec,
		}
	}
	s.mu.Unlock()
	return nil
}

func (s *Service) save() {
	if s.storePath == "" {
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	s.mu.RLock()
	items := make([]persistedMonitorItem, 0, len(s.items))
	for _, item := range s.items {
		items = append(items, persistedMonitorItem{
			Username:   item.Username,
			ModelID:    item.ModelID,
			AutoRecord: item.AutoRecord,
		})
	}
	s.mu.RUnlock()

	sort.Slice(items, func(i, j int) bool {
		return strings.ToLower(items[i].Username) < strings.ToLower(items[j].Username)
	})

	payload, err := json.MarshalIndent(persistedMonitors{Items: items}, "", "  ")
	if err != nil {
		log.Printf("序列化监控列表失败: %v", err)
		return
	}
	payload = append(payload, '\n')

	dir := filepath.Dir(s.storePath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Printf("创建监控目录失败 (%s): %v", dir, err)
			return
		}
	}
	tmp, err := os.CreateTemp(dir, ".monitors-*.tmp")
	if err != nil {
		log.Printf("创建临时监控文件失败: %v", err)
		return
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		log.Printf("写入临时监控文件失败: %v", err)
		return
	}
	if err := tmp.Close(); err != nil {
		log.Printf("关闭临时监控文件失败: %v", err)
		return
	}
	if err := os.Rename(tmpPath, s.storePath); err != nil {
		log.Printf("替换监控文件失败 (%s): %v", s.storePath, err)
		return
	}
	cleanup = false
}
