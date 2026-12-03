package downloader_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/downloader"
	"github.com/f64393403-create/bili-dl-go/internal/ffmpeg"
)

func resetDownloaderHooks(t *testing.T) {
	t.Helper()
	origLook := downloader.LookPathFn
	origCap := downloader.RunCaptureFn
	origInh := downloader.RunInheritFn
	origStr := downloader.RunStreamFn
	origRep := downloader.RepairAudioFn
	origExt := downloader.ExtractFn
	t.Cleanup(func() {
		downloader.LookPathFn = origLook
		downloader.RunCaptureFn = origCap
		downloader.RunInheritFn = origInh
		downloader.RunStreamFn = origStr
		downloader.RepairAudioFn = origRep
		downloader.ExtractFn = origExt
	})
}

func hasSubMsg(msgs []config.Message, sub string) bool {
	for _, m := range msgs {
		if strings.Contains(m.Text, sub) {
			return true
		}
	}
	return false
}

func TestCommonArgsThreading(t *testing.T) {
	tmp := t.TempDir()
	cfg := downloader.DownloadConfig{
		Mode:       "all",
		VideoDir:   filepath.Join(tmp, "videos"),
		AudioDir:   filepath.Join(tmp, "audio"),
		CookiePath: filepath.Join(tmp, "cookies.txt"),
	}
	args := downloader.CommonArgs(cfg)
	if !slices.Contains(args, "--no-playlist") || !slices.Contains(args, "--retries") {
		t.Fatalf("missing base args: %v", args)
	}
	cIdx := slices.Index(args, "--cookies")
	if cIdx == -1 || args[cIdx+1] != cfg.CookiePath {
		t.Fatalf("cookies arg mismatch: %v", args)
	}
	hIdx := slices.Index(args, "--add-header")
	if hIdx == -1 || args[hIdx+1] != "Referer:"+config.Referer {
		t.Fatalf("referer header mismatch: %v", args)
	}
	if slices.Contains(args, "--proxy") || slices.Contains(args, "--no-check-certificate") || slices.Contains(args, "--ffmpeg-location") {
		t.Fatalf("unexpected proxy/insecure/ffmpeg flags: %v", args)
	}

	cfg.Proxy = "http://127.0.0.1:7890"
	cfg.Insecure = true
	cfg.FFmpegBin = "/managed/bin/ffmpeg"
	args2 := downloader.CommonArgs(cfg)
	pIdx := slices.Index(args2, "--proxy")
	if pIdx == -1 || args2[pIdx+1] != "http://127.0.0.1:7890" {
		t.Fatalf("proxy missing: %v", args2)
	}
	fIdx := slices.Index(args2, "--ffmpeg-location")
	if fIdx == -1 || args2[fIdx+1] != "/managed/bin/ffmpeg" {
		t.Fatalf("ffmpeg-location missing: %v", args2)
	}
	if !slices.Contains(args2, "--no-check-certificate") {
		t.Fatalf("insecure flag missing: %v", args2)
	}
}

func TestDownloadNoYtDlpAndPhaseFailures(t *testing.T) {
	resetDownloaderHooks(t)
	tmp := t.TempDir()

	// 1. No yt-dlp
	downloader.LookPathFn = func(string) (string, error) { return "", errors.New("not found") }
	res := downloader.Download("https://bilibili.com/video/BV1", downloader.DownloadConfig{Mode: "all"})
	if res.Success || !hasSubMsg(res.Messages, "yt-dlp") {
		t.Fatalf("expected missing yt-dlp error, got %+v", res)
	}

	// 2. Phase 1 fails with stderr hint
	downloader.RunCaptureFn = func([]string) (int, string, string) {
		return 1, "", "line1\nERROR: Video unavailable\n"
	}
	cfg := downloader.DownloadConfig{
		Mode:       "all",
		VideoDir:   filepath.Join(tmp, "v"),
		AudioDir:   filepath.Join(tmp, "a"),
		CookiePath: filepath.Join(tmp, "c.txt"),
		YtDlp:      "yt-dlp",
	}
	resP1 := downloader.Download("https://bilibili.com/video/BV1", cfg)
	if resP1.Success || !hasSubMsg(resP1.Messages, "Video unavailable") {
		t.Fatalf("expected Phase 1 failure with stderr hint, got %+v", resP1)
	}

	// 3. Phase 2 fails (file not created)
	outFile := filepath.Join(tmp, "v", "title.mp4")
	downloader.RunCaptureFn = func([]string) (int, string, string) {
		return 0, outFile + "\n", ""
	}
	downloader.RunInheritFn = func([]string) int { return 1 }
	cfg.Mode = "v"
	if resP2 := downloader.Download("https://bilibili.com/video/BV1", cfg); resP2.Success {
		t.Fatal("expected Phase 2 failure when output file does not exist")
	}
}

