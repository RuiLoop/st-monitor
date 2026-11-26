package media

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"

	"github.com/Eyevinn/mp4ff/mp4"
)

func remuxFragmentedMP4(ctx context.Context, inputPath, outputPath string) error {
	input, err := os.Open(inputPath)
	if err != nil {
		return fmt.Errorf("打开输入文件失败: %w", err)
	}
	defer input.Close()

	file, err := mp4.DecodeFile(input, mp4.WithDecodeMode(mp4.DecModeLazyMdat))
	if err != nil {
		return fmt.Errorf("解析 fMP4 失败: %w", err)
	}
	if err := normalizeFragmentTimestamps(file, true); err != nil {
		return err
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("重置输入文件位置失败: %w", err)
	}

	output, err := os.OpenFile(outputPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("创建 Go 重封装文件失败: %w", err)
	}
	defer output.Close()
	writer := bufio.NewWriterSize(output, 1<<20)

	moofCount, mdatCount := 0, 0
	for _, box := range file.Children {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch b := box.(type) {
		case *mp4.MoofBox:
			moofCount++
			if err := b.Encode(writer); err != nil {
				return fmt.Errorf("写入 moof 失败: %w", err)
			}
		case *mp4.SidxBox, *mp4.MfraBox:
			// These optional indexes contain timestamps from the original timeline.
			continue
		case *mp4.MdatBox:
			mdatCount++
			if err := b.Encode(writer); err != nil {
				return fmt.Errorf("写入 mdat 头失败: %w", err)
			}
			if b.IsLazy() {
				size := b.GetLazyDataSize()
				offset := b.PayloadAbsoluteOffset()
				if size == 0 || size > math.MaxInt64 || offset > math.MaxInt64 {
					return fmt.Errorf("mdat 数据长度无效: %d", size)
				}
				n, err := b.CopyData(int64(offset), int64(size), input, writer)
				if err != nil {
					return fmt.Errorf("复制 mdat 数据失败: %w", err)
				}
				if n != int64(size) {
					return fmt.Errorf("复制 mdat 数据不完整: %d/%d", n, size)
				}
			}
		default:
			if err := box.Encode(writer); err != nil {
				return fmt.Errorf("写入 %s box 失败: %w", box.Type(), err)
			}
		}
	}
	if moofCount == 0 || mdatCount != moofCount {
		return fmt.Errorf("fMP4 片段结构不完整: moof=%d mdat=%d", moofCount, mdatCount)
	}
	if err := writer.Flush(); err != nil {
		return fmt.Errorf("刷新 Go 重封装文件失败: %w", err)
	}
	if err := output.Sync(); err != nil {
		return fmt.Errorf("同步 Go 重封装文件失败: %w", err)
	}
	return nil
}

func validateFragmentedMP4(path string) error {
	fileHandle, err := os.Open(path)
	if err != nil {
		return err
	}
	defer fileHandle.Close()

	file, err := mp4.DecodeFile(fileHandle, mp4.WithDecodeMode(mp4.DecModeLazyMdat))
	if err != nil {
		return fmt.Errorf("重新解析 Go 重封装结果失败: %w", err)
	}
	if !file.IsFragmented() || file.Init == nil || file.Init.Ftyp == nil || file.Init.Moov == nil {
		return errors.New("Go 重封装结果缺少有效的 fMP4 初始化段")
	}
	if err := normalizeFragmentTimestamps(file, false); err != nil {
		return fmt.Errorf("Go 重封装结果时间戳校验失败: %w", err)
	}
	for _, box := range file.Children {
		if mdat, ok := box.(*mp4.MdatBox); ok && (!mdat.IsLazy() || mdat.GetLazyDataSize() == 0) {
			return errors.New("Go 重封装结果包含空或未验证的 mdat")
		}
	}
	return nil
}

