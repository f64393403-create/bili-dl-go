package ffmpeg_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/ffmpeg"
)

func resetFFmpegHooks(t *testing.T) {
	t.Helper()
	origLook := ffmpeg.LookPathFn
	origRun := ffmpeg.RunFn
	origStat := ffmpeg.StatFn
	origRename := ffmpeg.RenameFn
	origMkdir := ffmpeg.MkdirAllFn
	t.Cleanup(func() {
		ffmpeg.LookPathFn = origLook
		ffmpeg.RunFn = origRun
		ffmpeg.StatFn = origStat
		ffmpeg.RenameFn = origRename
		ffmpeg.MkdirAllFn = origMkdir
	})
}

func containsMsg(msgs []config.Message, sub string) bool {
	for _, m := range msgs {
		if strings.Contains(m.Text, sub) {
			return true
		}
	}
	return false
}

func TestRepairFileNotExists(t *testing.T) {
	res := ffmpeg.RepairAudioContainer(filepath.Join(t.TempDir(), "nope.m4a"), "ffmpeg")
	if res.Success || !containsMsg(res.Messages, "不存在") {
		t.Fatalf("expected missing file error, got %+v", res)
	}
}

func TestRepairSuccessAndTempCleaned(t *testing.T) {
	resetFFmpegHooks(t)
	tmp := t.TempDir()
	audio := filepath.Join(tmp, "test.m4a")
	_ = os.WriteFile(audio, bytes.Repeat([]byte{0}, 1000), 0o644)

	ffmpeg.RunFn = func(args []string) (int, string) {
		_ = os.WriteFile(args[len(args)-1], bytes.Repeat([]byte{0}, 800), 0o644)
		return 0, ""
	}
	res := ffmpeg.RepairAudioContainer(audio, "ffmpeg")
	if !res.Success {
		t.Fatalf("expected success, got %+v", res)
	}
	if _, err := os.Stat(audio); err != nil {
		t.Fatal("repaired audio missing")
	}
	temps, _ := filepath.Glob(filepath.Join(tmp, "_temp_test_*.m4a"))
	if len(temps) != 0 {
		t.Fatalf("leftover temp files: %v", temps)
	}
}

func TestRepairFFmpegFailsIncludesStderr(t *testing.T) {
	resetFFmpegHooks(t)
	tmp := t.TempDir()
	audio := filepath.Join(tmp, "test.m4a")
	_ = os.WriteFile(audio, bytes.Repeat([]byte{0}, 1000), 0o644)

	ffmpeg.RunFn = func([]string) (int, string) {
		return 1, "first line\n  Codec not found  \n"
	}
	res := ffmpeg.RepairAudioContainer(audio, "ffmpeg")
	if res.Success || !containsMsg(res.Messages, "Codec not found") {
		t.Fatalf("expected stderr detail in error message, got %+v", res)
	}
	if _, err := os.Stat(audio); err != nil {
		t.Fatal("original file must be preserved")
	}
}

func TestRepairTempTooSmallOrNotCreated(t *testing.T) {
	resetFFmpegHooks(t)
	tmp := t.TempDir()
	audio := filepath.Join(tmp, "test.m4a")
	_ = os.WriteFile(audio, bytes.Repeat([]byte{0}, 1000), 0o644)

	ffmpeg.RunFn = func(args []string) (int, string) {
		_ = os.WriteFile(args[len(args)-1], bytes.Repeat([]byte{0}, 100), 0o644) // 10% < 50%
		return 0, ""
	}
	res := ffmpeg.RepairAudioContainer(audio, "ffmpeg")
	if res.Success {
		t.Fatal("expected failure when remuxed temp is too small")
	}
	temps, _ := filepath.Glob(filepath.Join(tmp, "_temp_test_*.m4a"))
	if len(temps) != 0 {
		t.Fatalf("temp file not cleaned: %v", temps)
	}

	// Temp not created at all
	ffmpeg.RunFn = func([]string) (int, string) { return 0, "" }
	if res2 := ffmpeg.RepairAudioContainer(audio, "ffmpeg"); res2.Success {
		t.Fatal("expected failure when temp file was never created")
	}
}

