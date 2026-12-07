package cli_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/f64393403-create/bili-dl-go/internal/cli"
	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/cookiestore"
	"github.com/f64393403-create/bili-dl-go/internal/downloader"
	"github.com/f64393403-create/bili-dl-go/internal/paths"
	"github.com/f64393403-create/bili-dl-go/internal/settings"
	"github.com/f64393403-create/bili-dl-go/internal/toolchain"
	"github.com/f64393403-create/bili-dl-go/internal/ui"
	"github.com/f64393403-create/bili-dl-go/internal/webui"
)

func setupCLI(t *testing.T) (*bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	origStdout := cli.Stdout
	origStderr := ui.Stderr
	origFindYt := cli.FindYtDlpFn
	origFindFF := cli.FindFFmpegFn
	origFindA2 := cli.FindAria2cFn
	origStagger := cli.BatchStagger
	origBootYt := cli.BootstrapYtDlpFn
	origBootFF := cli.BootstrapFFmpegFn
	origUpdateDeps := cli.UpdateDepsFn
	origRunWebUI := cli.RunWebUIFn
	origEnsureDir := cli.EnsureDirFn
	origEnsureCookie := cli.EnsureCookieFn
	origCookiePath := cli.BiliCookiePath
	origDownload := cli.DownloadFn
	origPrompt := cli.PromptFn
	origDisableColor := cli.DisableColorFn
	origIsStdinTTY := cli.IsStdinTTY
	origPrepare := cli.PrepareCookieFn
	origRunOnce := cli.RunOnceFn
	origMainImpl := cli.MainImplFn
	origHome := paths.HomeDir

	tmpHome := t.TempDir()
	paths.HomeDir = func() string { return tmpHome }
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpHome, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmpHome, ".local", "share"))
	t.Setenv("XDG_DOWNLOAD_DIR", filepath.Join(tmpHome, "Downloads"))
	t.Setenv("APPDATA", filepath.Join(tmpHome, "AppData"))
	t.Setenv("LOCALAPPDATA", filepath.Join(tmpHome, "LocalAppData"))

	// Default offline stubs so unit tests never make live GitHub requests.
	cli.BootstrapYtDlpFn = func(toolchain.Options, bool) toolchain.ToolResult {
		return toolchain.ToolResult{}
	}
	cli.BootstrapFFmpegFn = func(toolchain.Options, bool) toolchain.ToolResult {
		return toolchain.ToolResult{}
	}

	var outBuf, errBuf bytes.Buffer
	cli.Stdout = &outBuf
	ui.Stderr = &errBuf
	ui.ResetState()
	ui.IsStderrTTY = func() bool { return false }

	t.Cleanup(func() {
		cli.Stdout = origStdout
		ui.Stderr = origStderr
		cli.FindYtDlpFn = origFindYt
		cli.FindFFmpegFn = origFindFF
		cli.FindAria2cFn = origFindA2
		cli.BatchStagger = origStagger
		cli.BootstrapYtDlpFn = origBootYt
		cli.BootstrapFFmpegFn = origBootFF
		cli.UpdateDepsFn = origUpdateDeps
		cli.RunWebUIFn = origRunWebUI
		cli.EnsureDirFn = origEnsureDir
		cli.EnsureCookieFn = origEnsureCookie
		cli.BiliCookiePath = origCookiePath
		cli.DownloadFn = origDownload
		cli.PromptFn = origPrompt
		cli.DisableColorFn = origDisableColor
		cli.IsStdinTTY = origIsStdinTTY
		cli.PrepareCookieFn = origPrepare
		cli.RunOnceFn = origRunOnce
		cli.MainImplFn = origMainImpl
		paths.HomeDir = origHome
		ui.ResetState()
	})

	return &outBuf, &errBuf
}

func ptr[T any](v T) *T { return &v }

