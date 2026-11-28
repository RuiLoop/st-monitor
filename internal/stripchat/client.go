package stripchat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type Status struct {
	Username    string
	ModelID     int64
	Online      bool
	Public      bool
	SnapshotURL string
	Detail      string
}

func Check(ctx context.Context, client *http.Client, username string) (Status, error) {
	cache, err := persistentIDCache()
	if err != nil {
		return Status{}, fmt.Errorf("初始化主播 ID 缓存失败: %w", err)
	}
	return checkWithIDCache(ctx, client, username, cache)
}

func checkWithIDCache(ctx context.Context, client *http.Client, username string, cache *modelIDCache) (Status, error) {
	username = strings.TrimSpace(username)
	if err := primeSession(ctx, client, username); err != nil {
		return Status{}, err
	}
	entry, err := cache.getOrFetch(ctx, username, func() (int64, error) {
		var user struct {
			ID int64 `json:"id"`
		}
		if err := getJSON(ctx, client, "https://www.stripchat.com/api/front/users/user-ids/"+url.PathEscape(username), &user); err != nil {
			return 0, fmt.Errorf("查询主播 ID: %w", err)
		}
		if user.ID == 0 {
			return 0, fmt.Errorf("未找到主播 %q", username)
		}
		return user.ID, nil
	}, func(modelID int64) (string, error) {
		var profile struct {
			User struct {
				User struct {
					PreviewURL string `json:"previewUrl"`
				} `json:"user"`
			} `json:"user"`
		}
		endpoint := "https://www.stripchat.com/api/front/v2/models/" + strconv.FormatInt(modelID, 10) + "/cam"
		if err := getJSON(ctx, client, endpoint, &profile); err != nil {
			return "", fmt.Errorf("查询主播头像: %w", err)
		}
		return profile.User.User.PreviewURL, nil
	})
	if err != nil {
		return Status{}, err
	}
	return fetchBroadcastWithCache(ctx, client, username, entry.ID, cache)
}

// CheckWithModelID reuses a cached modelID to skip the user-id lookup when possible,
// falling back to a full Check if cookies need priming or the cached ID fails.
func CheckWithModelID(ctx context.Context, client *http.Client, username string, modelID int64) (Status, error) {
	username = strings.TrimSpace(username)
	if modelID > 0 {
		if st, err := fetchBroadcast(ctx, client, username, modelID); err == nil {
			return st, nil
		}
		if err := primeSession(ctx, client, username); err == nil {
			if st, err := fetchBroadcast(ctx, client, username, modelID); err == nil {
				return st, nil
			}
		}
	}
	return Check(ctx, client, username)
}

func fetchBroadcast(ctx context.Context, client *http.Client, username string, modelID int64) (Status, error) {
	cache, err := persistentIDCache()
	if err != nil {
		return Status{}, fmt.Errorf("初始化主播 ID 缓存失败: %w", err)
	}
	return fetchBroadcastWithCache(ctx, client, username, modelID, cache)
}

func fetchBroadcastWithCache(ctx context.Context, client *http.Client, username string, modelID int64, cache *modelIDCache) (Status, error) {
	var broadcast struct {
		Item struct {
			IsLive            bool   `json:"isLive"`
			Status            string `json:"status"`
			Username          string `json:"username"`
			SnapshotTimestamp int64  `json:"snapshotTimestamp"`
		} `json:"item"`
	}
	if err := getJSON(ctx, client, "https://www.stripchat.com/api/front/v2/broadcasts/"+strconv.FormatInt(modelID, 10), &broadcast); err != nil {
		return Status{}, fmt.Errorf("查询直播状态: %w", err)
	}
	name := username
	if broadcast.Item.Username != "" {
		name = broadcast.Item.Username
	}
	result := Status{Username: name, ModelID: modelID, Online: broadcast.Item.IsLive, Public: broadcast.Item.IsLive && broadcast.Item.Status == "public", Detail: broadcast.Item.Status}
	if broadcast.Item.IsLive && broadcast.Item.SnapshotTimestamp > 0 {
		result.SnapshotURL = fmt.Sprintf("https://img.doppiocdn.media/snapshot/%d/%d", modelID, broadcast.Item.SnapshotTimestamp)
	} else {
		result.SnapshotURL = cache.previewURL(username, modelID)
	}
	return result, nil
}

// primeSession first visits the public profile so cookies issued by Stripchat
// are kept in the client's cookie jar and accompany subsequent API requests.
func primeSession(ctx context.Context, client *http.Client, username string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.stripchat.com/"+url.PathEscape(username), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	req.Header.Set("User-Agent", browserUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("访问主播主页: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("访问主播主页返回 HTTP %d", resp.StatusCode)
	}
	return nil
}
func getJSON(ctx context.Context, client *http.Client, endpoint string, target any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	req.Header.Set("Origin", "https://www.stripchat.com")
	req.Header.Set("Referer", "https://www.stripchat.com/")
	req.Header.Set("User-Agent", browserUserAgent)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusForbidden {
			return fmt.Errorf("Stripchat 拒绝访问（HTTP 403；请检查代理或站点风控）")
		}
		return fmt.Errorf("Stripchat 返回 HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(target)
}

const browserUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
