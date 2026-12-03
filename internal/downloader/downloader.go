// Package downloader orchestrates two-phase yt-dlp downloads and audio post-processing.
//
// Common options are threaded explicitly via DownloadConfig so cookies/referer/proxy
// cannot be silently dropped (see AGENTS.md §2.1).
//
// Two-phase download:
//  1. "--print filename --skip-download" predicts the output file path.
//  2. The real download streams yt-dlp's progress bar directly to the terminal,
//     treating output file existence as ground truth and non-zero exit codes as
//     advisory warnings (see AGENTS.md §2.11).
//
// Pure logic — returns DownloadResult values and never calls ui functions directly.
package downloader

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/ffmpeg"
)

// Injectable hooks for unit testing without spawning real yt-dlp/ffmpeg processes.
var (
	LookPathFn    = exec.LookPath
	RunCaptureFn  = defaultRunCapture
	RunInheritFn  = defaultRunInherit
	RunStreamFn   = defaultRunStream
	RepairAudioFn = ffmpeg.RepairAudioContainer
	ExtractFn     = ffmpeg.ExtractAudio
)

// DownloadConfig bundles all parameters for a single download invocation.
type DownloadConfig struct {
	Mode       string
	VideoDir   string
	AudioDir   string
	CookiePath string
	Proxy      string
	Insecure   bool
	YtDlp      string
	FFmpegBin  string
	Referer    string
	Context    context.Context
	OnProgress func(line string)
}

// DownloadResult holds the outcome of a download + post-processing operation.
type DownloadResult struct {
	Success    bool
	Messages   []config.Message
	OutputPath string
}

// FindYtDlp locates yt-dlp on PATH, returning "" if not found.
func FindYtDlp() string {
	p, err := LookPathFn("yt-dlp")
	if err != nil {
		return ""
	}
	return p
}

func templateFor(mode, videoDir, audioDir string) string {
	if mode == "a" {
		return filepath.Join(audioDir, "%(title)s.%(ext)s")
	}
	return filepath.Join(videoDir, "%(title)s.%(ext)s")
}

func formatFor(mode string) string {
	if mode == "a" {
		return config.FmtAudio
	}
	return config.FmtAV
}

// CommonArgs builds the yt-dlp arguments shared by Phase 1 (predict) and Phase 2 (download).
func CommonArgs(cfg DownloadConfig) []string {
	referer := cfg.Referer
	if referer == "" {
		referer = config.Referer
	}
	args := []string{
		"--no-playlist",
		"--retries", "10",
		"--cookies", cfg.CookiePath,
		"--add-header", "Referer:" + referer,
	}
	if cfg.FFmpegBin != "" {
		args = append(args, "--ffmpeg-location", cfg.FFmpegBin)
	}
	if cfg.Proxy != "" {
		args = append(args, "--proxy", cfg.Proxy)
	}
	if cfg.Insecure {
		args = append(args, "--no-check-certificate")
	}
	return args
}

func defaultRunCapture(args []string) (int, string, string) {
	cmd := exec.Command(args[0], args[1:]...)
	hideConsoleWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	rc := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			rc = exitErr.ExitCode()
		} else {
			rc = 1
		}
	}
	return rc, decodeHostBytes(stdout.Bytes()), decodeHostBytes(stderr.Bytes())
}

func defaultRunInherit(args []string) int {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		return 1
	}
	return 0
}

func scanCRorLF(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	for i, b := range data {
		if b == '\n' {
			return i + 1, data[:i], nil
		}
		if b == '\r' {
			if i+1 < len(data) && data[i+1] == '\n' {
				return i + 2, data[:i], nil
			}
			if !atEOF && i+1 == len(data) {
				// Need one more byte to see whether \r\n follows.
				return 0, nil, nil
			}
			return i + 1, data[:i], nil
		}
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func defaultRunStream(ctx context.Context, args []string, onLine func(string)) int {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	hideConsoleWindow(cmd)

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return 1
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(pr)
		scanner.Split(scanCRorLF)
		scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(decodeHostBytes(scanner.Bytes()))
			if line != "" && onLine != nil {
				onLine(line)
			}
		}
	}()

	waitErr := cmd.Wait()
	_ = pw.Close()
	<-done
	_ = pr.Close()

	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			return exitErr.ExitCode()
		}
		return 1
	}
	return 0
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return t
		}
	}
	return ""
}

