package appdata

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const directoryName = "st-monitor"

// RelativeDirectory creates the command-line app data directory relative to the
// process working directory.
func RelativeDirectory() (string, error) {
	directory := "data"
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", fmt.Errorf("创建相对应用数据目录失败: %w", err)
	}
	return directory, nil
}

// Directory returns the desktop app data directory under the user config root.
func Directory() (string, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("获取用户配置目录失败: %w", err)
	}
	directory := filepath.Join(configDir, directoryName)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", fmt.Errorf("创建应用数据目录失败: %w", err)
	}
	return directory, nil
}

// MigrateFile copies a legacy file into the app data directory without replacing
// a file that has already been migrated or created there.
func MigrateFile(source, target string) error {
	sourcePath, err := filepath.Abs(source)
	if err != nil {
		return fmt.Errorf("解析旧文件路径失败: %w", err)
	}
	targetPath, err := filepath.Abs(target)
	if err != nil {
		return fmt.Errorf("解析目标文件路径失败: %w", err)
	}
	if sourcePath == targetPath {
		return nil
	}
	if _, err := os.Lstat(targetPath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("检查目标文件失败 (%s): %w", targetPath, err)
	}

	data, err := os.ReadFile(sourcePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取旧文件失败 (%s): %w", sourcePath, err)
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o700); err != nil {
		return fmt.Errorf("创建迁移目标目录失败: %w", err)
	}
	temp, err := os.CreateTemp(filepath.Dir(targetPath), ".migration-*.tmp")
	if err != nil {
		return fmt.Errorf("创建迁移临时文件失败: %w", err)
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return fmt.Errorf("设置迁移文件权限失败: %w", err)
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return fmt.Errorf("写入迁移文件失败: %w", err)
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return fmt.Errorf("刷新迁移文件失败: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("关闭迁移文件失败: %w", err)
	}
	if err := os.Link(tempPath, targetPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil
		}
		return fmt.Errorf("迁移文件失败 (%s): %w", targetPath, err)
	}
	return nil
}
