// Package bilidl provides the public Go SDK for downloading Bilibili videos
// (BV, av, ?p=N, b23.tv, and Bangumi ep/ss) and lossless foobar2000-ready M4A
// audio using bili-dl's zero-dependency native Go engine.
//
// Underneath, it uses Bilibili WBI/PGC stream resolution, 2-tier multi-cloud
// UPOS CDN mirror racing, 32-stream HTTP/2 Range downloading, and optional
// static ffmpeg container muxing without any third-party Go module dependencies.
//
// # Quick Start
//
//	ctx := context.Background()
//	res, err := bilidl.Download(ctx, "https://www.bilibili.com/video/BV1xx411c7mD", bilidl.Options{
//		Mode:     bilidl.ModeAll,
//		VideoDir: "./videos",
//		AudioDir: "./audio",
//	})
//	if err != nil {
//		log.Fatal(err)
//	}
//	fmt.Println("Saved:", res.OutputPath)
package bilidl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/cookiesource"
	"github.com/f64393403-create/bili-dl-go/internal/cookiestore"
	"github.com/f64393403-create/bili-dl-go/internal/downloader"
	"github.com/f64393403-create/bili-dl-go/internal/paths"
	"github.com/f64393403-create/bili-dl-go/internal/settings"
	"github.com/f64393403-create/bili-dl-go/internal/toolchain"
)

// Mode specifies which media tracks to download and produce.
type Mode string

const (
	// ModeAll downloads the highest unlocked video + audio, merges an MP4 into
	// VideoDir, and extracts a lossless +faststart M4A into AudioDir.
	ModeAll Mode = "all"
	// ModeVideo downloads and merges only the MP4 video into VideoDir.
	ModeVideo Mode = "v"
	// ModeAudio downloads only the audio stream and remuxes a lossless
	// +faststart M4A into AudioDir.
	ModeAudio Mode = "a"
)

// Stage identifies one of the 4 phases of the native download pipeline.
type Stage string

const (
	StageResolve  Stage = Stage(downloader.StageResolve)  // Stage 1/4: WBI / PGC stream resolution
	StageCDNRace  Stage = Stage(downloader.StageCDNRace)  // Stage 2/4: Multi-cloud UPOS CDN mirror sprint
	StageDownload Stage = Stage(downloader.StageDownload) // Stage 3/4: 32-stream HTTP/2 Range transfer
	StageMux      Stage = Stage(downloader.StageMux)      // Stage 4/4: Zero-loss ffmpeg container muxing
)

// ErrCookieNotReady is returned when no valid Bilibili login cookie could be found or imported.
var ErrCookieNotReady = errors.New("bilidl: Bilibili cookie not found or expired")

// WorkDirFn returns the working directory checked for ./cookie.txt when CookieDir is empty.
var WorkDirFn = os.Getwd

// Message represents a structured diagnostic log emitted during cookie,
// toolchain, or download execution.
type Message struct {
	Level string // "info", "ok", "warn", or "error"
	Text  string
}

// ProgressEvent reports real-time progress across the 4-stage pipeline.
type ProgressEvent struct {
	Stage      Stage
	StageIndex int
	StageTotal int
	StageLabel string
	Percent    float64
	Downloaded int64
	TotalBytes int64
	SpeedBPS   float64
	ETASeconds int
	CDNHost    string
	Streams    int
	Detail     string
	Done       bool
}

// CookieStatus summarizes Bilibili cookie validation and login state.
type CookieStatus struct {
	Ready      bool
	Username   string
	CookiePath string
	Messages   []Message
}