// Download executes a two-phase download for url and performs audio post-processing.
func Download(url string, cfg DownloadConfig) DownloadResult {
	ytdlp := cfg.YtDlp
	if ytdlp == "" {
		ytdlp = FindYtDlp()
	}
	if ytdlp == "" {
		return DownloadResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: "[错误] 未找到 yt-dlp，请先安装 (pip install -U yt-dlp)"},
			},
		}
	}

	common := CommonArgs(cfg)
	tmpl := templateFor(cfg.Mode, cfg.VideoDir, cfg.AudioDir)
	fmtSpec := formatFor(cfg.Mode)
	var merge []string
	if cfg.Mode != "a" {
		merge = []string{"--merge-output-format", "mp4"}
	}

	// Phase 1: predict output path (no download).
	p1Args := []string{ytdlp}
	p1Args = append(p1Args, common...)
	p1Args = append(p1Args, "--print", "filename", "--skip-download", "-f", fmtSpec)
	p1Args = append(p1Args, merge...)
	p1Args = append(p1Args, "-o", tmpl, url)

	p1RC, p1Out, p1Err := RunCaptureFn(p1Args)
	outPath := strings.TrimSpace(p1Out)
	if outPath == "" {
		hint := lastNonEmptyLine(p1Err)
		if hint == "" {
			hint = "yt-dlp 未能获取视频信息"
		}
		return DownloadResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 无法获取视频信息: %s", hint)},
			},
		}
	}

	var predictWarn []config.Message
	if p1RC != 0 {
		predictWarn = append(predictWarn, config.Message{
			Level: "warn",
			Text:  fmt.Sprintf("[警告] yt-dlp 退出码 %d（predict 非零，但路径已获取）", p1RC),
		})
	}

	// Phase 2: real download (inherit stdio in CLI mode; stream progress lines in GUI mode).
	p2Args := []string{ytdlp}
	p2Args = append(p2Args, common...)
	if cfg.OnProgress != nil {
		p2Args = append(p2Args, "--newline", "--progress")
	}
	p2Args = append(p2Args, "-f", fmtSpec)
	p2Args = append(p2Args, merge...)
	p2Args = append(p2Args, "-o", tmpl, url)

	var p2RC int
	if cfg.OnProgress != nil {
		p2RC = RunStreamFn(cfg.Context, p2Args, cfg.OnProgress)
	} else {
		p2RC = RunInheritFn(p2Args)
	}
	if cfg.Context != nil && cfg.Context.Err() != nil {
		return DownloadResult{
			Success: false,
			Messages: []config.Message{
				{Level: "warn", Text: "[已取消] 下载任务已中止"},
			},
		}
	}
	if _, err := os.Stat(outPath); err != nil {
		return DownloadResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: "[失败] 下载未完成 — 请查看上方 yt-dlp 输出获取详细错误信息"},
			},
		}
	}

	// Post-processing.
	if cfg.Mode == "a" {
		msgs := append([]config.Message{}, predictWarn...)
		msgs = append(msgs, config.Message{Level: "ok", Text: fmt.Sprintf("[完成!] 音频: %s", outPath)})
		if p2RC != 0 {
			msgs = append(msgs, config.Message{
				Level: "warn",
				Text:  fmt.Sprintf("[警告] yt-dlp 退出码 %d（非零，但文件已生成）", p2RC),
			})
		}
		if cfg.FFmpegBin != "" {
			repair := RepairAudioFn(outPath, cfg.FFmpegBin)
			msgs = append(msgs, repair.Messages...)
		} else {
			msgs = append(msgs, config.Message{Level: "warn", Text: "[跳过] ffmpeg 不可用，跳过容器修复"})
		}
		return DownloadResult{Success: true, Messages: msgs, OutputPath: outPath}
	}

	// Mode "all" or "v" — video path.
	videoMsgs := append([]config.Message{}, predictWarn...)
	videoMsgs = append(videoMsgs, config.Message{Level: "ok", Text: fmt.Sprintf("[完成!] 视频: %s", outPath)})
	if p2RC != 0 {
		videoMsgs = append(videoMsgs, config.Message{
			Level: "warn",
			Text:  fmt.Sprintf("[警告] yt-dlp 退出码 %d（非零，但文件已生成）", p2RC),
		})
	}
	if cfg.Mode == "all" && cfg.FFmpegBin != "" {
		extract := ExtractFn(outPath, cfg.AudioDir, cfg.FFmpegBin)
		videoMsgs = append(videoMsgs, extract.Messages...)
	} else if cfg.Mode == "all" {
		videoMsgs = append(videoMsgs, config.Message{Level: "warn", Text: "[跳过] ffmpeg 不可用，跳过音频提取"})
	}
	return DownloadResult{Success: true, Messages: videoMsgs, OutputPath: outPath}
}
