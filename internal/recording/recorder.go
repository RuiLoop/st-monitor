package recording

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"st-monitor/internal/hls"
	"st-monitor/internal/httpclient"
)

const maxSegmentRetries = 2

type Recorder struct {
	client      *http.Client
	outFile     *os.File
	mu          sync.Mutex
	seen        map[uint32]struct{}
	retries     map[uint32]int
	initWritten bool
	totalBytes  int64
	segCount    int
}

func NewRecorder(client *http.Client, outPath string) (*Recorder, error) {
	if dir := filepath.Dir(outPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("创建输出目录失败: %w", err)
		}
	}
	f, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, fmt.Errorf("打开输出文件失败 (%s): %w", outPath, err)
	}
	return &Recorder{
		client:  client,
		outFile: f,
		seen:    make(map[uint32]struct{}),
		retries: make(map[uint32]int),
	}, nil
}

func (r *Recorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.outFile == nil {
		return nil
	}
	err := r.outFile.Close()
	r.outFile = nil
	return err
}

func (r *Recorder) Stats() (segCount int, totalBytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.segCount, r.totalBytes
}

func (r *Recorder) ensureInit(ctx context.Context, initURL string) error {
	if initURL == "" {
		return nil
	}
	r.mu.Lock()
	if r.initWritten {
		r.mu.Unlock()
		return nil
	}
	r.mu.Unlock()

	data, err := httpclient.FetchBytes(ctx, r.client, initURL)
	if err != nil {
		return fmt.Errorf("下载 INIT 失败: %w", err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.initWritten {
		return nil
	}
	if r.outFile == nil {
		return errors.New("输出文件已关闭")
	}
	n, err := r.outFile.Write(data)
	if err != nil {
		return fmt.Errorf("写入 INIT 失败: %w", err)
	}
	r.initWritten = true
	r.totalBytes += int64(n)
	return nil
}

func isExpiredHTTPStatus(err error) bool {
	var statusErr *httpclient.HTTPStatusError
	if errors.As(err, &statusErr) {
		return statusErr.StatusCode == http.StatusNotFound || statusErr.StatusCode == http.StatusGone
	}
	return false
}

func (r *Recorder) recordSegments(ctx context.Context, segments []hls.HlsSegment) (int, error) {
	r.mu.Lock()
	var pending []hls.HlsSegment
	for _, seg := range segments {
		if _, exists := r.seen[seg.Sequence]; !exists {
			pending = append(pending, seg)
		}
	}
	r.mu.Unlock()

	sort.Slice(pending, func(i, j int) bool {
		return pending[i].Sequence < pending[j].Sequence
	})

	writtenCount := 0
	var lastErr error
	for _, seg := range pending {
		if ctx.Err() != nil {
			return writtenCount, ctx.Err()
		}

		r.mu.Lock()
		if _, exists := r.seen[seg.Sequence]; exists {
			r.mu.Unlock()
			continue
		}
		r.mu.Unlock()

		data, err := httpclient.FetchBytes(ctx, r.client, seg.URL)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return writtenCount, err
			}
			lastErr = fmt.Errorf("下载分片 #%d 失败: %w", seg.Sequence, err)
			r.mu.Lock()
			r.retries[seg.Sequence]++
			if r.retries[seg.Sequence] >= maxSegmentRetries {
				r.seen[seg.Sequence] = struct{}{}
				delete(r.retries, seg.Sequence)
				if isExpiredHTTPStatus(err) {
					log.Printf("分片 #%d 重试后仍不存在，已跳过: %v", seg.Sequence, err)
				} else {
					log.Printf("分片 #%d 连续失败 %d 次，已跳过: %v", seg.Sequence, maxSegmentRetries, err)
				}
			}
			r.mu.Unlock()
			continue
		}

		r.mu.Lock()
		if r.outFile == nil {
			r.mu.Unlock()
			return writtenCount, errors.New("输出文件已关闭")
		}
		if _, exists := r.seen[seg.Sequence]; !exists {
			n, writeErr := r.outFile.Write(data)
			if writeErr != nil {
				r.mu.Unlock()
				return writtenCount, fmt.Errorf("写入分片 #%d 失败: %w", seg.Sequence, writeErr)
			}
			r.seen[seg.Sequence] = struct{}{}
			delete(r.retries, seg.Sequence)
			r.totalBytes += int64(n)
			r.segCount++
			writtenCount++
		}
		r.mu.Unlock()
	}

	if lastErr != nil {
		return writtenCount, lastErr
	}
	return writtenCount, nil
}

func (r *Recorder) PollOnce(ctx context.Context, playlistURL string, keys map[string]string) error {
	rawBytes, err := httpclient.FetchBytes(ctx, r.client, playlistURL)
	if err != nil {
		return err
	}
	urlPrefix := hls.GetURLPrefix(playlistURL)
	segments, initURL, err := hls.ParsePlaylist(string(rawBytes), urlPrefix, keys)
	if err != nil {
		return fmt.Errorf("解析 m3u8 失败: %w", err)
	}
	if err := r.ensureInit(ctx, initURL); err != nil {
		return err
	}
	_, err = r.recordSegments(ctx, segments)
	return err
}