// Options configures a Download or BatchDownload call.
// All fields are optional; zero values select sensible OS defaults.
type Options struct {
	// Mode selects ModeAll ("all", default), ModeVideo ("v"), or ModeAudio ("a").
	Mode Mode

	// VideoDir and AudioDir set output directories for MP4 and M4A files.
	// When empty, platform defaults (e.g. ~/Videos/bilibili_videos) are used.
	VideoDir string
	AudioDir string

	// Cookie configuration (checked in priority order: CookieText > CookieFile > CookieDir).
	//   - CookieText: raw "SESSDATA=...; bili_jct=..." header string or Netscape cookie text.
	//   - CookieFile: path to a .txt file (supports both Netscape and HTTP Cookie header format).
	//   - CookieDir:  directory containing cookies_bilibili.txt or any exported .txt (default: OS config dir).
	CookieText string
	CookieFile string
	CookieDir  string

	// Network settings.
	// Precedence: ForceDirect > Proxy > config.toml > HTTPS_PROXY/HTTP_PROXY/ALL_PROXY > direct.
	Proxy       string // Optional http://, https://, or socks5:// proxy URL
	ForceDirect bool   // Ignore config.toml and environment proxy variables
	Insecure    bool   // Skip TLS certificate verification

	// FFmpeg and native engine tuning.
	FFmpegBin         string // Optional explicit path to ffmpeg binary
	SkipAutoFFmpeg    bool   // Do not auto-download static ffmpeg when missing from PATH
	Streams           int    // Concurrent HTTP/2 Range streams (default: 32)
	ChunkSize         int64  // Range chunk size in bytes (default: 2 MiB)
	DisableCDNMirrors bool   // Disable UPOS CDN mirror probing

	// OnProgress receives live 4-stage progress callbacks (~8 Hz during transfer).
	OnProgress func(ProgressEvent)
}

// Result describes the completed artifacts of a single video/audio download.
type Result struct {
	URL        string
	OutputPath string // Primary output path (.mp4 for ModeAll/ModeVideo, .m4a for ModeAudio)
	AudioPath  string // Extracted .m4a path when Mode == ModeAll and ffmpeg is available
	Messages   []Message
}

// Version returns the semantic version of the bili-dl module.
func Version() string {
	return config.EffectiveVersion()
}

// DefaultConfigDir returns the OS-specific configuration and cookie directory
// (e.g. ~/.config/bili-dl on Linux, ~/Library/Application Support/bili-dl on macOS,
// %APPDATA%\bili-dl on Windows).
func DefaultConfigDir() string {
	return paths.ConfigDir()
}

// DefaultVideoDir returns the OS-specific default video download directory.
func DefaultVideoDir() string {
	return paths.DefaultVideoDir()
}

// DefaultAudioDir returns the OS-specific default audio download directory.
func DefaultAudioDir() string {
	return paths.DefaultAudioDir()
}

// FormatProgressLine formats a ProgressEvent into a single-line human-readable
// visual progress bar suitable for terminal or log output.
func FormatProgressLine(ev ProgressEvent) string {
	return downloader.FormatTransferLine(toInternalProgress(ev))
}

// FindFFmpeg returns the path to a managed or system PATH ffmpeg binary, or "" if absent.
func FindFFmpeg() string {
	return toolchain.FindFFmpeg()
}

// EnsureFFmpeg locates an existing ffmpeg binary or downloads and SHA-256-verifies
// a standalone static ffmpeg binary into the user's managed bin directory.
func EnsureFFmpeg(proxy string, insecure bool) (string, []Message, error) {
	if p := toolchain.FindFFmpeg(); p != "" {
		return p, nil, nil
	}
	res := toolchain.BootstrapFFmpeg(toolchain.Options{
		Proxy:    proxy,
		Insecure: insecure,
	}, false)
	msgs := fromInternalMessages(res.Messages)
	if res.Path == "" {
		return "", msgs, fmt.Errorf("bilidl: %s", lastErrorText(res.Messages, "failed to bootstrap static ffmpeg"))
	}
	return res.Path, msgs, nil
}

