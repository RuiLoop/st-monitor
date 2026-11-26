package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"st-monitor/internal/media"
	"st-monitor/internal/recording"
)

const defaultMaxConsecutiveErrors = 5

type StartRecordingRequest struct {
	PlaylistURL string `json:"playlist_url"`
	ModelName   string `json:"model_name"`
	Resolution  string `json:"resolution"`
	IntervalSec int    `json:"interval_sec,omitempty"`
}

type StopRecordingRequest struct {
	ModelName string `json:"model_name"`
}

type RecordingStatus struct {
	ModelName     string    `json:"model_name"`
	Resolution    string    `json:"resolution"`
	PlaylistURL   string    `json:"playlist_url"`
	FilePath      string    `json:"file_path"`
	OutputMP4Path string    `json:"output_mp4_path,omitempty"`
	Status        string    `json:"status"` // "recording" | "remuxing" | "stopped"
	LastError     string    `json:"last_error,omitempty"`
	ConsecErrors  int       `json:"consec_errors"`
	SegCount      int       `json:"seg_count"`
	TotalBytes    int64     `json:"total_bytes"`
	StartedAt     time.Time `json:"started_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type managedTask struct {
	status   RecordingStatus
	cancel   context.CancelFunc
	recorder *recording.Recorder
	done     chan struct{}
}

func (t *managedTask) snapshot() RecordingStatus {
	segCount, totalBytes := t.recorder.Stats()
	snap := t.status
	snap.SegCount = segCount
	snap.TotalBytes = totalBytes
	return snap
}

type RecordingService struct {
	mu              sync.Mutex
	client          *http.Client
	keys            map[string]string
	outputDir       string
	interval        time.Duration
	maxConsecErrors int
	activeByKey     map[string]*managedTask
	history         []*managedTask
	subscribers     map[chan []RecordingStatus]struct{}
}

func NewRecordingService(client *http.Client, keys map[string]string, outputDir string, interval time.Duration) *RecordingService {
	return &RecordingService{
		client:          client,
		keys:            keys,
		outputDir:       outputDir,
		interval:        interval,
		maxConsecErrors: defaultMaxConsecutiveErrors,
		activeByKey:     make(map[string]*managedTask),
		subscribers:     make(map[chan []RecordingStatus]struct{}),
	}
}

func (s *RecordingService) Keys() map[string]string {
	out := make(map[string]string, len(s.keys))
	for k, v := range s.keys {
		out[k] = v
	}
	return out
}

func (s *RecordingService) Subscribe() (<-chan []RecordingStatus, func()) {
	ch := make(chan []RecordingStatus, 8)
	s.mu.Lock()
	s.subscribers[ch] = struct{}{}
	initial := s.listLocked()
	s.mu.Unlock()

	ch <- initial

	unsubscribe := func() {
		s.mu.Lock()
		if _, ok := s.subscribers[ch]; ok {
			delete(s.subscribers, ch)
			close(ch)
		}
		s.mu.Unlock()
	}
	return ch, unsubscribe
}

func (s *RecordingService) notifySubscribersLocked() {
	if len(s.subscribers) == 0 {
		return
	}
	snap := s.listLocked()
	for ch := range s.subscribers {
		select {
		case ch <- snap:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- snap:
			default:
			}
		}
	}
}

var unsafeNameRe = regexp.MustCompile(`[\\/:*?"<>|\s]+`)

func sanitizeFilePart(s string) string {
	cleaned := unsafeNameRe.ReplaceAllString(strings.TrimSpace(s), "_")
	cleaned = strings.Trim(cleaned, "._-")
	if cleaned == "" {
		return "unknown"
	}
	return cleaned
}

func (s *RecordingService) Start(parentCtx context.Context, req StartRecordingRequest) (RecordingStatus, bool, error) {
	modelName := strings.TrimSpace(req.ModelName)
	playlistURL := strings.TrimSpace(req.PlaylistURL)
	resolution := strings.TrimSpace(req.Resolution)

	if modelName == "" {
		return RecordingStatus{}, false, errors.New("model_name 不能为空")
	}
	if playlistURL == "" {
		return RecordingStatus{}, false, errors.New("playlist_url 不能为空")
	}
	if resolution == "" {
		resolution = "unknown"
	}

	modelKey := strings.ToLower(modelName)
	pollInterval := s.interval
	if req.IntervalSec < 0 {
		return RecordingStatus{}, false, errors.New("轮询间隔不能为负数")
	}
	if req.IntervalSec > 0 {
		if int64(req.IntervalSec) > int64((1<<63-1)/int64(time.Second)) {
			return RecordingStatus{}, false, errors.New("轮询间隔超出支持范围")
		}
		pollInterval = time.Duration(req.IntervalSec) * time.Second
	}
	if pollInterval <= 0 {
		return RecordingStatus{}, false, errors.New("轮询间隔必须大于 0")
	}
	if pollInterval > 24*time.Hour {
		return RecordingStatus{}, false, errors.New("轮询间隔不能超过 24 小时")
	}

	s.mu.Lock()
	if existing, exists := s.activeByKey[modelKey]; exists {
		snap := existing.snapshot()
		s.mu.Unlock()
		return snap, true, nil
	}

	timestamp := time.Now().Format("20060102_150405")
	fileName := fmt.Sprintf("%s_%s_%s.mp4",
		sanitizeFilePart(modelName),
		sanitizeFilePart(resolution),
		timestamp,
	)
	// 录制中的 fMP4 碎片与最终可播放文件隔离，避免转封装时覆盖输入文件。
	filePath := filepath.Join(s.outputDir, ".partial", fileName)

	rec, err := recording.NewRecorder(s.client, filePath)
	if err != nil {
		s.mu.Unlock()
		return RecordingStatus{}, false, err
	}

	taskCtx, cancel := context.WithCancel(parentCtx)
	now := time.Now()
	task := &managedTask{
		status: RecordingStatus{
			ModelName:   modelName,
			Resolution:  resolution,
			PlaylistURL: playlistURL,
			FilePath:    filePath,
			Status:      "recording",
			StartedAt:   now,
			UpdatedAt:   now,
		},
		cancel:   cancel,
		recorder: rec,
		done:     make(chan struct{}),
	}

	s.activeByKey[modelKey] = task
	s.history = append(s.history, task)
	s.notifySubscribersLocked()
	snap := task.snapshot()
	s.mu.Unlock()

	go s.runTaskLoop(taskCtx, modelKey, task, pollInterval)

	return snap, false, nil
}

func (s *RecordingService) runTaskLoop(ctx context.Context, modelKey string, task *managedTask, interval time.Duration) {
	defer close(task.done)

	var stopReason string
	defer func() {
		// 1. 先关闭文件，确保所有分片已刷盘
		_ = task.recorder.Close()

		segCount, totalBytes := task.recorder.Stats()
		s.mu.Lock()
		task.status.SegCount = segCount
		task.status.TotalBytes = totalBytes
		task.status.Status = "remuxing"
		task.status.UpdatedAt = time.Now()
		s.notifySubscribersLocked()
		rawFile := task.status.FilePath
		s.mu.Unlock()

		// 2. 若录入了分片，执行 ToMP4 转换；无分片则直接清理空文件
		var remuxedPath string
		var remuxErr error
		if segCount > 0 {
			remuxCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			remuxedPath, remuxErr = media.ToMP4(remuxCtx, rawFile, s.outputDir)
			cancel()
		} else {
			_ = media.RemoveIfExists(rawFile)
		}

		// 3. 更新最终状态并从活跃列表移除
		s.mu.Lock()
		if cur, ok := s.activeByKey[modelKey]; ok && cur == task {
			delete(s.activeByKey, modelKey)
		}
		for idx, item := range s.history {
			if item == task {
				s.history = append(s.history[:idx], s.history[idx+1:]...)
				break
			}
		}
		task.status.OutputMP4Path = remuxedPath
		task.status.Status = "stopped"
		task.status.UpdatedAt = time.Now()
		if remuxErr != nil {
			task.status.LastError = fmt.Sprintf("转换失败: %v", remuxErr)
		} else if stopReason != "" && task.status.LastError == "" {
			task.status.LastError = stopReason
		}
		s.notifySubscribersLocked()
		s.mu.Unlock()
	}()

	execPoll := func() bool {
		prevSegs, prevBytes := task.recorder.Stats()
		err := task.recorder.PollOnce(ctx, task.status.PlaylistURL, s.keys)
		segCount, totalBytes := task.recorder.Stats()

		s.mu.Lock()
		defer s.mu.Unlock()

		if errors.Is(err, context.Canceled) {
			return false
		}

		prevErr := task.status.LastError
		task.status.SegCount = segCount
		task.status.TotalBytes = totalBytes
		task.status.UpdatedAt = time.Now()

		shouldStop := false
		if err != nil {
			task.status.ConsecErrors++
			task.status.LastError = fmt.Sprintf("(%d/%d) %s", task.status.ConsecErrors, s.maxConsecErrors, err.Error())
			if task.status.ConsecErrors >= s.maxConsecErrors {
				stopReason = fmt.Sprintf("连续报错 %d 次无响应，已自动停止并转换", task.status.ConsecErrors)
				task.status.LastError = stopReason
				shouldStop = true
			}
		} else {
			task.status.ConsecErrors = 0
			task.status.LastError = ""
		}

		if segCount != prevSegs || totalBytes != prevBytes || task.status.LastError != prevErr {
			s.notifySubscribersLocked()
		}

		return shouldStop
	}

	if execPoll() {
		return
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if execPoll() {
				return
			}
		}
	}
}

func (s *RecordingService) Stop(modelName string) (RecordingStatus, bool) {
	modelKey := strings.ToLower(strings.TrimSpace(modelName))
	s.mu.Lock()
	task, exists := s.activeByKey[modelKey]
	s.mu.Unlock()

	if !exists {
		return RecordingStatus{}, false
	}

	task.cancel()
	<-task.done
	return task.snapshot(), true
}

func (s *RecordingService) StopAsync(modelName string) (RecordingStatus, bool) {
	modelKey := strings.ToLower(strings.TrimSpace(modelName))
	s.mu.Lock()
	task, exists := s.activeByKey[modelKey]
	if !exists {
		s.mu.Unlock()
		return RecordingStatus{}, false
	}
	if task.status.Status == "recording" {
		task.status.Status = "remuxing"
		task.status.UpdatedAt = time.Now()
		s.notifySubscribersLocked()
	}
	snap := task.snapshot()
	s.mu.Unlock()

	task.cancel()
	return snap, true
}

func (s *RecordingService) listLocked() []RecordingStatus {
	out := make([]RecordingStatus, 0, len(s.activeByKey))
	for _, t := range s.history {
		if t.status.Status == "recording" || t.status.Status == "remuxing" {
			out = append(out, t.snapshot())
		}
	}
	return out
}

func (s *RecordingService) List() []RecordingStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked()
}

func (s *RecordingService) StopAll() {
	s.mu.Lock()
	tasks := make([]*managedTask, 0, len(s.activeByKey))
	for _, t := range s.activeByKey {
		tasks = append(tasks, t)
	}
	s.mu.Unlock()

	for _, t := range tasks {
		t.cancel()
	}
	for _, t := range tasks {
		<-t.done
	}
}