func TestDownloadNonZeroExitButArtifactExists(t *testing.T) {
	resetDownloaderHooks(t)
	tmp := t.TempDir()
	outFile := filepath.Join(tmp, "v", "title.mp4")

	// Both Phase 1 (rc=3) and Phase 2 (rc=1) return non-zero, yet produce valid path & file
	downloader.RunCaptureFn = func([]string) (int, string, string) {
		return 3, outFile, ""
	}
	downloader.RunInheritFn = func([]string) int {
		_ = os.MkdirAll(filepath.Dir(outFile), 0o755)
		_ = os.WriteFile(outFile, []byte{0}, 0o644)
		return 1
	}

	cfg := downloader.DownloadConfig{
		Mode:       "v",
		VideoDir:   filepath.Join(tmp, "v"),
		AudioDir:   filepath.Join(tmp, "a"),
		CookiePath: filepath.Join(tmp, "c.txt"),
		YtDlp:      "yt-dlp",
	}
	res := downloader.Download("https://bilibili.com/video/BV1", cfg)
	if !res.Success || res.OutputPath != outFile {
		t.Fatalf("expected success when file exists, got %+v", res)
	}
	if !hasSubMsg(res.Messages, "退出码 3") || !hasSubMsg(res.Messages, "predict") {
		t.Fatalf("missing Phase 1 non-zero warning: %+v", res.Messages)
	}
	if !hasSubMsg(res.Messages, "退出码 1") {
		t.Fatalf("missing Phase 2 non-zero warning: %+v", res.Messages)
	}
}