func TestParseArgsAllFlagsAndErrors(t *testing.T) {
	a, err := cli.ParseArgs(nil)
	if err != nil || a.Mode != nil || a.URL != "" {
		t.Fatalf("unexpected empty parse result: %+v, %v", a, err)
	}

	if a, err := cli.ParseArgs([]string{"-v", "https://bilibili.com/video/BV123"}); err != nil || *a.Mode != "v" {
		t.Fatalf("video mode failed: %+v, %v", a, err)
	}
	if a, err := cli.ParseArgs([]string{"https://bilibili.com/video/BV123", "-a"}); err != nil || *a.Mode != "a" || a.URL != "https://bilibili.com/video/BV123" {
		t.Fatalf("trailing flag parse failed: %+v, %v", a, err)
	}
	if a, err := cli.ParseArgs([]string{"--all", "https://x"}); err != nil || *a.Mode != "all" {
		t.Fatalf("--all failed: %+v, %v", a, err)
	}
	if _, err := cli.ParseArgs([]string{"-v", "-a", "https://x"}); err == nil {
		t.Fatal("expected mutual exclusion error for -v -a")
	}

	full, err := cli.ParseArgs([]string{
		"-k",
		"--no-color",
		"--update-deps",
		"--proxy", "http://127.0.0.1:7890",
		"--cookie-dir=/tmp/cookies",
		"--output-dir", "/tmp/videos",
		"--audio-dir", "/tmp/audio",
		"--config", "/tmp/cfg.toml",
		"--batch-file", "/tmp/urls.txt",
		"https://www.bilibili.com/video/BV1xx411c7mD",
	})
	if err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if full.Insecure == nil || !*full.Insecure || !full.NoColor || !full.UpdateDeps {
		t.Fatalf("bool flags mismatch: %+v", full)
	}
	if full.Proxy == nil || *full.Proxy != "http://127.0.0.1:7890" {
		t.Fatalf("proxy mismatch: %+v", full)
	}
	if full.CookieDir != "/tmp/cookies" || full.OutputDir != "/tmp/videos" || full.AudioDir != "/tmp/audio" {
		t.Fatalf("dir flags mismatch: %+v", full)
	}
	if full.Config != "/tmp/cfg.toml" || full.BatchFile != "/tmp/urls.txt" {
		t.Fatalf("file flags mismatch: %+v", full)
	}

	// Long aliases & -- end-of-options
	if a, err := cli.ParseArgs([]string{"--video", "--insecure", "--", "https://bili/x"}); err != nil || *a.Mode != "v" || !*a.Insecure || a.URL != "https://bili/x" {
		t.Fatalf("long aliases failed: %+v, %v", a, err)
	}
	if a, err := cli.ParseArgs([]string{"--audio"}); err != nil || *a.Mode != "a" {
		t.Fatalf("--audio failed: %+v, %v", a, err)
	}
	if a, err := cli.ParseArgs([]string{"-h"}); err != nil || !a.ShowHelp {
		t.Fatalf("-h failed: %+v, %v", a, err)
	}
	if a, err := cli.ParseArgs([]string{"--version"}); err != nil || !a.ShowVersion {
		t.Fatalf("--version failed: %+v, %v", a, err)
	}

	// Error branches
	for _, bad := range [][]string{
		{"--unknown"},
		{"-z"},
		{"--proxy"},
		{"--jobs"},
		{"--jobs=0"},
		{"-j", "abc"},
		{"--all=yes"},
		{"url1", "url2"},
	} {
		if _, err := cli.ParseArgs(bad); err == nil {
			t.Fatalf("expected error for %v", bad)
		}
	}

	if a, err := cli.ParseArgs([]string{"-j3", "--jobs=99"}); err != nil || a.Jobs == nil || *a.Jobs != config.MaxJobs {
		t.Fatalf("expected clamped jobs=%d, got %+v, %v", config.MaxJobs, a, err)
	}
}

func TestHelpAndVersionFlags(t *testing.T) {
	outBuf, errBuf := setupCLI(t)
	if rc := cli.Main([]string{"-V"}); rc != 0 {
		t.Fatalf("expected 0 for -V, got %d", rc)
	}
	if !strings.Contains(outBuf.String(), "bili-dl "+config.Version) || errBuf.Len() != 0 {
		t.Fatalf("-V output mismatch: out=%q err=%q", outBuf.String(), errBuf.String())
	}

	outBuf.Reset()
	if rc := cli.Main([]string{"--help"}); rc != 0 {
		t.Fatalf("expected 0 for --help, got %d", rc)
	}
	help := outBuf.String()
	if !strings.Contains(strings.ToLower(help), "examples:") || !strings.Contains(help, "github.com/f64393403-create/bili-dl-go/issues") {
		t.Fatalf("help missing examples or issues link: %q", help)
	}

	// Invalid flag returns exit code 2
	if rc := cli.Main([]string{"-v", "-a"}); rc != 2 {
		t.Fatalf("expected exit code 2 on mutually exclusive flags, got %d", rc)
	}
}