// EnsureCookie checks (and if needed auto-discovers and normalizes) a Bilibili
// cookie inside cookieDir (or DefaultConfigDir() when cookieDir is empty).
// When cookieDir is empty and a newer ./cookie.txt exists in the current working
// directory, it is automatically imported and validated first.
func EnsureCookie(cookieDir string) (CookieStatus, error) {
	dir := paths.ExpandUser(strings.TrimSpace(cookieDir))
	if dir == "" {
		if st, ok := maybeSyncWorkingDirCookie(); ok {
			return st, nil
		}
	}
	ens := cookiestore.EnsureCookie(dir)
	st := CookieStatus{
		Ready:      ens.Ready,
		Username:   ens.Uname,
		CookiePath: cookiestore.BiliCookiePath(dir),
		Messages:   fromInternalMessages(ens.Messages),
	}
	if !ens.Ready {
		return st, fmt.Errorf("%w: %s", ErrCookieNotReady, lastErrorText(ens.Messages, "place cookie.txt in "+resolveCookieDirLabel(dir)))
	}
	return st, nil
}

// ImportCookieText filters raw Netscape or semicolon-delimited HTTP Cookie header
// text ("SESSDATA=...; bili_jct=..."), writes normalized Bilibili-only entries
// to cookies_bilibili.txt (0600) in cookieDir (or DefaultConfigDir() if empty),
// and validates login readiness.
func ImportCookieText(rawCookie, sourceLabel, cookieDir string) (CookieStatus, error) {
	dir := paths.ExpandUser(strings.TrimSpace(cookieDir))
	imp := cookiesource.ImportCookieContent(rawCookie, sourceLabel, dir, "")
	msgs := fromInternalMessages(imp.Messages)
	cPath := cookiestore.BiliCookiePath(dir)
	if !imp.Success {
		return CookieStatus{
			Ready:      false,
			CookiePath: cPath,
			Messages:   msgs,
		}, fmt.Errorf("bilidl: %s", lastErrorText(imp.Messages, "invalid Bilibili cookie content"))
	}
	val := cookiestore.Validate(dir)
	msgs = append(msgs, fromInternalMessages(val.Messages)...)
	st := CookieStatus{
		Ready:      val.Valid,
		Username:   val.Uname,
		CookiePath: cPath,
		Messages:   msgs,
	}
	if !val.Valid {
		return st, fmt.Errorf("%w: %s", ErrCookieNotReady, lastErrorText(val.Messages, "cookie validation failed"))
	}
	return st, nil
}

// ImportCookieFile reads filePath (either Netscape format or HTTP Cookie header
// key=value; ... format), imports only Bilibili cookies into cookieDir, and
// validates the session.
func ImportCookieFile(filePath, cookieDir string) (CookieStatus, error) {
	expanded := paths.ExpandUser(strings.TrimSpace(filePath))
	raw, err := os.ReadFile(expanded)
	if err != nil {
		return CookieStatus{}, fmt.Errorf("bilidl: read cookie file: %w", err)
	}
	return ImportCookieText(string(raw), filepath.Base(expanded), cookieDir)
}

type effectiveConfig struct {
	mode      string
	videoDir  string
	audioDir  string
	cookieDir string
	dlProxy   string
	tcProxy   string
	insecure  bool
}