func TestDownloadModesAndFFmpegIntegration(t *testing.T) {
	resetDownloaderHooks(t)
	tmp := t.TempDir()

	// 1. Audio mode without ffmpeg -> warns skip
	audioOut := filepath.Join(tmp, "a", "song.m4a")
	downloader.RunCaptureFn = func([]string) (int, string, string) { return 0, audioOut, "" }
	downloader.RunInheritFn = func([]string) int {
		_ = os.MkdirAll(filepath.Dir(audioOut), 0o755)
		_ = os.WriteFile(audioOut, []byte{0}, 0o644)
		return 0
	}
	resANoFF := downloader.Download("https://bilibili.com/video/BV1", downloader.DownloadConfig{
		Mode:       "a",
		VideoDir:   filepath.Join(tmp, "v"),
		AudioDir:   filepath.Join(tmp, "a"),
		CookiePath: filepath.Join(tmp, "c.txt"),
		YtDlp:      "yt-dlp",
	})
	if !resANoFF.Success || !hasSubMsg(resANoFF.Messages, "跳过") {
		t.Fatalf("expected skip warning for mode=a without ffmpeg, got %+v", resANoFF)
	}

	// 2. Audio mode with ffmpeg -> invokes RepairAudioContainer
	var repaired []string
	downloader.RepairAudioFn = func(p, _ string) ffmpeg.RepairResult {
		repaired = append(repaired, p)
		return ffmpeg.RepairResult{
			Success:  true,
			Messages: []config.Message{{Level: "ok", Text: "[完成!] 容器已修复"}},
		}
	}
	resAFF := downloader.Download("https://bilibili.com/video/BV1", downloader.DownloadConfig{
		Mode:       "a",
		VideoDir:   filepath.Join(tmp, "v"),
		AudioDir:   filepath.Join(tmp, "a"),
		CookiePath: filepath.Join(tmp, "c.txt"),
		YtDlp:      "yt-dlp",
		FFmpegBin:  "ffmpeg",
	})
	if !resAFF.Success || len(repaired) != 1 || repaired[0] != audioOut || !hasSubMsg(resAFF.Messages, "容器已修复") {
		t.Fatalf("expected repair invoked on %q, got repaired=%v res=%+v", audioOut, repaired, resAFF)
	}

	// 3. All mode without ffmpeg -> warns skip
	videoOut := filepath.Join(tmp, "v", "clip.mp4")
	downloader.RunCaptureFn = func([]string) (int, string, string) { return 0, videoOut, "" }
	downloader.RunInheritFn = func([]string) int {
		_ = os.MkdirAll(filepath.Dir(videoOut), 0o755)
		_ = os.WriteFile(videoOut, []byte{0}, 0o644)
		return 0
	}
	resAllNoFF := downloader.Download("https://bilibili.com/video/BV1", downloader.DownloadConfig{
		Mode:       "all",
		VideoDir:   filepath.Join(tmp, "v"),
		AudioDir:   filepath.Join(tmp, "a"),
		CookiePath: filepath.Join(tmp, "c.txt"),
		YtDlp:      "yt-dlp",
	})
	if !resAllNoFF.Success || !hasSubMsg(resAllNoFF.Messages, "跳过") {
		t.Fatalf("expected skip warning for mode=all without ffmpeg, got %+v", resAllNoFF)
	}

	// 4. All mode with ffmpeg -> invokes ExtractAudio
	downloader.ExtractFn = func(vPath, aDir, _ string) ffmpeg.ExtractResult {
		return ffmpeg.ExtractResult{
			Success: true,
			Messages: []config.Message{
				{Level: "info", Text: "[提取音频] clip"},
				{Level: "ok", Text: "[完成!] 容器已修复"},
			},
			AudioPath: filepath.Join(aDir, "clip.m4a"),
		}
	}
	resAllFF := downloader.Download("https://bilibili.com/video/BV1", downloader.DownloadConfig{
		Mode:       "all",
		VideoDir:   filepath.Join(tmp, "v"),
		AudioDir:   filepath.Join(tmp, "a"),
		CookiePath: filepath.Join(tmp, "c.txt"),
		YtDlp:      "yt-dlp",
		FFmpegBin:  "ffmpeg",
	})
	if !resAllFF.Success || !hasSubMsg(resAllFF.Messages, "提取音频") {
		t.Fatalf("expected audio extraction in mode=all with ffmpeg, got %+v", resAllFF)
	}
}

func TestFindYtDlp(t *testing.T) {
	resetDownloaderHooks(t)
	downloader.LookPathFn = func(string) (string, error) { return "/usr/bin/yt-dlp", nil }
	if got := downloader.FindYtDlp(); got != "/usr/bin/yt-dlp" {
		t.Fatalf("got %q", got)
	}
	downloader.LookPathFn = func(string) (string, error) { return "", errors.New("missing") }
	if got := downloader.FindYtDlp(); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
}