func TestMergeSettingsPrecedenceAndProxyBlocking(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")

	// 1. CLI overrides config
	args, _ := cli.ParseArgs([]string{"-a", "--proxy", "http://cli:8080"})
	cfg := settings.Settings{
		Mode:     ptr("v"),
		Proxy:    ptr("http://config:7890"),
		Insecure: ptr(true),
		VideoDir: ptr("/cfg/v"),
	}
	opts := cli.MergeSettings(args, cfg)
	if opts.Mode != "a" || opts.Proxy != "http://cli:8080" || !opts.Insecure || opts.VideoDir != "/cfg/v" {
		t.Fatalf("CLI override failed: %+v", opts)
	}

	// 2. Config provides defaults
	emptyArgs, _ := cli.ParseArgs(nil)
	opts2 := cli.MergeSettings(emptyArgs, settings.Settings{
		Mode:      ptr("a"),
		Proxy:     ptr("http://config:7890"),
		Insecure:  ptr(true),
		CookieDir: ptr("/cfg/cookies"),
	})
	if opts2.Mode != "a" || opts2.Proxy != "http://config:7890" || !opts2.Insecure || opts2.CookieDir != "/cfg/cookies" {
		t.Fatalf("config defaults failed: %+v", opts2)
	}

	// 3. Built-in defaults + invalid mode fallback
	bogusArgs := cli.ParsedArgs{Mode: ptr("bogus")}
	opts3 := cli.MergeSettings(bogusArgs, settings.Settings{})
	if opts3.Mode != "all" || opts3.Proxy != "" || opts3.Insecure || opts3.CookieDir != "" {
		t.Fatalf("defaults/fallback failed: %+v", opts3)
	}

	// 4. Env proxy uppercase & lowercase + config override + explicit empty proxy blocking env
	t.Setenv("https_proxy", "http://lower:9999")
	if got := cli.MergeSettings(emptyArgs, settings.Settings{}).Proxy; got != "http://lower:9999" {
		t.Fatalf("lowercase https_proxy failed: %q", got)
	}
	t.Setenv("HTTPS_PROXY", "http://env:9999")
	if got := cli.MergeSettings(emptyArgs, settings.Settings{}).Proxy; got != "http://env:9999" {
		t.Fatalf("HTTPS_PROXY failed: %q", got)
	}
	if got := cli.MergeSettings(emptyArgs, settings.Settings{Proxy: ptr("http://cfg:7890")}).Proxy; got != "http://cfg:7890" {
		t.Fatalf("config should beat env, got %q", got)
	}
	if got := cli.MergeSettings(emptyArgs, settings.Settings{Proxy: ptr("")}).Proxy; got != "" {
		t.Fatalf("proxy=\"\" in config must block env fallback, got %q", got)
	}
}

func TestMainDependencyAndDirectoryChecks(t *testing.T) {
	outBuf, errBuf := setupCLI(t)

	// 1. Missing yt-dlp -> exit 1
	cli.FindYtDlpFn = func() string { return "" }
	if rc := cli.Main(nil); rc != 1 {
		t.Fatalf("expected 1 when yt-dlp missing, got %d", rc)
	}

	// 2. Missing ffmpeg -> warns to stderr (stdout stays empty)
	errBuf.Reset()
	cli.FindYtDlpFn = func() string { return "yt-dlp" }
	cli.FindFFmpegFn = func() string { return "" }
	cli.PrepareCookieFn = func(cli.Options) bool { return false }
	if rc := cli.Main(nil); rc != 1 {
		t.Fatalf("expected 1 when cookie missing, got %d", rc)
	}
	if !strings.Contains(errBuf.String(), "ffmpeg") || outBuf.Len() != 0 {
		t.Fatalf("expected ffmpeg warning on stderr only, out=%q err=%q", outBuf.String(), errBuf.String())
	}

	// 3. EnsureDir failure -> exit 1
	cli.FindFFmpegFn = func() string { return "ffmpeg" }
	cli.EnsureDirFn = func(string) (string, error) { return "", errors.New("permission denied") }
	if rc := cli.Main(nil); rc != 1 {
		t.Fatalf("expected 1 on EnsureDir error, got %d", rc)
	}
}

