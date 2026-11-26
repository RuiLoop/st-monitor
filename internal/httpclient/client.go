package httpclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"
)

const maxFetchBytes = 64 << 20 // 64 MiB

type HTTPStatusError struct {
	StatusCode int
	URL        string
	Snippet    string
}

func (e *HTTPStatusError) Error() string {
	if e.Snippet != "" {
		return fmt.Sprintf("HTTP 状态码异常 %d (%s): %s", e.StatusCode, e.URL, e.Snippet)
	}
	return fmt.Sprintf("HTTP 状态码异常 %d (%s)", e.StatusCode, e.URL)
}

func New(proxyAddr string, timeout time.Duration) (*http.Client, error) {
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 20,
		IdleConnTimeout:     90 * time.Second,
	}
	if strings.TrimSpace(proxyAddr) != "" {
		parsedProxy, err := url.Parse(strings.TrimSpace(proxyAddr))
		if err != nil {
			return nil, fmt.Errorf("解析代理地址失败 (%s): %w", proxyAddr, err)
		}
		transport.Proxy = http.ProxyURL(parsedProxy)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("初始化 Cookie 容器失败: %w", err)
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		Jar:       jar,
	}, nil
}

func FetchBytes(ctx context.Context, client *http.Client, targetURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求失败 (%s): %w", targetURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, &HTTPStatusError{
			StatusCode: resp.StatusCode,
			URL:        targetURL,
			Snippet:    strings.TrimSpace(string(snippet)),
		}
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取响应失败 (%s): %w", targetURL, err)
	}
	if int64(len(data)) > maxFetchBytes {
		return nil, fmt.Errorf("响应体超过 %d 字节上限 (%s)", maxFetchBytes, targetURL)
	}
	return data, nil
}
