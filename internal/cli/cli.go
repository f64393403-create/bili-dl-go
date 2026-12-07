// Package cli implements the command-line interface and interactive REPL for bili-dl.
//
// This package is the sole presentation/controller layer — the only package in
// the repository that calls ui.*. All logic packages (cookiesource, cookiestore,
// ffmpeg, downloader, settings) return structured result objects; this package
// translates their messages into terminal output via Emit.
//
// Configuration precedence (highest to lowest, per clig.dev §Configuration):
//  1. CLI flags (--proxy, -a, etc.)
//  2. config.toml in the config directory (or --config path)
//  3. Environment variables (HTTPS_PROXY/HTTP_PROXY for proxy; NO_COLOR for color)
//  4. Built-in defaults
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/cookiestore"
	"github.com/f64393403-create/bili-dl-go/internal/downloader"
	"github.com/f64393403-create/bili-dl-go/internal/paths"
	"github.com/f64393403-create/bili-dl-go/internal/settings"
	"github.com/f64393403-create/bili-dl-go/internal/toolchain"
	"github.com/f64393403-create/bili-dl-go/internal/ui"
	"github.com/f64393403-create/bili-dl-go/internal/webui"
)

// Injectable hooks for unit testing without network, subprocesses, or real TTYs.
var (
	Stdout            io.Writer = os.Stdout
	FindYtDlpFn                 = toolchain.FindYtDlp
	FindFFmpegFn                = toolchain.FindFFmpeg
	FindAria2cFn                = downloader.FindAria2c
	BootstrapYtDlpFn            = toolchain.BootstrapYtDlp
	BootstrapFFmpegFn           = toolchain.BootstrapFFmpeg
	UpdateDepsFn                = toolchain.UpdateAll
	RunWebUIFn                  = webui.Run
	EnsureDirFn                 = paths.EnsureDir
	EnsureCookieFn              = cookiestore.EnsureCookie
	BiliCookiePath              = cookiestore.BiliCookiePath
	DownloadFn                  = downloader.Download
	PromptFn                    = ui.Prompt
	DisableColorFn              = ui.DisableColor
	IsStdinTTY                  = defaultIsStdinTTY
	PrepareCookieFn             = PrepareCookie
	RunOnceFn                   = RunOnce
	MainImplFn                  = mainImpl
	BatchStagger                = 150 * time.Millisecond
)

var emitMu sync.Mutex