func TestMainConfigLoadingNonInteractiveAndBatch(t *testing.T) {
	_, errBuf := setupCLI(t)
	tmp := t.TempDir()

	cli.FindYtDlpFn = func() string { return "yt-dlp" }
	cli.FindFFmpegFn = func() string { return "ffmpeg" }
	cli.PrepareCookieFn = func(cli.Options) bool { return true }

	// 1. Config file + malformed TOML warning
	badCfg := filepath.Join(tmp, "bad.toml")
	_ = os.WriteFile(badCfg, []byte("mode = \n"), 0o644)
	cli.RunOnceFn = func(cli.Options, string, string, string) bool { return true }
	if rc := cli.Main([]string{"--config", badCfg, "https://bilibili.com/video/BV1"}); rc != 0 {
		t.Fatalf("expected 0 with malformed config fallback, got %d", rc)
	}
	if !strings.Contains(errBuf.String(), "解析失败") {
		t.Fatalf("expected malformed TOML warning, got %q", errBuf.String())
	}

	// 2. Valid config file applied + single URL failure exit code
	goodCfg := filepath.Join(tmp, "good.toml")
	_ = os.WriteFile(goodCfg, []byte("mode = \"a\"\nproxy = \"http://cfg:7890\"\n"), 0o644)
	var captured cli.Options
	cli.RunOnceFn = func(o cli.Options, _ string, _, _ string) bool {
		captured = o
		return false
	}
	if rc := cli.Main([]string{"--config", goodCfg, "https://bilibili.com/video/BV1"}); rc != 1 {
		t.Fatalf("expected 1 when RunOnce fails, got %d", rc)
	}
	if captured.Mode != "a" || captured.Proxy != "http://cfg:7890" {
		t.Fatalf("config not applied: %+v", captured)
	}

	// 3. Batch download: missing file, empty file, all succeed, partial failure
	if rc := cli.Main([]string{"--batch-file", filepath.Join(tmp, "nope.txt")}); rc != 1 {
		t.Fatalf("expected 1 on missing batch file, got %d", rc)
	}

	emptyBatch := filepath.Join(tmp, "empty.txt")
	_ = os.WriteFile(emptyBatch, []byte("# comment\n\n"), 0o644)
	if rc := cli.Main([]string{"--batch-file", emptyBatch}); rc != 0 {
		t.Fatalf("expected 0 on empty batch file, got %d", rc)
	}

	batchFile := filepath.Join(tmp, "urls.txt")
	_ = os.WriteFile(batchFile, []byte("# hdr\nhttps://bili/1\n  https://bili/2  \n"), 0o644)
	errBuf.Reset()
	cli.RunOnceFn = func(cli.Options, string, string, string) bool { return true }
	if rc := cli.Main([]string{"--batch-file", batchFile}); rc != 0 {
		t.Fatalf("expected 0 when all batch URLs succeed, got %d", rc)
	}
	if !strings.Contains(errBuf.String(), "2 个链接") || !strings.Contains(errBuf.String(), "全部完成") {
		t.Fatalf("unexpected batch output: %q", errBuf.String())
	}

	errBuf.Reset()
	calls := 0
	cli.RunOnceFn = func(cli.Options, string, string, string) bool {
		calls++
		return calls == 1
	}
	if rc := cli.Main([]string{"--batch-file", batchFile}); rc != 1 {
		t.Fatalf("expected 1 on partial batch failure, got %d", rc)
	}
	if !strings.Contains(errBuf.String(), "1 成功") || !strings.Contains(errBuf.String(), "1 失败") {
		t.Fatalf("unexpected partial failure summary: %q", errBuf.String())
	}

	// 4. Parallel batch download (-j 2)
	errBuf.Reset()
	cli.BatchStagger = 0
	var parCalls atomic.Int32
	cli.RunOnceFn = func(o cli.Options, _ string, _, _ string) bool {
		if o.Jobs != 2 {
			t.Errorf("expected worker Jobs=2, got %d", o.Jobs)
		}
		return parCalls.Add(1) == 1
	}
	if rc := cli.Main([]string{"-j", "2", "--batch-file", batchFile}); rc != 1 {
		t.Fatalf("expected 1 on parallel partial failure, got %d", rc)
	}
	if parCalls.Load() != 2 || !strings.Contains(errBuf.String(), "并发: 2") {
		t.Fatalf("unexpected parallel batch summary: calls=%d out=%q", parCalls.Load(), errBuf.String())
	}
}