func resolveEffectiveOptions(opts Options) (effectiveConfig, error) {
	fileCfg, _ := settings.Load(paths.ConfigFilePath())

	mode := string(opts.Mode)
	if mode == "" && fileCfg.Mode != nil && *fileCfg.Mode != "" {
		mode = *fileCfg.Mode
	}
	if mode == "" {
		mode = string(ModeAll)
	}
	if !config.IsValidMode(mode) {
		return effectiveConfig{}, fmt.Errorf("bilidl: invalid download mode %q (valid: all, v, a)", mode)
	}

	videoDir := paths.ExpandUser(strings.TrimSpace(opts.VideoDir))
	if videoDir == "" && fileCfg.VideoDir != nil && *fileCfg.VideoDir != "" {
		videoDir = *fileCfg.VideoDir
	}
	if videoDir == "" {
		videoDir = paths.DefaultVideoDir()
	}

	audioDir := paths.ExpandUser(strings.TrimSpace(opts.AudioDir))
	if audioDir == "" && fileCfg.AudioDir != nil && *fileCfg.AudioDir != "" {
		audioDir = *fileCfg.AudioDir
	}
	if audioDir == "" {
		if opts.VideoDir != "" && mode == string(ModeAudio) {
			audioDir = videoDir
		} else {
			audioDir = paths.DefaultAudioDir()
		}
	}

	cookieDir := paths.ExpandUser(strings.TrimSpace(opts.CookieDir))
	if cookieDir == "" && fileCfg.CookieDir != nil && *fileCfg.CookieDir != "" {
		cookieDir = *fileCfg.CookieDir
	}

	insecure := opts.Insecure
	if !insecure && fileCfg.Insecure != nil {
		insecure = *fileCfg.Insecure
	}

	var dlProxy, tcProxy string
	switch {
	case opts.ForceDirect:
		dlProxy, tcProxy = "", ""
	case strings.TrimSpace(opts.Proxy) != "":
		p := strings.TrimSpace(opts.Proxy)
		dlProxy, tcProxy = p, p
	case fileCfg.Proxy != nil:
		// Preserves explicit proxy = "" from config.toml (blocks env proxy fallback).
		p := strings.TrimSpace(*fileCfg.Proxy)
		dlProxy, tcProxy = p, p
	default:
		if envP := downloader.ResolveEnvProxy(); envP != "" {
			dlProxy = "@env"
			tcProxy = envP
		}
	}

	return effectiveConfig{
		mode:      mode,
		videoDir:  videoDir,
		audioDir:  audioDir,
		cookieDir: cookieDir,
		dlProxy:   dlProxy,
		tcProxy:   tcProxy,
		insecure:  insecure,
	}, nil
}

// Download resolves and downloads a single Bilibili URL (BV, av, ?p=N, b23.tv,
// or Bangumi ep/ss) according to opts.
func Download(ctx context.Context, rawURL string, opts Options) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return Result{}, errors.New("bilidl: empty Bilibili URL")
	}

	eff, err := resolveEffectiveOptions(opts)
	if err != nil {
		return Result{URL: u}, err
	}

	cookieOpts := opts
	cookieOpts.CookieDir = eff.cookieDir
	cookiePath, cleanupCookie, cookieMsgs, err := resolveCookiePath(cookieOpts)
	if err != nil {
		return Result{URL: u, Messages: cookieMsgs}, err
	}
	if cleanupCookie != nil {
		defer cleanupCookie()
	}

	var allMsgs []Message
	allMsgs = append(allMsgs, cookieMsgs...)

	ffmpegBin := paths.ExpandUser(strings.TrimSpace(opts.FFmpegBin))
	if ffmpegBin == "" {
		ffmpegBin = toolchain.FindFFmpeg()
		if ffmpegBin == "" && !opts.SkipAutoFFmpeg {
			res := toolchain.BootstrapFFmpeg(toolchain.Options{
				Proxy:    eff.tcProxy,
				Insecure: eff.insecure,
			}, false)
			ffmpegBin = res.Path
			allMsgs = append(allMsgs, fromInternalMessages(res.Messages)...)
		}
	}

	dlCfg := downloader.DownloadConfig{
		Mode:           eff.mode,
		VideoDir:       eff.videoDir,
		AudioDir:       eff.audioDir,
		CookiePath:     cookiePath,
		Proxy:          eff.dlProxy,
		Insecure:       eff.insecure,
		FFmpegBin:      ffmpegBin,
		DisableMirrors: opts.DisableCDNMirrors,
		TurboStreams:   opts.Streams,
		TurboChunkSize: opts.ChunkSize,
		Context:        ctx,
	}
	if opts.OnProgress != nil {
		dlCfg.OnProgressEvent = func(ev downloader.ProgressEvent) {
			opts.OnProgress(fromInternalProgress(ev))
		}
	}

	dlRes := downloader.Download(u, dlCfg)
	allMsgs = append(allMsgs, fromInternalMessages(dlRes.Messages)...)

	out := Result{
		URL:        u,
		OutputPath: dlRes.OutputPath,
		Messages:   allMsgs,
	}
	if dlRes.Success && eff.mode == string(ModeAll) && dlRes.OutputPath != "" {
		stem := strings.TrimSuffix(filepath.Base(dlRes.OutputPath), filepath.Ext(dlRes.OutputPath))
		candidateM4A := filepath.Join(eff.audioDir, stem+".m4a")
		if fi, statErr := os.Stat(candidateM4A); statErr == nil && !fi.IsDir() && fi.Size() > 0 {
			out.AudioPath = candidateM4A
		}
	}

	if !dlRes.Success {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return out, ctxErr
		}
		return out, fmt.Errorf("bilidl: %s", lastErrorText(dlRes.Messages, "download failed"))
	}
	return out, nil
}

