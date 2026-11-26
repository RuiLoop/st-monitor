package hls

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// 用于从加密 URL 中提取加密字符串和序号的正则表达式。
var segmentRegex = regexp.MustCompile(`_([^_]+)_(\d+(?:_part\d+)?)\.mp4(?:[?#].*)?`)

// HlsSegment 表示 HLS 分片信息。
type HlsSegment struct {
	URL          string  // 分片的完整 URL（已解密）
	Sequence     uint32  // 分片序号（用于去重）
	DurationSecs float64 // EXTINF 声明的媒体时长（秒）
}

// ParsePlaylist 解析 HLS m3u8 播放列表，返回分片列表和 fMP4 初始化段 URL。
func ParsePlaylist(
	playlist string,
	urlPrefix string,
	mouflonKeys map[string]string,
) ([]HlsSegment, string, error) {
	var segments []HlsSegment
	var mp4HeaderURL string
	var currentKey string
	var hasCurrentKey bool
	var durationSecs float64

	lines := strings.Split(playlist, "\n")

	for i, rawLine := range lines {
		line := strings.TrimRight(rawLine, "\r")

		if after, ok := strings.CutPrefix(line, "#EXTINF:"); ok {
			durStr := strings.SplitN(after, ",", 2)[0]
			if parsed, err := strconv.ParseFloat(strings.TrimSpace(durStr), 64); err == nil &&
				!math.IsNaN(parsed) && !math.IsInf(parsed, 0) && parsed > 0 {
				durationSecs = parsed
			} else {
				durationSecs = 0
			}
		}

		// 解析 Mouflon 加密标签，获取当前 pkey 对应的解密密钥
		if strings.Contains(line, "#EXT-X-MOUFLON:PSCH") {
			parts := strings.Split(line, ":")
			if len(parts) >= 4 {
				pkey := strings.TrimSpace(parts[3])
				if key, exists := mouflonKeys[pkey]; exists && key != "" {
					currentKey = key
					hasCurrentKey = true
				} else {
					currentKey = ""
					hasCurrentKey = false
				}
			}
		}

		// 解析 fMP4 初始化段 URL（EXT-X-MAP）
		if strings.Contains(line, "EXT-X-MAP:URI") {
			if start := strings.IndexByte(line, '"'); start != -1 {
				rest := line[start+1:]
				if end := strings.IndexByte(rest, '"'); end != -1 {
					headerPath := rest[:end]
					if strings.HasPrefix(headerPath, "http") {
						mp4HeaderURL = headerPath
					} else {
						mp4HeaderURL = fmt.Sprintf("%s/%s", urlPrefix, headerPath)
					}
				}
			}
		}

		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		// 检查前一行是否为 Mouflon URI 标签（加密分片的实际 URL 在标签中）
		var mouflonURILine string
		var hasMouflonURI bool
		if i > 0 {
			prevLine := strings.TrimRight(lines[i-1], "\r")
			if strings.HasPrefix(prevLine, "#EXT-X-MOUFLON:URI:") {
				mouflonURILine = prevLine
				hasMouflonURI = true
			}
		}

		var finalURL string
		if hasMouflonURI {
			rawURL := strings.TrimSpace(strings.TrimPrefix(mouflonURILine, "#EXT-X-MOUFLON:URI:"))
			var encodedURL string
			switch {
			case strings.HasPrefix(rawURL, "https://"):
				encodedURL = rawURL
			case strings.HasPrefix(rawURL, "//"):
				encodedURL = "https:" + rawURL
			default:
				encodedURL = "https://" + rawURL
			}

			// 若有解密密钥则解密 URL，否则直接使用
			if hasCurrentKey {
				if decrypted, err := decryptSegmentURL(encodedURL, currentKey); err == nil {
					finalURL = decrypted
				} else {
					finalURL = encodedURL
				}
			} else {
				finalURL = encodedURL
			}
		} else if strings.HasPrefix(line, "http") {
			finalURL = line
		} else {
			finalURL = fmt.Sprintf("%s/%s", urlPrefix, line)
		}

		seq, ok := extractSequence(finalURL)
		if !ok {
			seq = uint32(len(segments))
		}

		segments = append(segments, HlsSegment{
			URL:          finalURL,
			Sequence:     seq,
			DurationSecs: durationSecs,
		})
		durationSecs = 0
	}

	return segments, mp4HeaderURL, nil
}