func TestDefaultRunCaptureAndInheritHelpers(t *testing.T) {
	switch os.Getenv("GO_WANT_DL_HELPER") {
	case "ok":
		_, _ = os.Stdout.WriteString("predicted.mp4\n")
		os.Exit(0)
	case "fail":
		_, _ = os.Stderr.WriteString("boom stderr\n")
		os.Exit(3)
	case "stream":
		_, _ = os.Stdout.WriteString("[download]  25.0% of 10.00MiB\r[download] 100% of 10.00MiB\r\n")
		os.Exit(0)
	}

	t.Setenv("GO_WANT_DL_HELPER", "ok")
	rc, out, _ := downloader.RunCaptureFn([]string{os.Args[0], "-test.run=TestDefaultRunCaptureAndInheritHelpers"})
	if rc != 0 || strings.TrimSpace(out) != "predicted.mp4" {
		t.Fatalf("capture ok mismatch: rc=%d out=%q", rc, out)
	}
	if rcInh := downloader.RunInheritFn([]string{os.Args[0], "-test.run=TestDefaultRunCaptureAndInheritHelpers"}); rcInh != 0 {
		t.Fatalf("inherit ok mismatch: rc=%d", rcInh)
	}

	t.Setenv("GO_WANT_DL_HELPER", "fail")
	rcFail, _, errOut := downloader.RunCaptureFn([]string{os.Args[0], "-test.run=TestDefaultRunCaptureAndInheritHelpers"})
	if rcFail != 3 || !strings.Contains(errOut, "boom stderr") {
		t.Fatalf("capture fail mismatch: rc=%d err=%q", rcFail, errOut)
	}
	if rcInhFail := downloader.RunInheritFn([]string{os.Args[0], "-test.run=TestDefaultRunCaptureAndInheritHelpers"}); rcInhFail != 3 {
		t.Fatalf("inherit fail mismatch: rc=%d", rcInhFail)
	}

	// Missing binary returns non-zero rc cleanly
	missing := filepath.Join(t.TempDir(), "no-such-ytdlp")
	if rcCap, _, _ := downloader.RunCaptureFn([]string{missing}); rcCap == 0 {
		t.Fatal("expected non-zero capture rc for missing binary")
	}
	if rcInh := downloader.RunInheritFn([]string{missing}); rcInh == 0 {
		t.Fatal("expected non-zero inherit rc for missing binary")
	}

	// Stream helper splits both \r and \r\n progress updates
	t.Setenv("GO_WANT_DL_HELPER", "stream")
	var streamed []string
	rcStream := downloader.RunStreamFn(nil, []string{os.Args[0], "-test.run=TestDefaultRunCaptureAndInheritHelpers"}, func(line string) {
		streamed = append(streamed, line)
	})
	if rcStream != 0 || len(streamed) != 2 || !strings.Contains(streamed[0], "25.0%") || !strings.Contains(streamed[1], "100%") {
		t.Fatalf("stream helper mismatch: rc=%d lines=%v", rcStream, streamed)
	}
	if rcStreamMissing := downloader.RunStreamFn(context.Background(), []string{missing}, nil); rcStreamMissing == 0 {
		t.Fatal("expected non-zero stream rc for missing binary")
	}

	// Download with OnProgress + cancelled context
	resetDownloaderHooks(t)
	tmp := t.TempDir()
	outFile := filepath.Join(tmp, "v.mp4")
	downloader.RunCaptureFn = func([]string) (int, string, string) { return 0, outFile, "" }
	ctx, cancel := context.WithCancel(context.Background())
	downloader.RunStreamFn = func(_ context.Context, args []string, onLine func(string)) int {
		if !slices.Contains(args, "--newline") {
			t.Fatalf("expected --newline in stream args: %v", args)
		}
		onLine("[download] 10.0%")
		cancel()
		return 130
	}
	resCancel := downloader.Download("https://bilibili.com/video/BV1", downloader.DownloadConfig{
		Mode:       "v",
		VideoDir:   tmp,
		AudioDir:   tmp,
		CookiePath: filepath.Join(tmp, "c.txt"),
		YtDlp:      "yt-dlp",
		Context:    ctx,
		OnProgress: func(string) {},
	})
	if resCancel.Success || !hasSubMsg(resCancel.Messages, "已取消") {
		t.Fatalf("expected cancelled download result, got %+v", resCancel)
	}
}