func TestTTYGuardNoColorREPLAndPanicGuard(t *testing.T) {
	_, errBuf := setupCLI(t)
	cli.FindYtDlpFn = func() string { return "yt-dlp" }
	cli.FindFFmpegFn = func() string { return "ffmpeg" }
	cli.PrepareCookieFn = func(cli.Options) bool { return true }

	// 1. Non-TTY stdin + no URL -> error exit 1
	cli.IsStdinTTY = func() bool { return false }
	if rc := cli.Main(nil); rc != 1 {
		t.Fatalf("expected 1 when stdin is not TTY and no URL passed, got %d", rc)
	}

	// 2. TTY stdin + --no-color + REPL mode switch, blank lines, URL download, and quit
	cli.IsStdinTTY = func() bool { return true }
	noColorCalled := false
	cli.DisableColorFn = func() { noColorCalled = true }
	var downloaded []string
	cli.RunOnceFn = func(o cli.Options, url, _, _ string) bool {
		downloaded = append(downloaded, o.Mode+":"+url)
		return true
	}
	inputs := []string{"", "   ", "a", "https://bilibili.com/video/BV1", "q"}
	idx := 0
	cli.PromptFn = func(string) (string, error) {
		if idx >= len(inputs) {
			return "", io.EOF
		}
		v := inputs[idx]
		idx++
		return v, nil
	}
	if rc := cli.Main([]string{"--no-color"}); rc != 0 {
		t.Fatalf("expected 0 from REPL, got %d", rc)
	}
	if !noColorCalled {
		t.Fatal("expected --no-color to invoke DisableColorFn")
	}
	if len(downloaded) != 1 || downloaded[0] != "a:https://bilibili.com/video/BV1" {
		t.Fatalf("unexpected REPL downloads: %v", downloaded)
	}

	// 3. REPL EOF exits cleanly with 0
	cli.PromptFn = func(string) (string, error) { return "", io.EOF }
	if rc := cli.Main(nil); rc != 0 {
		t.Fatalf("expected 0 on REPL EOF, got %d", rc)
	}

	// 4. Emit, PrepareCookie, RunOnce direct unit tests
	errBuf.Reset()
	cli.Emit([]config.Message{
		{Level: "info", Text: "i-msg"},
		{Level: "ok", Text: "o-msg"},
		{Level: "warn", Text: "w-msg"},
		{Level: "error", Text: "e-msg"},
	})
	for _, want := range []string{"i-msg", "o-msg", "w-msg", "e-msg"} {
		if !strings.Contains(errBuf.String(), want) {
			t.Fatalf("missing %q in Emit output", want)
		}
	}

	errBuf.Reset()
	cli.EnsureCookieFn = func(string) cookiestore.EnsureResult {
		return cookiestore.EnsureResult{Ready: false}
	}
	if cli.PrepareCookie(cli.Options{}) {
		t.Fatal("expected PrepareCookie false")
	}
	if !strings.Contains(errBuf.String(), "没有可用的") || !strings.Contains(errBuf.String(), ".txt") {
		t.Fatalf("PrepareCookie help block missing: %q", errBuf.String())
	}

	cli.EnsureCookieFn = func(string) cookiestore.EnsureResult {
		return cookiestore.EnsureResult{Ready: true, Messages: []config.Message{{Level: "ok", Text: "ok"}}}
	}
	if !cli.PrepareCookie(cli.Options{}) {
		t.Fatal("expected PrepareCookie true")
	}

	cli.BiliCookiePath = func(string) string { return "/c" }
	var dlURL string
	cli.DownloadFn = func(url string, _ downloader.DownloadConfig) downloader.DownloadResult {
		dlURL = url
		return downloader.DownloadResult{Success: true, Messages: []config.Message{{Level: "ok", Text: "done"}}}
	}
	if !cli.RunOnce(cli.Options{Mode: "all"}, "https://x", "yt-dlp", "ffmpeg") || dlURL != "https://x" {
		t.Fatalf("RunOnce failed, dlURL=%q", dlURL)
	}

	// 5. Top-level panic wrapper catches unexpected errors and prints issues URL
	errBuf.Reset()
	cli.MainImplFn = func([]string) int { panic("boom") }
	if rc := cli.Main(nil); rc != 1 {
		t.Fatalf("expected 1 on unexpected panic, got %d", rc)
	}
	if !strings.Contains(errBuf.String(), "未预期") || !strings.Contains(errBuf.String(), "github.com/f64393403-create/bili-dl-go/issues") {
		t.Fatalf("missing friendly panic wrapper output: %q", errBuf.String())
	}
}