func TestRepairReplaceAndStatFailures(t *testing.T) {
	resetFFmpegHooks(t)
	tmp := t.TempDir()
	audio := filepath.Join(tmp, "test.m4a")
	_ = os.WriteFile(audio, bytes.Repeat([]byte{0}, 1000), 0o644)

	ffmpeg.RunFn = func(args []string) (int, string) {
		_ = os.WriteFile(args[len(args)-1], bytes.Repeat([]byte{0}, 800), 0o644)
		return 0, ""
	}
	ffmpeg.RenameFn = func(string, string) error { return errors.New("locked") }

	res := ffmpeg.RepairAudioContainer(audio, "ffmpeg")
	if res.Success || !containsMsg(res.Messages, "无法替换") {
		t.Fatalf("expected replace failure message, got %+v", res)
	}
	temps, _ := filepath.Glob(filepath.Join(tmp, "_temp_test_*.m4a"))
	if len(temps) != 0 {
		t.Fatalf("expected temp file cleaned on replace failure, got %v", temps)
	}

	// Stat failure branch
	ffmpeg.RenameFn = os.Rename
	ffmpeg.StatFn = func(string) (os.FileInfo, error) { return nil, errors.New("stat boom") }
	resStat := ffmpeg.RepairAudioContainer(audio, "ffmpeg")
	if resStat.Success || !containsMsg(resStat.Messages, "无法读取文件大小") {
		t.Fatalf("expected stat failure message, got %+v", resStat)
	}
}

func TestExtractAudioAllBranches(t *testing.T) {
	resetFFmpegHooks(t)
	tmp := t.TempDir()
	video := filepath.Join(tmp, "v.mp4")
	_ = os.WriteFile(video, []byte{0}, 0o644)
	audioDir := filepath.Join(tmp, "audio")
	audioPath := filepath.Join(audioDir, "v.m4a")

	// 1. Mkdir fails
	ffmpeg.MkdirAllFn = func(string, os.FileMode) error { return errors.New("permission denied") }
	resMkdir := ffmpeg.ExtractAudio(video, audioDir, "ffmpeg")
	if resMkdir.Success || !containsMsg(resMkdir.Messages, "无法创建") {
		t.Fatalf("expected mkdir failure, got %+v", resMkdir)
	}
	ffmpeg.MkdirAllFn = os.MkdirAll

	// 2. ffmpeg extract fails
	ffmpeg.RunFn = func([]string) (int, string) { return 1, "No audio stream" }
	resFail := ffmpeg.ExtractAudio(video, audioDir, "ffmpeg")
	if resFail.Success || resFail.AudioPath != "" || !containsMsg(resFail.Messages, "No audio stream") {
		t.Fatalf("expected extract failure with stderr, got %+v", resFail)
	}

	// 3. rc=0 but temp audio file not created or 0-byte
	ffmpeg.RunFn = func([]string) (int, string) { return 0, "" }
	if resNoFile := ffmpeg.ExtractAudio(video, audioDir, "ffmpeg"); resNoFile.Success {
		t.Fatal("expected failure when output audio file not created")
	}
	ffmpeg.RunFn = func(args []string) (int, string) {
		_ = os.WriteFile(args[len(args)-1], nil, 0o644)
		return 0, ""
	}
	if resEmpty := ffmpeg.ExtractAudio(video, audioDir, "ffmpeg"); resEmpty.Success {
		t.Fatal("expected failure when extracted temp audio is 0 bytes")
	}

	// 4. Single-pass extract succeeds, rename fails -> temp file cleaned up
	ffmpeg.RunFn = func(args []string) (int, string) {
		_ = os.WriteFile(args[len(args)-1], bytes.Repeat([]byte{1}, 1000), 0o644)
		return 0, ""
	}
	ffmpeg.RenameFn = func(string, string) error { return errors.New("rename failed") }
	if resRenFail := ffmpeg.ExtractAudio(video, audioDir, "ffmpeg"); resRenFail.Success || !containsMsg(resRenFail.Messages, "无法写入目标文件") {
		t.Fatalf("expected rename failure in ExtractAudio, got %+v", resRenFail)
	}
	ffmpeg.RenameFn = os.Rename

	// 5. Single-pass extract + faststart succeeds in 1 ffmpeg call
	calls := 0
	var gotArgs []string
	ffmpeg.RunFn = func(args []string) (int, string) {
		calls++
		gotArgs = append([]string{}, args...)
		_ = os.WriteFile(args[len(args)-1], bytes.Repeat([]byte{1}, 1000), 0o644)
		return 0, ""
	}
	resOK := ffmpeg.ExtractAudio(video, audioDir, "ffmpeg")
	if !resOK.Success || resOK.AudioPath != audioPath || calls != 1 {
		t.Fatalf("expected single-pass success (calls=1), got calls=%d res=%+v", calls, resOK)
	}
	if !strings.Contains(strings.Join(gotArgs, " "), "+faststart") {
		t.Fatalf("expected +faststart in single-pass ExtractAudio args: %v", gotArgs)
	}
}