// BatchDownload downloads multiple Bilibili URLs concurrently using a bounded
// worker pool (jobs is automatically clamped to 1..4 to avoid Bilibili HTTP 412
// rate limits). Results are returned in the exact input order of urls.
func BatchDownload(ctx context.Context, urls []string, jobs int, opts Options) ([]Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(urls) == 0 {
		return nil, nil
	}

	workers := config.ClampJobs(jobs)
	if workers > len(urls) {
		workers = len(urls)
	}

	results := make([]Result, len(urls))
	errs := make([]error, len(urls))

	if workers <= 1 {
		for i, u := range urls {
			if err := ctx.Err(); err != nil {
				errs[i] = err
				continue
			}
			results[i], errs[i] = Download(ctx, u, opts)
		}
		return results, errors.Join(errs...)
	}

	// Pre-resolve shared cookie & ffmpeg once before spawning concurrent workers
	// so workers do not race on cookie normalization or static ffmpeg bootstrap.
	sharedOpts := opts
	if strings.TrimSpace(sharedOpts.CookieText) == "" && strings.TrimSpace(sharedOpts.CookieFile) == "" {
		st, err := EnsureCookie(sharedOpts.CookieDir)
		if err != nil {
			return nil, err
		}
		sharedOpts.CookieFile = st.CookiePath
	}
	if strings.TrimSpace(sharedOpts.FFmpegBin) == "" && !sharedOpts.SkipAutoFFmpeg {
		if ff := toolchain.FindFFmpeg(); ff != "" {
			sharedOpts.FFmpegBin = ff
		} else {
			res := toolchain.BootstrapFFmpeg(toolchain.Options{
				Proxy:    sharedOpts.Proxy,
				Insecure: sharedOpts.Insecure,
			}, false)
			if res.Path != "" {
				sharedOpts.FFmpegBin = res.Path
			} else {
				sharedOpts.SkipAutoFFmpeg = true
			}
		}
	}

	taskCh := make(chan int, len(urls))
	for i := range urls {
		taskCh <- i
	}
	close(taskCh)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		delay := time.Duration(w) * 150 * time.Millisecond
		go func(stagger time.Duration) {
			defer wg.Done()
			if stagger > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(stagger):
				}
			}
			for idx := range taskCh {
				if err := ctx.Err(); err != nil {
					errs[idx] = err
					continue
				}
				results[idx], errs[idx] = Download(ctx, urls[idx], sharedOpts)
			}
		}(delay)
	}
	wg.Wait()

	return results, errors.Join(errs...)
}

func maybeSyncWorkingDirCookie() (CookieStatus, bool) {
	if WorkDirFn == nil {
		return CookieStatus{}, false
	}
	wd, err := WorkDirFn()
	if err != nil || wd == "" {
		return CookieStatus{}, false
	}
	destPath := cookiestore.BiliCookiePath("")
	destFi, destErr := os.Stat(destPath)

	for _, name := range []string{"cookie.txt", config.BiliCookieFilename} {
		cand := filepath.Join(wd, name)
		if filepath.Clean(cand) == filepath.Clean(destPath) {
			continue
		}
		fi, statErr := os.Stat(cand)
		if statErr != nil || fi.IsDir() || fi.Size() == 0 {
			continue
		}
		// Only auto-import when default cookies_bilibili.txt is missing or older than ./cookie.txt.
		if destErr == nil && !fi.ModTime().After(destFi.ModTime()) {
			continue
		}
		lines := cookiesource.ReadLines(cand)
		hasBili := false
		for _, l := range lines {
			if cookiesource.IsBiliLine(l) {
				hasBili = true
				break
			}
		}
		if !hasBili {
			continue
		}
		if st, impErr := ImportCookieFile(cand, ""); impErr == nil && st.Ready {
			return st, true
		}
	}
	return CookieStatus{}, false
}