func TestAutoBootstrapAndUpdateDepsInMain(t *testing.T) {
	_, errBuf := setupCLI(t)

	// 1. --update-deps forwards proxy/insecure and exits 0 on success, 1 on failure
	var gotTcOpts toolchain.Options
	cli.UpdateDepsFn = func(o toolchain.Options) toolchain.UpdateResult {
		gotTcOpts = o
		return toolchain.UpdateResult{
			Success:  true,
			Messages: []config.Message{{Level: "ok", Text: "[OK] 组件已更新"}},
		}
	}
	if rc := cli.Main([]string{"--update-deps", "-k", "--proxy", "http://127.0.0.1:7890"}); rc != 0 {
		t.Fatalf("expected 0 for --update-deps success, got %d", rc)
	}
	if gotTcOpts.Proxy != "http://127.0.0.1:7890" || !gotTcOpts.Insecure || !strings.Contains(errBuf.String(), "组件已更新") {
		t.Fatalf("unexpected --update-deps state: opts=%+v err=%q", gotTcOpts, errBuf.String())
	}

	cli.UpdateDepsFn = func(toolchain.Options) toolchain.UpdateResult {
		return toolchain.UpdateResult{
			Success:  false,
			Messages: []config.Message{{Level: "error", Text: "[错误] 更新失败"}},
		}
	}
	if rc := cli.Main([]string{"--update-deps"}); rc != 1 {
		t.Fatalf("expected 1 for --update-deps failure, got %d", rc)
	}

	// 2. Auto-bootstrap succeeds when neither yt-dlp nor ffmpeg is on PATH
	errBuf.Reset()
	cli.FindYtDlpFn = func() string { return "" }
	cli.FindFFmpegFn = func() string { return "" }
	cli.BootstrapYtDlpFn = func(toolchain.Options, bool) toolchain.ToolResult {
		return toolchain.ToolResult{
			Path:     "/managed/bin/yt-dlp",
			Messages: []config.Message{{Level: "ok", Text: "[OK] yt-dlp 已自动准备就绪"}},
		}
	}
	cli.BootstrapFFmpegFn = func(toolchain.Options, bool) toolchain.ToolResult {
		return toolchain.ToolResult{
			Path:     "/managed/bin/ffmpeg",
			Messages: []config.Message{{Level: "ok", Text: "[OK] ffmpeg 已自动准备就绪"}},
		}
	}
	cli.PrepareCookieFn = func(cli.Options) bool { return true }
	var passedYt, passedFF string
	cli.RunOnceFn = func(_ cli.Options, _, ytdlp, ff string) bool {
		passedYt = ytdlp
		passedFF = ff
		return true
	}
	if rc := cli.Main([]string{"https://www.bilibili.com/video/BV1"}); rc != 0 {
		t.Fatalf("expected 0 after auto-bootstrap, got %d (stderr=%s)", rc, errBuf.String())
	}
	if passedYt != "/managed/bin/yt-dlp" || passedFF != "/managed/bin/ffmpeg" {
		t.Fatalf("expected managed paths threaded into RunOnce, got yt=%q ff=%q", passedYt, passedFF)
	}

	// 3. --gui delegates to RunWebUIFn with merged CLI options
	var gotGuiCfg webui.Config
	cli.RunWebUIFn = func(c webui.Config) error {
		gotGuiCfg = c
		return nil
	}
	if rc := cli.Main([]string{"--gui", "-a", "--proxy", "http://127.0.0.1:7890"}); rc != 0 {
		t.Fatalf("expected 0 for --gui success, got %d", rc)
	}
	if gotGuiCfg.Mode != "a" || gotGuiCfg.Proxy != "http://127.0.0.1:7890" || !gotGuiCfg.HasCLIProxy {
		t.Fatalf("unexpected --gui config: %+v", gotGuiCfg)
	}

	cli.RunWebUIFn = func(webui.Config) error { return errors.New("port error") }
	if rc := cli.Main([]string{"--gui"}); rc != 1 {
		t.Fatalf("expected 1 for --gui error, got %d", rc)
	}
}

