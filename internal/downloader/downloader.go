// Package downloader orchestrates single-pass yt-dlp downloads, transport
// acceleration (concurrent fragments, ranged HTTP chunking, optional aria2c
// multi-connection splitting), and audio post-processing.
//
// Single-pass download:
//   - "--no-simulate --print-to-file before_dl:filename <tmp> --print-to-file after_move:filepath <tmp>"
//     captures the exact final output path in a single yt-dlp invocation without
//     redundant webpage/WBI/playurl round-trips or PyInstaller cold starts.
//   - Output file existence on disk remains ground truth; non-zero yt-dlp exit
//     codes are downgraded to advisory warnings when the artifact exists.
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
	"strconv"
	"strings"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/ffmpeg"
)

// Injectable hooks for unit testing without spawning real yt-dlp/ffmpeg processes.
var (
	LookPathFn         = exec.LookPath
	RunCaptureFn       = defaultRunCapture
	RunInheritFn       = defaultRunInherit
	RunStreamFn        = defaultRunStream
	RepairAudioFn      = ffmpeg.RepairAudioContainer
	ExtractFn          = ffmpeg.ExtractAudio
	MuxMP4Fn           = ffmpeg.MuxVideoAudio
	RemuxAudioStreamFn = ffmpeg.RemuxAudioToM4A
	TurboDownloadFn    = defaultTurboDownload
)

// DownloadConfig bundles all parameters for a single download invocation.
type DownloadConfig struct {
	Mode            string
	VideoDir        string
	AudioDir        string
	CookiePath      string
	Proxy           string
	Insecure        bool
	YtDlp           string
	FFmpegBin       string
	UseAria2c       bool
	DisableTurbo    bool
	DisableMirrors  bool
	TurboStreams    int
	TurboChunkSize  int64
	Referer         string
	Context         context.Context
	OnProgress      func(line string)
	OnProgressEvent func(ev ProgressEvent)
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

// FindAria2c locates aria2c on PATH for multi-connection Range acceleration,
// returning "" if not installed.
func FindAria2c() string {
	p, err := LookPathFn("aria2c")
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

func isSOCKSProxy(proxy string) bool {
	p := strings.ToLower(strings.TrimSpace(proxy))
	return strings.HasPrefix(p, "socks")
}

// CommonArgs builds the yt-dlp arguments including Bilibili headers, cookies,
// concurrent fragment fetching, and either aria2c multi-connection splitting
// (for non-SOCKS proxies) or ranged HTTP chunking.
func CommonArgs(cfg DownloadConfig) []string {
	referer := cfg.Referer
	if referer == "" {
		referer = config.Referer
	}
	args := []string{
		"--no-playlist",
		"--retries", "10",
		"--fragment-retries", "10",
		"--concurrent-fragments", strconv.Itoa(config.ConcurrentFragments),
		"--cookies", cfg.CookiePath,
		"--add-header", "Referer:" + referer,
	}
	if cfg.UseAria2c && !isSOCKSProxy(cfg.Proxy) {
		args = append(args,
			"--downloader", "aria2c",
			"--downloader-args", config.Aria2cDownloaderArgs,
		)
	} else {
		args = append(args,
			"--buffer-size", config.HTTPBufferSize,
			"--http-chunk-size", config.HTTPChunkSize,
		)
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

// Download executes a Bilibili download for url using the native Go multi-stream
// HTTP/2 Range + CDN mirror racing engine (falling back automatically to yt-dlp
// for non-standard URLs) and performs zero-loss audio post-processing.
func Download(url string, cfg DownloadConfig) DownloadResult {
	if !cfg.DisableTurbo && TurboDownloadFn != nil {
		if res, handled := TurboDownloadFn(url, cfg); handled {
			return res
		}
	}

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

	tmpFile, err := os.CreateTemp("", "bili-dl-path-*.txt")
	if err != nil {
		return DownloadResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[错误] 无法创建临时路径记录文件: %v", err)},
			},
		}
	}
	pathFile := tmpFile.Name()
	_ = tmpFile.Close()
	defer func() { _ = os.Remove(pathFile) }()

	// Escape % -> %% so yt-dlp does not evaluate output templates in the temp path.
	escapedPathFile := strings.ReplaceAll(pathFile, "%", "%%")

	common := CommonArgs(cfg)
	tmpl := templateFor(cfg.Mode, cfg.VideoDir, cfg.AudioDir)
	fmtSpec := formatFor(cfg.Mode)
	var merge []string
	if cfg.Mode != "a" {
		merge = []string{"--merge-output-format", "mp4"}
	}

	dlArgs := []string{ytdlp}
	dlArgs = append(dlArgs, common...)
	dlArgs = append(dlArgs,
		"--no-simulate",
		"--print-to-file", "before_dl:filename", escapedPathFile,
		"--print-to-file", "after_move:filepath", escapedPathFile,
	)
	if cfg.OnProgress != nil {
		dlArgs = append(dlArgs, "--newline", "--progress")
	}
	dlArgs = append(dlArgs, "-f", fmtSpec)
	dlArgs = append(dlArgs, merge...)
	dlArgs = append(dlArgs, "-o", tmpl, url)

	var rc int
	var lastLine, lastErrLine string
	if cfg.OnProgress != nil {
		rc = RunStreamFn(cfg.Context, dlArgs, func(line string) {
			lastLine = line
			if strings.Contains(line, "ERROR:") {
				lastErrLine = line
			}
			cfg.OnProgress(line)
		})
	} else {
		rc = RunInheritFn(dlArgs)
	}

	if cfg.Context != nil && cfg.Context.Err() != nil {
		return DownloadResult{
			Success: false,
			Messages: []config.Message{
				{Level: "warn", Text: "[已取消] 下载任务已中止"},
			},
		}
	}

	var outPath string
	if rawPathBytes, readErr := os.ReadFile(pathFile); readErr == nil && len(rawPathBytes) > 0 {
		outPath = lastNonEmptyLine(decodeHostBytes(rawPathBytes))
	}

	if outPath == "" {
		hint := lastErrLine
		if hint == "" {
			hint = lastLine
		}
		if hint == "" {
			hint = "请查看上方 yt-dlp 输出获取详细错误信息"
		}
		return DownloadResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 无法获取视频信息: %s", hint)},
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
		var msgs []config.Message
		msgs = append(msgs, config.Message{Level: "ok", Text: fmt.Sprintf("[完成!] 音频: %s", outPath)})
		if rc != 0 {
			msgs = append(msgs, config.Message{
				Level: "warn",
				Text:  fmt.Sprintf("[警告] yt-dlp 退出码 %d（非零，但文件已生成）", rc),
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
	var videoMsgs []config.Message
	videoMsgs = append(videoMsgs, config.Message{Level: "ok", Text: fmt.Sprintf("[完成!] 视频: %s", outPath)})
	if rc != 0 {
		videoMsgs = append(videoMsgs, config.Message{
			Level: "warn",
			Text:  fmt.Sprintf("[警告] yt-dlp 退出码 %d（非零，但文件已生成）", rc),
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