// GetURLPrefix 从完整 URL 中提取 URL 前缀（去掉最后一个路径段）。
func GetURLPrefix(rawURL string) string {
	if idx := strings.IndexAny(rawURL, "?#"); idx != -1 {
		rawURL = rawURL[:idx]
	}
	parts := strings.Split(rawURL, "/")
	if len(parts) > 1 {
		return strings.Join(parts[:len(parts)-1], "/")
	}
	return rawURL
}

// decryptSegmentURL 使用 SHA-256 密钥对 Mouflon 加密的分片 URL 进行 XOR 解密。
func decryptSegmentURL(encodedURL, key string) (string, error) {
	matches := segmentRegex.FindStringSubmatch(encodedURL)
	if len(matches) < 2 {
		return "", errors.New("cannot parse encrypted URL")
	}
	encryptedStr := matches[1]

	// 反转字符串并补齐 Base64 填充
	runes := []rune(encryptedStr)
	for l, r := 0, len(runes)-1; l < r; l, r = l+1, r-1 {
		runes[l], runes[r] = runes[r], runes[l]
	}
	reversed := string(runes)
	for len(reversed)%4 != 0 {
		reversed += "="
	}

	encryptedBytes, err := base64.StdEncoding.DecodeString(reversed)
	if err != nil {
		return "", fmt.Errorf("base64 decode error: %w", err)
	}

	// 使用 SHA-256(key) 作为 XOR 密钥流
	sum := sha256.Sum256([]byte(key))
	decrypted := make([]byte, len(encryptedBytes))
	for i, b := range encryptedBytes {
		decrypted[i] = b ^ sum[i%len(sum)]
	}

	decryptedStr := strings.ToValidUTF8(string(decrypted), "\uFFFD")
	return strings.Replace(encodedURL, encryptedStr, decryptedStr, 1), nil
}