func TestFindFFmpeg(t *testing.T) {
	resetFFmpegHooks(t)
	ffmpeg.LookPathFn = func(string) (string, error) { return "/usr/bin/ffmpeg", nil }
	if got := ffmpeg.FindFFmpeg(); got != "/usr/bin/ffmpeg" {
		t.Fatalf("got %q", got)
	}
	ffmpeg.LookPathFn = func(string) (string, error) { return "", errors.New("not found") }
	if got := ffmpeg.FindFFmpeg(); got != "" {
		t.Fatalf("expected empty string, got %q", got)
	}
}

func TestDefaultRunSubprocessHelper(t *testing.T) {
	if os.Getenv("GO_WANT_FFMPEG_HELPER") == "1" {
		_, _ = os.Stderr.WriteString("helper error detail\n")
		os.Exit(2)
	}
	t.Setenv("GO_WANT_FFMPEG_HELPER", "1")
	rc, stderr := ffmpeg.RunFn([]string{os.Args[0], "-test.run=TestDefaultRunSubprocessHelper"})
	if rc != 2 || !strings.Contains(stderr, "helper error detail") {
		t.Fatalf("expected rc=2 with stderr, got rc=%d stderr=%q", rc, stderr)
	}

	// Non-existent executable returns non-zero rc without crashing
	rcMissing, _ := ffmpeg.RunFn([]string{filepath.Join(t.TempDir(), "nonexistent-bin")})
	if rcMissing == 0 {
		t.Fatal("expected non-zero rc for missing binary")
	}
}

func TestMuxVideoAudioAndRemuxAudioToM4A(t *testing.T) {
	resetFFmpegHooks(t)
	tmp := t.TempDir()
	vStream := filepath.Join(tmp, "v.m4s")
	aStream := filepath.Join(tmp, "a.m4s")
	_ = os.WriteFile(vStream, []byte{1, 2, 3}, 0o644)
	_ = os.WriteFile(aStream, []byte{4, 5, 6}, 0o644)

	outMP4 := filepath.Join(tmp, "out", "merged.mp4")
	outM4A := filepath.Join(tmp, "audio", "track.m4a")

	// 1. Success paths
	ffmpeg.RunFn = func(args []string) (int, string) {
		_ = os.WriteFile(args[len(args)-1], []byte("muxed-bytes"), 0o644)
		return 0, ""
	}
	muxOK := ffmpeg.MuxVideoAudio(vStream, aStream, outMP4, "ffmpeg")
	if !muxOK.Success || muxOK.OutputPath != outMP4 {
		t.Fatalf("MuxVideoAudio failed: %+v", muxOK)
	}
	remuxOK := ffmpeg.RemuxAudioToM4A(aStream, outM4A, "ffmpeg")
	if !remuxOK.Success || !containsMsg(remuxOK.Messages, "容器已修复") {
		t.Fatalf("RemuxAudioToM4A failed: %+v", remuxOK)
	}

	// 2. Failure paths (non-zero rc & rename error)
	ffmpeg.RunFn = func([]string) (int, string) { return 1, "Invalid data" }
	if res := ffmpeg.MuxVideoAudio(vStream, aStream, outMP4, "ffmpeg"); res.Success || !containsMsg(res.Messages, "Invalid data") {
		t.Fatalf("expected MuxVideoAudio error, got %+v", res)
	}
	if res := ffmpeg.RemuxAudioToM4A(aStream, outM4A, "ffmpeg"); res.Success || !containsMsg(res.Messages, "Invalid data") {
		t.Fatalf("expected RemuxAudioToM4A error, got %+v", res)
	}

	ffmpeg.RunFn = func(args []string) (int, string) {
		_ = os.WriteFile(args[len(args)-1], []byte("muxed-bytes"), 0o644)
		return 0, ""
	}
	ffmpeg.RenameFn = func(string, string) error { return errors.New("disk locked") }
	if res := ffmpeg.MuxVideoAudio(vStream, aStream, outMP4, "ffmpeg"); res.Success {
		t.Fatal("expected MuxVideoAudio rename failure")
	}
	if res := ffmpeg.RemuxAudioToM4A(aStream, outM4A, "ffmpeg"); res.Success {
		t.Fatal("expected RemuxAudioToM4A rename failure")
	}
}