func TestCLIProgressReporterTTYAndNonTTY(t *testing.T) {
	_, errBuf := setupCLI(t)

	// 1. Non-TTY mode emits clean 10% milestone bars and stage completions without \r
	ui.IsStderrTTY = func() bool { return false }
	rep := cli.NewCLIProgressReporter()
	rep(downloader.ProgressEvent{Stage: downloader.StageResolve, StageIndex: 1, StageTotal: 4, StageLabel: "解析视频", Done: true, Detail: "Title (1080P)"})
	rep(downloader.ProgressEvent{Stage: downloader.StageDownload, StageIndex: 3, StageTotal: 4, StageLabel: "高速下载", Percent: 0, TotalBytes: 10 << 20})
	rep(downloader.ProgressEvent{Stage: downloader.StageDownload, StageIndex: 3, StageTotal: 4, StageLabel: "高速下载", Percent: 5.0, TotalBytes: 10 << 20})
	rep(downloader.ProgressEvent{Stage: downloader.StageDownload, StageIndex: 3, StageTotal: 4, StageLabel: "高速下载", Percent: 12.0, Downloaded: 1 << 20, TotalBytes: 10 << 20, SpeedBPS: 20 << 20, ETASeconds: 1})
	rep(downloader.ProgressEvent{Stage: downloader.StageDownload, StageIndex: 3, StageTotal: 4, StageLabel: "高速下载", Percent: 100, Downloaded: 10 << 20, TotalBytes: 10 << 20, SpeedBPS: 20 << 20, Done: true})

	out := errBuf.String()
	if strings.Contains(out, "\r") {
		t.Fatalf("non-TTY output must not contain carriage returns: %q", out)
	}
	if strings.Contains(out, "5.0%") || !strings.Contains(out, "12.0%") || !strings.Contains(out, "100.0%") || !strings.Contains(out, "Title (1080P)") {
		t.Fatalf("unexpected non-TTY milestone output:\n%s", out)
	}

	// 2. TTY mode uses in-place StatusLine (\r\x1b[K) and finishes cleanly
	errBuf.Reset()
	ui.IsStderrTTY = func() bool { return true }
	repTTY := cli.NewCLIProgressReporter()
	repTTY(downloader.ProgressEvent{Stage: downloader.StageCDNRace, StageIndex: 2, StageTotal: 4, StageLabel: "优选节点", Percent: 0, Detail: "racing"})
	repTTY(downloader.ProgressEvent{Stage: downloader.StageCDNRace, StageIndex: 2, StageTotal: 4, StageLabel: "优选节点", Percent: 100, Done: true, Detail: "akam"})
	repTTY(downloader.ProgressEvent{Stage: downloader.StageDownload, StageIndex: 3, StageTotal: 4, StageLabel: "高速下载", Percent: 50, Downloaded: 5 << 20, TotalBytes: 10 << 20, SpeedBPS: 25 << 20})
	repTTY(downloader.ProgressEvent{Stage: downloader.StageDownload, StageIndex: 3, StageTotal: 4, StageLabel: "高速下载", Percent: 100, Downloaded: 10 << 20, TotalBytes: 10 << 20, SpeedBPS: 25 << 20, Done: true})
	if !strings.Contains(errBuf.String(), "\r\x1b[K") || !strings.Contains(errBuf.String(), "50.0%") || !strings.Contains(errBuf.String(), "100.0%") {
		t.Fatalf("unexpected TTY progress output: %q", errBuf.String())
	}
}