func normalizeFragmentTimestamps(file *mp4.File, correct bool) error {
	if !file.IsFragmented() || file.Init == nil || file.Init.Moov == nil || file.Init.Moov.Mvex == nil {
		return errors.New("输入不是受支持的 fragmented MP4")
	}
	if len(file.MisplacedBoxes) > 0 {
		return errors.New("fMP4 包含无法定位的 box")
	}

	trackIDs := make(map[uint32]struct{}, len(file.Init.Moov.Traks))
	trackTimescales := make(map[uint32]uint32, len(file.Init.Moov.Traks))
	for _, track := range file.Init.Moov.Traks {
		if track.Tkhd == nil || track.Mdia == nil || track.Mdia.Mdhd == nil || track.Mdia.Mdhd.Timescale == 0 {
			return errors.New("fMP4 包含无效轨道或时间基")
		}
		trackIDs[track.Tkhd.TrackID] = struct{}{}
		trackTimescales[track.Tkhd.TrackID] = track.Mdia.Mdhd.Timescale
	}
	if len(trackIDs) == 0 {
		return errors.New("fMP4 初始化段中没有媒体轨道")
	}

	firstDecodeTimes := make(map[uint32]uint64, len(trackIDs))
	for _, box := range file.Children {
		moof, ok := box.(*mp4.MoofBox)
		if !ok {
			continue
		}
		for _, traf := range moof.Trafs {
			if traf.Tfhd == nil || traf.Tfdt == nil {
				return errors.New("轨道片段缺少 tfhd 或 tfdt")
			}
			trackID := traf.Tfhd.TrackID
			if _, ok := trackIDs[trackID]; !ok {
				return fmt.Errorf("轨道片段引用了未定义的轨道 ID %d", trackID)
			}
			if _, seen := firstDecodeTimes[trackID]; !seen {
				firstDecodeTimes[trackID] = traf.Tfdt.BaseMediaDecodeTime()
			}
		}
	}
	if len(firstDecodeTimes) == 0 {
		return errors.New("fMP4 中没有媒体片段")
	}

	var baselineTime uint64
	var baselineTimescale uint32
	baselineSet := false
	for trackID, decodeTime := range firstDecodeTimes {
		timescale := trackTimescales[trackID]
		if !baselineSet || isEarlierDecodeTime(decodeTime, timescale, baselineTime, baselineTimescale) {
			baselineTime = decodeTime
			baselineTimescale = timescale
			baselineSet = true
		}
	}
	if !correct && baselineTime != 0 {
		return fmt.Errorf("输出时间轴未从零开始: 最早时间戳 %d/%d", baselineTime, baselineTimescale)
	}
	initialOffsets := make(map[uint32]uint64, len(firstDecodeTimes))
	for trackID := range firstDecodeTimes {
		offset, err := scaleDecodeTime(baselineTime, baselineTimescale, trackTimescales[trackID])
		if err != nil {
			return fmt.Errorf("计算轨道 %d 的初始时间偏移失败: %w", trackID, err)
		}
		initialOffsets[trackID] = offset
	}

	nextDecodeTime := make(map[uint32]uint64, len(trackIDs))
	seenTracks := make(map[uint32]bool, len(trackIDs))
	moofCount := 0
	for _, box := range file.Children {
		moof, ok := box.(*mp4.MoofBox)
		if !ok {
			continue
		}
		moofCount++
		if len(moof.Trafs) == 0 {
			return errors.New("moof 中没有轨道片段")
		}
		for _, traf := range moof.Trafs {
			if traf.Tfhd == nil || traf.Tfdt == nil || len(traf.Truns) == 0 {
				return errors.New("轨道片段缺少 tfhd、tfdt 或 trun")
			}
			trackID := traf.Tfhd.TrackID
			if _, ok := trackIDs[trackID]; !ok {
				return fmt.Errorf("轨道片段引用了未定义的轨道 ID %d", trackID)
			}

			defaultDuration := traf.Tfhd.DefaultSampleDuration
			if !traf.Tfhd.HasDefaultSampleDuration() {
				if trex, ok := file.Init.Moov.Mvex.GetTrex(trackID); ok {
					defaultDuration = trex.DefaultSampleDuration
				}
			}
			var fragmentDuration uint64
			for _, trun := range traf.Truns {
				runDuration := trun.Duration(defaultDuration)
				if math.MaxUint64-fragmentDuration < runDuration {
					return fmt.Errorf("轨道 %d 片段时长溢出", trackID)
				}
				fragmentDuration += runDuration
			}
			if fragmentDuration == 0 {
				return fmt.Errorf("轨道 %d 缺少可用的样本时长", trackID)
			}

			tfdt := traf.Tfdt
			baseDecodeTime := tfdt.BaseMediaDecodeTime()
			if previousEnd, ok := nextDecodeTime[trackID]; ok {
				if correct {
					baseDecodeTime = previousEnd
					if err := setTfdtDecodeTime(tfdt, baseDecodeTime); err != nil {
						return fmt.Errorf("轨道 %d 的校正时间戳无效: %w", trackID, err)
					}
				} else if baseDecodeTime != previousEnd {
					return fmt.Errorf("轨道 %d 时间轴不连续: got %d, want %d", trackID, baseDecodeTime, previousEnd)
				}
			} else if correct {
				offset := initialOffsets[trackID]
				if baseDecodeTime < offset {
					return fmt.Errorf("轨道 %d 的初始时间戳早于时间轴基准", trackID)
				}
				if err := setTfdtDecodeTime(tfdt, baseDecodeTime-offset); err != nil {
					return fmt.Errorf("轨道 %d 的初始时间戳校正失败: %w", trackID, err)
				}
				baseDecodeTime -= offset
			}
			if math.MaxUint64-baseDecodeTime < fragmentDuration {
				return fmt.Errorf("轨道 %d 时间戳溢出", trackID)
			}
			nextDecodeTime[trackID] = baseDecodeTime + fragmentDuration
			seenTracks[trackID] = true
		}
	}
	if moofCount == 0 {
		return errors.New("fMP4 中没有媒体片段")
	}
	for trackID := range trackIDs {
		if !seenTracks[trackID] {
			return fmt.Errorf("fMP4 中没有轨道 %d 的媒体片段", trackID)
		}
	}
	return nil
}

func isEarlierDecodeTime(a uint64, aScale uint32, b uint64, bScale uint32) bool {
	left := new(big.Int).Mul(new(big.Int).SetUint64(a), new(big.Int).SetUint64(uint64(bScale)))
	right := new(big.Int).Mul(new(big.Int).SetUint64(b), new(big.Int).SetUint64(uint64(aScale)))
	return left.Cmp(right) < 0
}

func scaleDecodeTime(decodeTime uint64, fromScale, toScale uint32) (uint64, error) {
	numerator := new(big.Int).Mul(new(big.Int).SetUint64(decodeTime), new(big.Int).SetUint64(uint64(toScale)))
	result := numerator.Quo(numerator, new(big.Int).SetUint64(uint64(fromScale)))
	if !result.IsUint64() {
		return 0, errors.New("时间戳超出 uint64 范围")
	}
	return result.Uint64(), nil
}

func setTfdtDecodeTime(tfdt *mp4.TfdtBox, decodeTime uint64) error {
	if tfdt.Version == 0 && decodeTime > math.MaxUint32 {
		return errors.New("校正时间戳超出 tfdt v0 范围")
	}
	version := tfdt.Version
	tfdt.SetBaseMediaDecodeTime(decodeTime)
	tfdt.Version = version
	return nil
}
