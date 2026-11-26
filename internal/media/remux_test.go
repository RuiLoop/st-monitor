package media

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
)

func TestBuildRemuxOutputPath(t *testing.T) {
	got := buildRemuxOutputPath("recordings/.partial/demo_master.mp4", "recordings")
	if got != "recordings/demo_master.mp4" {
		t.Fatalf("buildRemuxOutputPath() = %q", got)
	}
}

func TestToMP4HonorsCanceledContext(t *testing.T) {
	input := filepath.Join(t.TempDir(), "input.mp4")
	if err := os.WriteFile(input, []byte("input"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := ToMP4(ctx, input, t.TempDir()); err == nil {
		t.Fatal("ToMP4 should return an error for a canceled context")
	}
}

func TestToMP4CorrectsFragmentTimestampsWithoutExternalTools(t *testing.T) {
	tempDir := t.TempDir()
	inputDir := filepath.Join(tempDir, ".partial")
	if err := os.MkdirAll(inputDir, 0o755); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(inputDir, "recording.mp4")
	writeTestFragmentedMP4(t, input, []uint64{3_600_100, 3_605_000})
	t.Setenv("PATH", t.TempDir())

	output, err := ToMP4(context.Background(), input, tempDir)
	if err != nil {
		t.Fatalf("ToMP4() error = %v", err)
	}
	if _, err := os.Stat(input); !os.IsNotExist(err) {
		t.Fatalf("successful Go remux should remove input, stat error = %v", err)
	}
	outputFile, err := os.Open(output)
	if err != nil {
		t.Fatal(err)
	}
	defer outputFile.Close()
	file, err := mp4.DecodeFile(outputFile, mp4.WithDecodeMode(mp4.DecModeLazyMdat))
	if err != nil {
		t.Fatalf("read remuxed output: %v", err)
	}
	var got []uint64
	var gotPayloads [][]byte
	for _, segment := range file.Segments {
		for _, fragment := range segment.Fragments {
			for _, traf := range fragment.Moof.Trafs {
				got = append(got, traf.Tfdt.BaseMediaDecodeTime())
			}
		}
	}
	for _, box := range file.Children {
		if mdat, ok := box.(*mp4.MdatBox); ok {
			payload, err := mdat.ReadData(int64(mdat.PayloadAbsoluteOffset()), int64(mdat.GetLazyDataSize()), outputFile)
			if err != nil {
				t.Fatalf("read remuxed mdat: %v", err)
			}
			gotPayloads = append(gotPayloads, payload)
		}
	}
	if len(got) != 2 || got[0] != 0 || got[1] != 1000 {
		t.Fatalf("fragment decode times = %v, want [0 1000]", got)
	}
	if len(gotPayloads) != 2 || string(gotPayloads[0]) != string([]byte{1, 2, 3, 4}) ||
		string(gotPayloads[1]) != string([]byte{2, 3, 4, 5}) {
		t.Fatalf("fragment payloads = %v, want [[1 2 3 4] [2 3 4 5]]", gotPayloads)
	}
}

func TestToMP4FallsBackAndPreservesInputForUnsupportedFile(t *testing.T) {
	tempDir := t.TempDir()
	inputDir := filepath.Join(tempDir, ".partial")
	if err := os.MkdirAll(inputDir, 0o755); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(inputDir, "not-fmp4.mp4")
	if err := os.WriteFile(input, []byte("not an mp4"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())

	if _, err := ToMP4(context.Background(), input, tempDir); err == nil {
		t.Fatal("ToMP4 should fail if native remux and fallback tools are unavailable")
	}
	if _, err := os.Stat(input); err != nil {
		t.Fatalf("failed remux should preserve input: %v", err)
	}
}

func TestToMP4RejectsSameInputAndOutputPath(t *testing.T) {
	tempDir := t.TempDir()
	input := filepath.Join(tempDir, "recording.mp4")
	if err := os.WriteFile(input, []byte("input"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := ToMP4(context.Background(), input, tempDir); err == nil {
		t.Fatal("ToMP4 should reject identical input and output paths")
	}
	if data, err := os.ReadFile(input); err != nil || string(data) != "input" {
		t.Fatalf("same-path rejection should preserve input, data=%q err=%v", data, err)
	}
}

func TestToMP4PrefersFFmpegThenMP4Box(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake executable scripts require a Unix shell")
	}

	for _, test := range []struct {
		name         string
		ffmpegScript string
		wantOutput   string
	}{
		{name: "ffmpeg succeeds", ffmpegScript: `printf ffmpeg > "$8"`, wantOutput: "ffmpeg"},
		{name: "ffmpeg fails", ffmpegScript: `exit 1`, wantOutput: "mp4box"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tempDir := t.TempDir()
			inputDir := filepath.Join(tempDir, ".partial")
			if err := os.MkdirAll(inputDir, 0o755); err != nil {
				t.Fatal(err)
			}
			input := filepath.Join(inputDir, "recording.mp4")
			if err := os.WriteFile(input, []byte("input"), 0o600); err != nil {
				t.Fatal(err)
			}
			binDir := filepath.Join(tempDir, "bin")
			if err := os.MkdirAll(binDir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeFakeRemuxTool(t, binDir, "ffmpeg", test.ffmpegScript)
			writeFakeRemuxTool(t, binDir, "MP4Box", `printf mp4box > "$4"`)
			t.Setenv("PATH", binDir)

			output, err := ToMP4(context.Background(), input, tempDir)
			if err != nil {
				t.Fatalf("ToMP4() error = %v", err)
			}
			data, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != test.wantOutput {
				t.Fatalf("output = %q, want %q", data, test.wantOutput)
			}
		})
	}
}

func writeFakeRemuxTool(t *testing.T, dir, name, script string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func writeTestFragmentedMP4(t *testing.T, path string, decodeTimes []uint64) {
	t.Helper()
	init := mp4.CreateEmptyInit()
	init.AddEmptyTrack(1000, "vide", "und")

	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := init.Encode(file); err != nil {
		_ = file.Close()
		t.Fatalf("encode init segment: %v", err)
	}
	for i, decodeTime := range decodeTimes {
		fragment, err := mp4.CreateFragment(uint32(i+1), 1)
		if err != nil {
			_ = file.Close()
			t.Fatalf("create fragment: %v", err)
		}
		sample := mp4.NewSample(0, 1000, 4, 0)
		if err := fragment.AddSampleToTrack(sample, 1, decodeTime); err != nil {
			_ = file.Close()
			t.Fatalf("add sample: %v", err)
		}
		fragment.Mdat.AddSampleData([]byte{byte(i + 1), byte(i + 2), byte(i + 3), byte(i + 4)})
		if err := fragment.Encode(file); err != nil {
			_ = file.Close()
			t.Fatalf("encode fragment: %v", err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close input: %v", err)
	}
}