func resolveCookiePath(opts Options) (cookiePath string, cleanup func(), msgs []Message, err error) {
	if raw := strings.TrimSpace(opts.CookieText); raw != "" {
		return stageEphemeralCookie(raw, "Options.CookieText")
	}

	if cf := paths.ExpandUser(strings.TrimSpace(opts.CookieFile)); cf != "" {
		lines := cookiesource.ReadLines(cf)
		if len(lines) == 0 {
			return "", nil, nil, fmt.Errorf("bilidl: cookie file %q is empty or unreadable", cf)
		}
		if cookiesource.HasHeaderBiliCookies(lines) {
			raw, readErr := os.ReadFile(cf)
			if readErr != nil {
				return "", nil, nil, fmt.Errorf("bilidl: read cookie file: %w", readErr)
			}
			return stageEphemeralCookie(string(raw), filepath.Base(cf))
		}
		return cf, nil, nil, nil
	}

	st, ensErr := EnsureCookie(opts.CookieDir)
	return st.CookiePath, nil, st.Messages, ensErr
}

func stageEphemeralCookie(rawContent, label string) (string, func(), []Message, error) {
	tmpDir, err := os.MkdirTemp("", "bilidl-cookie-*")
	if err != nil {
		return "", nil, nil, fmt.Errorf("bilidl: create temp cookie dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	dest := filepath.Join(tmpDir, config.BiliCookieFilename)
	imp := cookiesource.ImportCookieContent(rawContent, label, tmpDir, dest)
	msgs := fromInternalMessages(imp.Messages)
	if !imp.Success {
		cleanup()
		return "", nil, msgs, fmt.Errorf("%w: %s", ErrCookieNotReady, lastErrorText(imp.Messages, "no Bilibili cookies found"))
	}
	return dest, cleanup, msgs, nil
}

func resolveCookieDirLabel(dir string) string {
	if dir != "" {
		return dir
	}
	return paths.ConfigDir()
}

func fromInternalMessages(in []config.Message) []Message {
	if len(in) == 0 {
		return nil
	}
	out := make([]Message, len(in))
	for i, m := range in {
		out[i] = Message{Level: m.Level, Text: m.Text}
	}
	return out
}

func fromInternalProgress(ev downloader.ProgressEvent) ProgressEvent {
	return ProgressEvent{
		Stage:      Stage(ev.Stage),
		StageIndex: ev.StageIndex,
		StageTotal: ev.StageTotal,
		StageLabel: ev.StageLabel,
		Percent:    ev.Percent,
		Downloaded: ev.Downloaded,
		TotalBytes: ev.TotalBytes,
		SpeedBPS:   ev.SpeedBPS,
		ETASeconds: ev.ETASeconds,
		CDNHost:    ev.CDNHost,
		Streams:    ev.Streams,
		Detail:     ev.Detail,
		Done:       ev.Done,
	}
}

func toInternalProgress(ev ProgressEvent) downloader.ProgressEvent {
	return downloader.ProgressEvent{
		Stage:      string(ev.Stage),
		StageIndex: ev.StageIndex,
		StageTotal: ev.StageTotal,
		StageLabel: ev.StageLabel,
		Percent:    ev.Percent,
		Downloaded: ev.Downloaded,
		TotalBytes: ev.TotalBytes,
		SpeedBPS:   ev.SpeedBPS,
		ETASeconds: ev.ETASeconds,
		CDNHost:    ev.CDNHost,
		Streams:    ev.Streams,
		Detail:     ev.Detail,
		Done:       ev.Done,
	}
}

func lastErrorText(msgs []config.Message, fallback string) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Level == "error" || msgs[i].Level == "warn" {
			return msgs[i].Text
		}
	}
	if len(msgs) > 0 {
		return msgs[len(msgs)-1].Text
	}
	return fallback
}
