package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// buildRemuxOutputPath returns the final MP4 location under outDir.
func buildRemuxOutputPath(inputFile, outDir string) string {
	base := strings.TrimSuffix(filepath.Base(inputFile), filepath.Ext(inputFile))
	return filepath.Join(outDir, base+".mp4")
}

// ToMP4 prefers installed external remuxers, then tries a Go-native fragmented MP4 remux.
// The source is removed only after a remux succeeds.
func ToMP4(ctx context.Context, inputFile, outputDir string) (string, error) {
	inputInfo, err := os.Stat(inputFile)
	if err != nil {
		return "", fmt.Errorf("输入文件不存在 (%s): %w", inputFile, err)
	}
	if strings.TrimSpace(outputDir) == "" {
		return "", errors.New("输出目录不能为空")
	}

	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return "", fmt.Errorf("创建输出目录失败 (%s): %w", outputDir, err)
	}

	outputFile := buildRemuxOutputPath(inputFile, outputDir)
	inputAbs, err := filepath.Abs(inputFile)
	if err != nil {
		return "", fmt.Errorf("解析输入路径失败: %w", err)
	}
	outputAbs, err := filepath.Abs(outputFile)
	if err != nil {
		return "", fmt.Errorf("解析输出路径失败: %w", err)
	}
	if inputAbs == outputAbs {
		return "", errors.New("输入和输出路径相同")
	}
	if outputInfo, statErr := os.Stat(outputFile); statErr == nil && os.SameFile(inputInfo, outputInfo) {
		return "", errors.New("输入和输出指向同一文件")
	}

	ffmpegPath, err := lookupRemuxTool("ffmpeg")
	if err != nil {
		return "", fmt.Errorf("检测 ffmpeg 失败: %w", err)
	}
	mp4boxPath, err := lookupRemuxTool("MP4Box")
	if err != nil {
		return "", fmt.Errorf("检测 MP4Box 失败: %w", err)
	}
	var externalErr error
	if ffmpegPath != "" || mp4boxPath != "" {
		externalErr = tryExternalRemux(ctx, inputFile, outputDir, outputFile, ffmpegPath, mp4boxPath)
		if externalErr == nil {
			removeRemuxInput(inputFile)
			return outputFile, nil
		} else {
			if ctx.Err() != nil {
				return "", fmt.Errorf("外部 MP4 重封装被取消或超时: %w", ctx.Err())
			}
			log.Printf("外部 MP4 重封装未通过，回退 Go 原生处理: %v", externalErr)
		}
	}

	nativeTemp, nativeErr := os.CreateTemp(outputDir, ".native-remux-*.mp4")
	if nativeErr == nil {
		nativeTempPath := nativeTemp.Name()
		if err := nativeTemp.Close(); err != nil {
			nativeErr = fmt.Errorf("关闭 Go 重封装临时文件失败: %w", err)
		} else {
			nativeErr = remuxFragmentedMP4(ctx, inputFile, nativeTempPath)
		}
		if nativeErr == nil {
			nativeErr = validateFragmentedMP4(nativeTempPath)
		}
		if nativeErr == nil && ctx.Err() == nil {
			if err := os.Chmod(nativeTempPath, 0o644); err != nil {
				nativeErr = fmt.Errorf("设置 Go 重封装文件权限失败: %w", err)
			} else if err := os.Rename(nativeTempPath, outputFile); err != nil {
				nativeErr = fmt.Errorf("替换 Go 重封装输出失败: %w", err)
			} else {
				removeRemuxInput(inputFile)
				log.Printf("Go 时间轴校正与 MP4 封装完成: %s -> %s", inputFile, outputFile)
				return outputFile, nil
			}
		}
		_ = os.Remove(nativeTempPath)
	}
	if ctx.Err() != nil {
		return "", fmt.Errorf("Go MP4 重封装被取消或超时: %w", ctx.Err())
	}
	if ffmpegPath != "" || mp4boxPath != "" {
		return "", fmt.Errorf("外部工具处理失败 (%v)，Go 原生重封装也失败: %w", externalErr, nativeErr)
	}
	return "", fmt.Errorf("系统未安装 ffmpeg 或 MP4Box，且 Go 原生重封装失败: %w", nativeErr)
}

func lookupRemuxTool(name string) (string, error) {
	path, err := exec.LookPath(name)
	if errors.Is(err, exec.ErrNotFound) {
		return "", nil
	}
	return path, err
}

func tryExternalRemux(ctx context.Context, inputFile, outputDir, outputFile, ffmpegPath, mp4boxPath string) error {
	var failures []string
	if ffmpegPath != "" {
		tempPath, err := createRemuxTempPath(outputDir, ".ffmpeg-remux-*.mp4")
		if err != nil {
			failures = append(failures, fmt.Sprintf("创建 ffmpeg 临时输出失败: %v", err))
		} else {
			cmd := exec.CommandContext(ctx, ffmpegPath,
				"-y",
				"-fflags", "+genpts",
				"-i", inputFile,
				"-c", "copy",
				tempPath,
			)
			var output limitedBuffer
			cmd.Stdout = io.Discard
			cmd.Stderr = &output
			if err := cmd.Run(); err != nil {
				failures = append(failures, fmt.Sprintf("ffmpeg 执行失败: %v: %s", err, output.String()))
			} else if err := os.Rename(tempPath, outputFile); err != nil {
				failures = append(failures, fmt.Sprintf("替换 ffmpeg 输出失败: %v", err))
			} else {
				log.Printf("ffmpeg 封装完成: %s -> %s", inputFile, outputFile)
				return nil
			}
			_ = os.Remove(tempPath)
		}
	}

	if mp4boxPath != "" {
		tempPath, err := createRemuxTempPath(outputDir, ".mp4box-remux-*.mp4")
		if err != nil {
			failures = append(failures, fmt.Sprintf("创建 MP4Box 临时输出失败: %v", err))
		} else {
			cmd := exec.CommandContext(ctx, mp4boxPath, "-add", inputFile, "-new", tempPath)
			var output limitedBuffer
			cmd.Stdout = io.Discard
			cmd.Stderr = &output
			if err := cmd.Run(); err != nil {
				failures = append(failures, fmt.Sprintf("MP4Box 执行失败: %v: %s", err, output.String()))
			} else if err := os.Rename(tempPath, outputFile); err != nil {
				failures = append(failures, fmt.Sprintf("替换 MP4Box 输出失败: %v", err))
			} else {
				log.Printf("MP4Box 封装完成: %s -> %s", inputFile, outputFile)
				return nil
			}
			_ = os.Remove(tempPath)
		}
	}

	return errors.New(strings.Join(failures, "；"))
}

func removeRemuxInput(inputFile string) {
	if err := os.Remove(inputFile); err != nil {
		log.Printf("删除原始碎片文件失败 (%s): %v", inputFile, err)
	}
}

func createRemuxTempPath(dir, pattern string) (string, error) {
	temp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	path := temp.Name()
	if err := temp.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	if err := os.Remove(path); err != nil {
		return "", err
	}
	return path, nil
}

type limitedBuffer struct{ buffer strings.Builder }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	remaining := (8 << 10) - b.buffer.Len()
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = b.buffer.Write(p)
	}
	return n, nil
}

func (b *limitedBuffer) String() string {
	return strings.TrimSpace(b.buffer.String())
}

func RemoveIfExists(path string) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return os.Remove(path)
}
