package stripchat

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type modelIDLookup struct {
	done  chan struct{}
	entry modelCacheEntry
	err   error
}

type modelCacheEntry struct {
	ID         int64  `json:"id"`
	PreviewURL string `json:"previewUrl,omitempty"`
}

type modelIDCache struct {
	mu      sync.Mutex
	path    string
	loaded  bool
	entries map[string]modelCacheEntry
	lookups map[string]*modelIDLookup
}

func newModelIDCache(path string) *modelIDCache {
	return &modelIDCache{
		path:    path,
		entries: make(map[string]modelCacheEntry),
		lookups: make(map[string]*modelIDLookup),
	}
}

var (
	defaultIDCacheOnce sync.Once
	defaultIDCache     *modelIDCache
	defaultIDCacheErr  error
)

func persistentIDCache() (*modelIDCache, error) {
	defaultIDCacheOnce.Do(func() {
		cachePath, err := persistentIDCachePath()
		if err != nil {
			defaultIDCacheErr = err
			return
		}
		defaultIDCache = newModelIDCache(cachePath)
	})
	return defaultIDCache, defaultIDCacheErr
}

func (c *modelIDCache) getOrFetch(ctx context.Context, username string, fetchID func() (int64, error), fetchPreview func(int64) (string, error)) (modelCacheEntry, error) {
	key := strings.ToLower(strings.TrimSpace(username))
	c.mu.Lock()
	c.loadLocked()
	entry := c.entries[key]
	if entry.ID > 0 && entry.PreviewURL != "" {
		c.mu.Unlock()
		return entry, nil
	}
	if lookup, ok := c.lookups[key]; ok {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return modelCacheEntry{}, ctx.Err()
		case <-lookup.done:
			return lookup.entry, lookup.err
		}
	}

	lookup := &modelIDLookup{done: make(chan struct{})}
	c.lookups[key] = lookup
	c.mu.Unlock()

	if entry.ID <= 0 {
		entry.ID, lookup.err = fetchID()
		if lookup.err == nil && entry.ID > 0 {
			c.mu.Lock()
			c.entries[key] = entry
			c.saveLocked()
			c.mu.Unlock()
		}
	}
	if lookup.err == nil && entry.ID > 0 && entry.PreviewURL == "" {
		entry.PreviewURL, lookup.err = fetchPreview(entry.ID)
		if lookup.err != nil {
			log.Printf("获取主播头像失败 (%s, ID %d): %v", username, entry.ID, lookup.err)
			lookup.err = nil
		} else if entry.PreviewURL != "" {
			c.mu.Lock()
			c.entries[key] = entry
			c.saveLocked()
			c.mu.Unlock()
		}
	}
	c.mu.Lock()
	lookup.entry = entry
	delete(c.lookups, key)
	close(lookup.done)
	c.mu.Unlock()
	return lookup.entry, lookup.err
}

func (c *modelIDCache) previewURL(username string, modelID int64) string {
	key := strings.ToLower(strings.TrimSpace(username))
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	entry := c.entries[key]
	if entry.ID != modelID {
		return ""
	}
	return entry.PreviewURL
}

func (c *modelIDCache) loadLocked() {
	if c.loaded {
		return
	}
	c.loaded = true
	if c.path == "" {
		return
	}
	data, err := os.ReadFile(c.path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("读取主播 ID 缓存失败 (%s): %v", c.path, err)
		}
		return
	}
	var entries map[string]modelCacheEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		log.Printf("解析主播 ID 缓存失败 (%s): %v", c.path, err)
		return
	}
	for username, entry := range entries {
		key := strings.ToLower(strings.TrimSpace(username))
		if key != "" && entry.ID > 0 {
			c.entries[key] = entry
		}
	}
}

func (c *modelIDCache) saveLocked() {
	if c.path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		log.Printf("创建主播 ID 缓存目录失败 (%s): %v", c.path, err)
		return
	}
	data, err := json.MarshalIndent(c.entries, "", "  ")
	if err != nil {
		log.Printf("序列化主播 ID 缓存失败: %v", err)
		return
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(c.path), ".stripchat-ids-*.tmp")
	if err != nil {
		log.Printf("创建临时主播缓存文件失败: %v", err)
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		log.Printf("写入主播缓存失败 (%s): %v", tmpPath, err)
		return
	}
	if err := tmp.Close(); err != nil {
		log.Printf("关闭主播缓存文件失败 (%s): %v", tmpPath, err)
		return
	}
	if err := os.Rename(tmpPath, c.path); err != nil {
		log.Printf("替换主播缓存失败 (%s): %v", c.path, err)
	}
}
