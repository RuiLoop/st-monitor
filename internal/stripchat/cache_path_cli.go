//go:build !desktop

package stripchat

import (
	"path/filepath"

	"st-monitor/internal/appdata"
)

func persistentIDCachePath() (string, error) {
	dataDir, err := appdata.RelativeDirectory()
	if err != nil {
		return "", err
	}
	cachePath := filepath.Join(dataDir, "model-cache.json")
	if err := appdata.MigrateFile("model-cache.json", cachePath); err != nil {
		return "", err
	}
	return cachePath, nil
}