func defaultIsStdinTTY() bool {
	f, ok := ui.Stdin.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

var emitters = map[string]func(string){
	"info":  ui.Info,
	"ok":    ui.Ok,
	"warn":  ui.Warn,
	"error": ui.Error,
}

// Emit prints structured messages from domain modules through the matching ui function.
func Emit(messages []config.Message) {
	emitMu.Lock()
	defer emitMu.Unlock()
	for _, m := range messages {
		fn, ok := emitters[m.Level]
		if !ok {
			panic(fmt.Sprintf("unknown message level: %q", m.Level))
		}
		fn(m.Text)
	}
}

// Options holds merged runtime options after combining CLI flags, config.toml, and env vars.
type Options struct {
	Mode      string
	Proxy     string
	Insecure  bool
	Jobs      int
	CookieDir string
	VideoDir  string
	AudioDir  string
}

func loadSettings(configPath string) settings.Settings {
	path := configPath
	if path == "" {
		path = paths.ConfigFilePath()
	}
	cfg, err := settings.Load(path)
	if err != nil {
		ui.Warn(fmt.Sprintf("[警告] 配置文件 %s 解析失败: %v", path, err))
		ui.Warn("[警告] 忽略配置文件，使用命令行参数和默认值")
		return settings.Settings{}
	}
	return cfg
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

// MergeSettings merges CLI arguments, config.toml settings, and environment variables.
// Precedence: CLI flags > config.toml > env vars > built-in defaults.
func MergeSettings(args ParsedArgs, cfg settings.Settings) Options {
	mode := ""
	if args.Mode != nil && *args.Mode != "" {
		mode = *args.Mode
	} else if cfg.Mode != nil && *cfg.Mode != "" {
		mode = *cfg.Mode
	} else {
		mode = "all"
	}
	if !config.IsValidMode(mode) {
		mode = "all"
	}

	var proxy string
	switch {
	case args.Proxy != nil:
		proxy = *args.Proxy
	case cfg.Proxy != nil:
		// Preserves explicit proxy = "" from config.toml (blocks env fallback).
		proxy = *cfg.Proxy
	default:
		proxy = firstNonEmptyEnv("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy")
	}

	insecure := false
	if args.Insecure != nil {
		insecure = *args.Insecure
	} else if cfg.Insecure != nil {
		insecure = *cfg.Insecure
	}

	jobs := config.DefaultJobs
	if args.Jobs != nil {
		jobs = config.ClampJobs(*args.Jobs)
	} else if cfg.Jobs != nil {
		jobs = config.ClampJobs(*cfg.Jobs)
	}

	cookieDir := args.CookieDir
	if cookieDir == "" && cfg.CookieDir != nil {
		cookieDir = *cfg.CookieDir
	}
	videoDir := args.OutputDir
	if videoDir == "" && cfg.VideoDir != nil {
		videoDir = *cfg.VideoDir
	}
	audioDir := args.AudioDir
	if audioDir == "" && cfg.AudioDir != nil {
		audioDir = *cfg.AudioDir
	}

	return Options{
		Mode:      mode,
		Proxy:     proxy,
		Insecure:  insecure,
		Jobs:      jobs,
		CookieDir: cookieDir,
		VideoDir:  videoDir,
		AudioDir:  audioDir,
	}
}

// ReadBatchURLs reads URLs from a batch text file, skipping blank lines and # comments.
func ReadBatchURLs(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text := strings.ToValidUTF8(string(raw), "\uFFFD")
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var urls []string
	for _, line := range lines {
		stripped := strings.TrimSpace(line)
		if stripped != "" && !strings.HasPrefix(stripped, "#") {
			urls = append(urls, stripped)
		}
	}
	return urls, nil
}

// PrepareCookie ensures a valid Bilibili cookie is ready, printing setup instructions on failure.
func PrepareCookie(opts Options) bool {
	res := EnsureCookieFn(opts.CookieDir)
	Emit(res.Messages)
	if res.Ready {
		return true
	}

	baseDir := opts.CookieDir
	if baseDir == "" {
		baseDir = paths.ConfigDir()
	}
	fmt.Fprintln(ui.Stderr)
	ui.Error("[失败] 没有可用的 B 站 Cookie。")
	ui.Warn("  请先在浏览器登录 bilibili.com，然后导出或复制 Cookie（支持 Netscape 格式或请求头 key=value; ... 格式），")
	ui.Warn(fmt.Sprintf("  将保存的 .txt 文件（如 cookie.txt）放入以下目录：%s", baseDir))
	ui.Warn("  支持任意文件名，只要文件包含 B 站 Cookie 条目即可自动识别并转换。")
	fmt.Fprintln(ui.Stderr)
	return false
}

// RunOnce executes a single URL download and emits its result messages.
func RunOnce(opts Options, url, ytdlp, ffmpegBin string) bool {
	videoDir := opts.VideoDir
	if videoDir == "" {
		videoDir = paths.DefaultVideoDir()
	}
	audioDir := opts.AudioDir
	if audioDir == "" {
		audioDir = paths.DefaultAudioDir()
	}
	cfg := downloader.DownloadConfig{
		Mode:       opts.Mode,
		VideoDir:   videoDir,
		AudioDir:   audioDir,
		CookiePath: BiliCookiePath(opts.CookieDir),
		Proxy:      opts.Proxy,
		Insecure:   opts.Insecure,
		YtDlp:      ytdlp,
		FFmpegBin:  ffmpegBin,
		UseAria2c:  FindAria2cFn() != "",
	}
	if opts.Jobs > 1 {
		// Suppress interleaved raw progress bars across concurrent workers.
		cfg.OnProgress = func(string) {}
	} else {
		cfg.OnProgressEvent = NewCLIProgressReporter()
	}
	res := DownloadFn(url, cfg)
	if opts.Jobs <= 1 {
		ui.ClearStatusLine()
	}
	Emit(res.Messages)
	return res.Success
}

// NewCLIProgressReporter builds a stage-aware visual progress bar presenter:
//   - Interactive TTY: live single-line updating bar + stage completion checkmarks.
//   - Non-TTY / Skill / Log: clean stage transitions + 10% milestone bar snapshots.
func NewCLIProgressReporter() func(downloader.ProgressEvent) {
	nextMilestone := 0
	var hasActiveLine bool

	return func(ev downloader.ProgressEvent) {
		emitMu.Lock()
		defer emitMu.Unlock()

		isTTY := ui.IsStderrTTY()
		if ev.Stage != downloader.StageDownload {
			if ev.Done {
				if isTTY && hasActiveLine {
					ui.ClearStatusLine()
					hasActiveLine = false
				}
				detail := ev.Detail
				if detail == "" {
					detail = "完成"
				}
				ui.Info(fmt.Sprintf("  [%d/%d %s] ✓ %s", ev.StageIndex, ev.StageTotal, ev.StageLabel, detail))
			} else if isTTY {
				ui.StatusLine("  " + downloader.FormatTransferLine(ev))
				hasActiveLine = true
			}
			return
		}

		// Stage 3: byte-level download progress bar
		line := "  " + downloader.FormatTransferLine(ev)
		if isTTY {
			if ev.Done {
				ui.ClearStatusLine()
				hasActiveLine = false
				ui.Ok(line)
			} else {
				ui.StatusLine(line)
				hasActiveLine = true
			}
			return
		}

		// Non-TTY / agent skill output: emit clean visual bar every 10% milestone.
		pctInt := int(ev.Percent)
		if ev.Done {
			if nextMilestone <= 100 {
				ui.Info(line)
				nextMilestone = 110
			}
			return
		}
		if pctInt >= nextMilestone {
			ui.Info(line)
			nextMilestone = (pctInt/10 + 1) * 10
		}
	}
}

// BatchDownload downloads multiple URLs (sequentially when Jobs <= 1, or across a
// bounded worker pool when Jobs > 1), returning 0 if all succeed or 1 if any fail.
func BatchDownload(opts Options, urls []string, ytdlp, ffmpegBin string) int {
	total := len(urls)
	workers := config.ClampJobs(opts.Jobs)
	if workers > total {
		workers = total
	}
	if workers <= 1 {
		ui.Info(fmt.Sprintf("[批量] 共 %d 个链接", total))
		failures := 0
		for i, url := range urls {
			fmt.Fprintln(ui.Stderr)
			ui.Info(fmt.Sprintf("[批量] (%d/%d) %s", i+1, total, url))
			if !RunOnceFn(opts, url, ytdlp, ffmpegBin) {
				failures++
			}
		}
		fmt.Fprintln(ui.Stderr)
		if failures > 0 {
			ui.Warn(fmt.Sprintf("[批量] 完成: %d 成功, %d 失败", total-failures, failures))
			return 1
		}
		ui.Ok(fmt.Sprintf("[批量] 全部完成: %d 个链接", total))
		return 0
	}

	ui.Info(fmt.Sprintf("[批量] 共 %d 个链接 (并发: %d)", total, workers))
	type batchTask struct {
		idx int
		url string
	}
	taskCh := make(chan batchTask, total)
	for i, u := range urls {
		taskCh <- batchTask{idx: i + 1, url: u}
	}
	close(taskCh)

	var failures atomic.Int32
	var wg sync.WaitGroup
	workerOpts := opts
	workerOpts.Jobs = workers

	for w := 0; w < workers; w++ {
		wg.Add(1)
		stagger := time.Duration(w) * BatchStagger
		go func(delay time.Duration) {
			defer wg.Done()
			if delay > 0 {
				time.Sleep(delay)
			}
			for task := range taskCh {
				Emit([]config.Message{
					{Level: "info", Text: fmt.Sprintf("[批量] (%d/%d) %s", task.idx, total, task.url)},
				})
				if !RunOnceFn(workerOpts, task.url, ytdlp, ffmpegBin) {
					failures.Add(1)
				}
			}
		}(stagger)
	}
	wg.Wait()

	fmt.Fprintln(ui.Stderr)
	failCount := int(failures.Load())
	if failCount > 0 {
		ui.Warn(fmt.Sprintf("[批量] 完成: %d 成功, %d 失败", total-failCount, failCount))
		return 1
	}
	ui.Ok(fmt.Sprintf("[批量] 全部完成: %d 个链接", total))
	return 0
}

// REPL runs the interactive prompt loop until EOF or user enters "q".
func REPL(opts *Options, ytdlp, ffmpegBin string) int {
	fmt.Fprintf(ui.Stderr, "使用: %s\n", ytdlp)
	fmt.Fprintln(ui.Stderr)
	for {
		label := ui.ModeLabel(opts.Mode)
		raw, err := PromptFn(fmt.Sprintf("输入 B 站链接 (模式:%s | all/v/a 切换 | q 退出): ", label))
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			break
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if lower == "q" {
			break
		}
		if config.IsValidMode(lower) {
			opts.Mode = lower
			fmt.Fprintln(ui.Stderr)
			ui.Info(fmt.Sprintf("[模式] %s", ui.ModeLabel(opts.Mode)))
			fmt.Fprintln(ui.Stderr)
			continue
		}
		fmt.Fprintln(ui.Stderr)
		RunOnceFn(*opts, trimmed, ytdlp, ffmpegBin)
		fmt.Fprintln(ui.Stderr)
	}
	fmt.Fprintln(ui.Stderr)
	ui.Info("再见!")
	return 0
}

// Main is the top-level CLI entry point, catching unexpected panics with a friendly bug-report hint.
func Main(argv []string) (exitCode int) {
	defer func() {
		if r := recover(); r != nil {
			ui.Error(fmt.Sprintf("[错误] 发生未预期错误: %v", r))
			ui.Info("请将以上错误信息提交到 https://github.com/f64393403-create/bili-dl-go/issues")
			exitCode = 1
		}
	}()
	return MainImplFn(argv)
}

func mainImpl(argv []string) int {
	args, err := ParseArgs(argv)
	if err != nil {
		fmt.Fprintf(ui.Stderr, "bili-dl: error: %v\n", err)
		return 2
	}
	if args.ShowHelp {
		_, _ = io.WriteString(Stdout, FormatHelp())
		return 0
	}
	if args.ShowVersion {
		fmt.Fprintf(Stdout, "bili-dl %s\n", config.Version)
		return 0
	}

	// Handle --no-color before emitting any terminal messages (clig.dev §Output).
	if args.NoColor {
		DisableColorFn()
	}

	// Load config.toml and merge (CLI > config.toml > env vars > defaults).
	cfg := loadSettings(args.Config)
	opts := MergeSettings(args, cfg)

	// Launch desktop Web UI when --gui is passed.
	if args.GUI {
		if err := RunWebUIFn(webui.Config{
			ConfigPath:     args.Config,
			Mode:           opts.Mode,
			Jobs:           opts.Jobs,
			HasCLIJobs:     args.Jobs != nil,
			Proxy:          opts.Proxy,
			HasCLIProxy:    args.Proxy != nil,
			Insecure:       opts.Insecure,
			HasCLIInsecure: args.Insecure != nil,
			CookieDir:      opts.CookieDir,
			VideoDir:       opts.VideoDir,
			AudioDir:       opts.AudioDir,
		}); err != nil {
			ui.Error(fmt.Sprintf("[错误] 启动图形界面失败: %v", err))
			return 1
		}
		return 0
	}

	tcOpts := toolchain.Options{
		Proxy:    opts.Proxy,
		Insecure: opts.Insecure,
	}

	// Explicit managed dependency install/update mode.
	if args.UpdateDeps {
		res := UpdateDepsFn(tcOpts)
		Emit(res.Messages)
		if !res.Success {
			return 1
		}
		return 0
	}

	// External binary checks with automatic first-run bootstrap fallback.
	ytdlp := FindYtDlpFn()
	if ytdlp == "" {
		ytRes := BootstrapYtDlpFn(tcOpts, false)
		Emit(ytRes.Messages)
		ytdlp = ytRes.Path
	}
	if ytdlp == "" {
		ui.Error("[错误] 未能准备 yt-dlp，请检查网络连接（或配置 --proxy），也可手动安装 (pip install -U yt-dlp)")
		return 1
	}

	ffmpegBin := FindFFmpegFn()
	if ffmpegBin == "" {
		ffRes := BootstrapFFmpegFn(tcOpts, false)
		Emit(ffRes.Messages)
		ffmpegBin = ffRes.Path
		if ffmpegBin == "" && len(ffRes.Messages) == 0 {
			ui.Warn("[警告] 未找到 ffmpeg，将跳过音频提取与容器修复")
		}
	}

	cookieDir := opts.CookieDir
	if cookieDir == "" {
		cookieDir = paths.ConfigDir()
	}
	videoDir := opts.VideoDir
	if videoDir == "" {
		videoDir = paths.DefaultVideoDir()
	}
	audioDir := opts.AudioDir
	if audioDir == "" {
		audioDir = paths.DefaultAudioDir()
	}

	for _, dir := range []string{cookieDir, videoDir, audioDir} {
		if _, err := EnsureDirFn(dir); err != nil {
			ui.Error(fmt.Sprintf("[错误] 无法创建输出目录: %v", err))
			ui.Info("请检查路径权限或使用 --output-dir / --audio-dir 指定其他目录")
			return 1
		}
	}

	ui.Info("B 站视频下载工具")
	fmt.Fprintln(ui.Stderr)

	if !PrepareCookieFn(opts) {
		return 1
	}

	// Batch mode.
	if args.BatchFile != "" {
		if _, err := os.Stat(args.BatchFile); err != nil {
			ui.Error(fmt.Sprintf("[错误] 批量文件不存在: %s", args.BatchFile))
			return 1
		}
		urls, err := ReadBatchURLs(args.BatchFile)
		if err != nil {
			ui.Error(fmt.Sprintf("[错误] 无法读取批量文件: %v", err))
			return 1
		}
		if len(urls) == 0 {
			ui.Warn("[警告] 批量文件中没有有效 URL")
			return 0
		}
		ui.Info(fmt.Sprintf("使用: %s", ytdlp))
		ui.Info(fmt.Sprintf("模式: %s | 批量文件: %s", ui.ModeLabel(opts.Mode), args.BatchFile))
		fmt.Fprintln(ui.Stderr)
		return BatchDownload(opts, urls, ytdlp, ffmpegBin)
	}

	// Single-URL non-interactive mode.
	if args.URL != "" {
		ui.Info(fmt.Sprintf("使用: %s", ytdlp))
		ui.Info(fmt.Sprintf("模式: %s | URL: %s", ui.ModeLabel(opts.Mode), args.URL))
		fmt.Fprintln(ui.Stderr)
		ok := RunOnceFn(opts, args.URL, ytdlp, ffmpegBin)
		fmt.Fprintln(ui.Stderr)
		ui.Info("再见!")
		if ok {
			return 0
		}
		return 1
	}

	// Interactive REPL — only if stdin is a TTY (clig.dev §Interactivity).
	if !IsStdinTTY() {
		ui.Error("[错误] 非交互模式需要提供 URL 或 --batch-file 参数")
		ui.Info("用法: bili-dl <URL>  或  bili-dl --batch-file <FILE>")
		return 1
	}

	return REPL(&opts, ytdlp, ffmpegBin)
}