// extractSequence 从分片 URL 的文件名中提取序号。
func extractSequence(rawURL string) (uint32, bool) {
	cleanURL := rawURL
	if idx := strings.IndexAny(cleanURL, "?#"); idx != -1 {
		cleanURL = cleanURL[:idx]
	}
	lastSlash := strings.LastIndexByte(cleanURL, '/')
	filename := cleanURL
	if lastSlash != -1 {
		filename = cleanURL[lastSlash+1:]
	}
	parts := strings.Split(filename, "_")
	if len(parts) == 0 {
		return 0, false
	}
	last := parts[len(parts)-1]
	numStr := strings.SplitN(last, ".", 2)[0]
	val, err := strconv.ParseUint(numStr, 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(val), true
}

const preferredMouflonPKey = "NTK9aqcLmNFMWrpQ"

// MasterVariant 表示从 master m3u8 中选出的子播放列表流。
type MasterVariant struct {
	Name       string
	Resolution string
	URL        string
	PSCH       string
	PKey       string
}

type mouflonPSCH struct {
	psch string
	pkey string
}

// ParseMasterPlaylist 解析 master m3u8，优先选择 NAME="720p"（其次 NAME="source"），并拼接 psch 与 pkey 参数。
func ParseMasterPlaylist(master string, masterURL string, mouflonKeys map[string]string) (MasterVariant, error) {
	lines := strings.Split(master, "\n")
	var pschEntries []mouflonPSCH
	var variants []MasterVariant

	var pendingAttrs map[string]string
	for _, rawLine := range lines {
		line := strings.TrimSpace(strings.TrimRight(rawLine, "\r"))
		if line == "" {
			continue
		}
		if after, ok := strings.CutPrefix(line, "#EXT-X-MOUFLON:PSCH:"); ok {
			parts := strings.SplitN(after, ":", 2)
			if len(parts) == 2 {
				psch := strings.TrimSpace(parts[0])
				pkey := strings.TrimSpace(parts[1])
				if psch != "" && pkey != "" {
					pschEntries = append(pschEntries, mouflonPSCH{psch: psch, pkey: pkey})
				}
			}
			continue
		}
		if after, ok := strings.CutPrefix(line, "#EXT-X-STREAM-INF:"); ok {
			pendingAttrs = parseStreamInfAttrs(after)
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		if pendingAttrs == nil {
			continue
		}
		streamURL := resolveVariantURL(masterURL, line)
		variants = append(variants, MasterVariant{
			Name:       pendingAttrs["NAME"],
			Resolution: pendingAttrs["RESOLUTION"],
			URL:        streamURL,
		})
		pendingAttrs = nil
	}

	if len(variants) == 0 {
		return MasterVariant{}, errors.New("master m3u8 中未找到可用流")
	}

	chosen := selectPreferredVariant(variants)
	if chosen.Resolution == "" {
		if chosen.Name != "" {
			chosen.Resolution = chosen.Name
		} else {
			chosen.Resolution = "unknown"
		}
	}

	psch, pkey := pickMouflonPSCH(pschEntries, mouflonKeys)
	if psch != "" && pkey != "" {
		chosen.PSCH = psch
		chosen.PKey = pkey
		chosen.URL = appendMouflonParams(chosen.URL, psch, pkey)
	}
	return chosen, nil
}

func selectPreferredVariant(variants []MasterVariant) MasterVariant {
	for _, v := range variants {
		if strings.EqualFold(v.Name, "720p") {
			return v
		}
		if strings.EqualFold(v.Name, "720p60") {
			return v
		}
		if strings.EqualFold(v.Name, "960p") {
			return v
		}
		if strings.EqualFold(v.Name, "960p60") {
			return v
		}
	}
	for _, v := range variants {
		if strings.EqualFold(v.Name, "source") {
			return v
		}
	}
	return variants[0]
}

func pickMouflonPSCH(entries []mouflonPSCH, mouflonKeys map[string]string) (string, string) {
	if len(entries) == 0 {
		return "", ""
	}
	for _, e := range entries {
		if e.pkey == preferredMouflonPKey && (len(mouflonKeys) == 0 || mouflonKeys[e.pkey] != "") {
			return e.psch, e.pkey
		}
	}
	if len(mouflonKeys) > 0 {
		for _, e := range entries {
			if mouflonKeys[e.pkey] != "" {
				return e.psch, e.pkey
			}
		}
	}
	for _, e := range entries {
		if e.pkey == preferredMouflonPKey {
			return e.psch, e.pkey
		}
	}
	return entries[0].psch, entries[0].pkey
}

func parseStreamInfAttrs(raw string) map[string]string {
	attrs := make(map[string]string)
	var parts []string
	var cur strings.Builder
	inQuotes := false
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if ch == '"' {
			inQuotes = !inQuotes
			cur.WriteByte(ch)
			continue
		}
		if ch == ',' && !inQuotes {
			parts = append(parts, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	for _, part := range parts {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		key := strings.ToUpper(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		val = strings.TrimPrefix(val, `"`)
		val = strings.TrimSuffix(val, `"`)
		attrs[key] = val
	}
	return attrs
}

func resolveVariantURL(masterURL, rawRef string) string {
	if strings.HasPrefix(rawRef, "http://") || strings.HasPrefix(rawRef, "https://") {
		return rawRef
	}
	base, err := url.Parse(masterURL)
	if err != nil {
		return rawRef
	}
	ref, err := url.Parse(rawRef)
	if err != nil {
		return rawRef
	}
	return base.ResolveReference(ref).String()
}

func appendMouflonParams(rawURL, psch, pkey string) string {
	if strings.Contains(rawURL, "pkey=") {
		return rawURL
	}
	sep := "?"
	if strings.Contains(rawURL, "?") {
		sep = "&"
	}
	return rawURL + sep + "psch=" + url.QueryEscape(psch) + "&pkey=" + url.QueryEscape(pkey)
}
