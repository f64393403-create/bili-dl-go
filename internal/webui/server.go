// Package webui implements the zero-dependency embedded desktop Web UI for bili-dl.
//
// It binds a loopback-only HTTP server on 127.0.0.1:0 protected by a per-launch
// session token, Host-header check, and CSRF header guard, opens an Edge/Chrome
// --app window (or the OS default browser), streams live yt-dlp progress over SSE,
// and exits automatically once all UI windows close and active tasks finish.
//
// Like cli, webui is a presentation/controller package and never imports internal/ui.
package webui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/cookiesource"
	"github.com/f64393403-create/bili-dl-go/internal/cookiestore"
	"github.com/f64393403-create/bili-dl-go/internal/downloader"
	"github.com/f64393403-create/bili-dl-go/internal/paths"
	"github.com/f64393403-create/bili-dl-go/internal/settings"
	"github.com/f64393403-create/bili-dl-go/internal/toolchain"
)

//go:embed static/*
var embeddedAssets embed.FS

const (
	sessionCookieName  = "bili_dl_sid"
	defaultIdleGrace   = 5 * time.Second
	maxHistoryEntries  = 50
	maxRequestBodySize = 2 << 20 // 2 MiB max JSON payload (cookie files are typically <64 KiB)
)

// Injectable domain hooks for deterministic unit testing without network or subprocesses.
var (
	FindYtDlpFn           = toolchain.FindYtDlp
	FindFFmpegFn          = toolchain.FindFFmpeg
	FindAria2cFn          = downloader.FindAria2c
	BootstrapYtDlpFn      = toolchain.BootstrapYtDlp
	BootstrapFFmpegFn     = toolchain.BootstrapFFmpeg
	UpdateDepsFn          = toolchain.UpdateAll
	EnsureCookieFn        = cookiestore.EnsureCookie
	ValidateCookieFn      = cookiestore.Validate
	ImportCookieContentFn = cookiesource.ImportCookieContent
	BiliCookiePathFn      = cookiestore.BiliCookiePath
	DownloadFn            = downloader.Download
	EnsureDirFn           = paths.EnsureDir
	BatchStagger          = 150 * time.Millisecond
)

var (
	rePct        = regexp.MustCompile(`\[download\]\s+(\d+(?:\.\d+)?)%`)
	reSpeed      = regexp.MustCompile(`\bat\s+([^\s]+/s)`)
	reETA        = regexp.MustCompile(`\bETA\s+([0-9:]+)`)
	reAria2Pct   = regexp.MustCompile(`\[#[0-9a-fA-F]+\s+[^\]]*\((\d+(?:\.\d+)?)%\)`)
	reAria2Speed = regexp.MustCompile(`\bDL:([^\s\]]+)`)
	reAria2ETA   = regexp.MustCompile(`\bETA:([^\s\]]+)`)
)

// ProgressInfo represents parsed fields from a yt-dlp or aria2c progress line.
type ProgressInfo struct {
	IsProgress bool
	Percent    float64
	Speed      string
	ETA        string
}

// ParseProgressLine extracts percentage, transfer speed, and ETA from a yt-dlp
// or aria2c output line.
func ParseProgressLine(line string) ProgressInfo {
	if m := rePct.FindStringSubmatch(line); len(m) >= 2 {
		pct, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			return ProgressInfo{}
		}
		info := ProgressInfo{
			IsProgress: true,
			Percent:    pct,
		}
		if sm := reSpeed.FindStringSubmatch(line); len(sm) == 2 && !strings.Contains(sm[1], "Unknown") {
			info.Speed = sm[1]
		}
		if em := reETA.FindStringSubmatch(line); len(em) == 2 {
			info.ETA = em[1]
		}
		return info
	}

	if am := reAria2Pct.FindStringSubmatch(line); len(am) >= 2 {
		pct, err := strconv.ParseFloat(am[1], 64)
		if err != nil {
			return ProgressInfo{}
		}
		info := ProgressInfo{
			IsProgress: true,
			Percent:    pct,
		}
		if sm := reAria2Speed.FindStringSubmatch(line); len(sm) == 2 {
			sp := sm[1]
			if !strings.HasSuffix(sp, "/s") {
				sp += "/s"
			}
			info.Speed = sp
		}
		if em := reAria2ETA.FindStringSubmatch(line); len(em) == 2 {
			info.ETA = em[1]
		}
		return info
	}

	return ProgressInfo{}
}

// Config configures a Web UI server instance.
type Config struct {
	ListenAddr     string
	ConfigPath     string
	Mode           string
	Jobs           int
	HasCLIJobs     bool
	Proxy          string
	HasCLIProxy    bool
	Insecure       bool
	HasCLIInsecure bool
	CookieDir      string
	VideoDir       string
	AudioDir       string
	NoOpen         bool
	IdleGrace      time.Duration
	OnReady        func(launchURL string)
}

// CookieStatus summarizes Bilibili login/cookie readiness for the UI.
type CookieStatus struct {
	Ready      bool   `json:"ready"`
	Uname      string `json:"uname"`
	StatusText string `json:"statusText"`
	Checking   bool   `json:"checking"`
}

// ToolchainStatus summarizes yt-dlp, ffmpeg, and optional aria2c readiness for the UI.
type ToolchainStatus struct {
	YtDlpReady  bool   `json:"ytdlpReady"`
	YtDlpPath   string `json:"ytdlpPath"`
	FFmpegReady bool   `json:"ffmpegReady"`
	FFmpegPath  string `json:"ffmpegPath"`
	Aria2cReady bool   `json:"aria2cReady"`
	Aria2cPath  string `json:"aria2cPath"`
}

// JobStatus tracks the currently active download or toolchain update job.
type JobStatus struct {
	Running     bool    `json:"running"`
	Kind        string  `json:"kind"`
	Current     int     `json:"current"`
	Total       int     `json:"total"`
	CurrentURL  string  `json:"currentUrl"`
	Stage       string  `json:"stage,omitempty"`
	StageIndex  int     `json:"stageIndex,omitempty"`
	StageLabel  string  `json:"stageLabel,omitempty"`
	Percent     float64 `json:"percent"`
	Transferred string  `json:"transferred,omitempty"`
	Speed       string  `json:"speed"`
	ETA         string  `json:"eta"`
	CDNHost     string  `json:"cdnHost,omitempty"`
	Streams     int     `json:"streams,omitempty"`
}

// HistoryItem records a completed download attempt in the current session.
type HistoryItem struct {
	URL        string `json:"url"`
	Mode       string `json:"mode"`
	OutputPath string `json:"outputPath"`
	Success    bool   `json:"success"`
	Time       string `json:"time"`
}

// StateSnapshot is the full UI state returned by GET /api/state and SSE "state" events.
type StateSnapshot struct {
	Version            string          `json:"version"`
	ConfigPath         string          `json:"configPath"`
	Mode               string          `json:"mode"`
	Jobs               int             `json:"jobs"`
	Proxy              string          `json:"proxy"`
	ProxyExplicitEmpty bool            `json:"proxyExplicitEmpty"`
	Insecure           bool            `json:"insecure"`
	VideoDir           string          `json:"videoDir"`
	AudioDir           string          `json:"audioDir"`
	CookieDir          string          `json:"cookieDir"`
	Cookie             CookieStatus    `json:"cookie"`
	Toolchain          ToolchainStatus `json:"toolchain"`
	Job                JobStatus       `json:"job"`
	History            []HistoryItem   `json:"history"`
}

type sseEvent struct {
	Type        string         `json:"type"`
	Level       string         `json:"level,omitempty"`
	Text        string         `json:"text,omitempty"`
	TS          string         `json:"ts,omitempty"`
	Stage       string         `json:"stage,omitempty"`
	StageIndex  int            `json:"stageIndex,omitempty"`
	StageLabel  string         `json:"stageLabel,omitempty"`
	Percent     float64        `json:"percent,omitempty"`
	Transferred string         `json:"transferred,omitempty"`
	Speed       string         `json:"speed,omitempty"`
	ETA         string         `json:"eta,omitempty"`
	CDNHost     string         `json:"cdnHost,omitempty"`
	Streams     int            `json:"streams,omitempty"`
	Raw         string         `json:"raw,omitempty"`
	Current     int            `json:"current,omitempty"`
	Total       int            `json:"total,omitempty"`
	URL         string         `json:"url,omitempty"`
	State       *StateSnapshot `json:"state,omitempty"`
}

// Server hosts the embedded Web UI and coordinates domain operations.
type Server struct {
	token      string
	staticRoot fs.FS
	idleGrace  time.Duration
	shutdownCh chan struct{}
	closeOnce  sync.Once

	mu                 sync.Mutex
	configPath         string
	mode               string
	jobs               int
	proxy              string
	proxyExplicitEmpty bool
	insecure           bool
	videoDir           string
	audioDir           string
	cookieDir          string
	cookie             CookieStatus
	cookieCheckedAt    time.Time
	cookieModTime      time.Time
	cookieSize         int64
	job                JobStatus
	cancelJob          context.CancelFunc
	history            []HistoryItem

	clients       map[chan []byte]struct{}
	everConnected bool
	idleTimer     *time.Timer
	bgWG          sync.WaitGroup
}

func randomToken16() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

// NewServer initializes a Web UI server with merged configuration and embedded assets.
func NewServer(cfg Config) (*Server, error) {
	subFS, err := fs.Sub(embeddedAssets, "static")
	if err != nil {
		return nil, err
	}

	cfgPath := cfg.ConfigPath
	if cfgPath == "" {
		cfgPath = paths.ConfigFilePath()
	}
	fileCfg, loadErr := settings.Load(cfgPath)

	mode := cfg.Mode
	if mode == "" && fileCfg.Mode != nil {
		mode = *fileCfg.Mode
	}
	if !config.IsValidMode(mode) {
		mode = "all"
	}

	var proxy string
	var explicitEmpty bool
	switch {
	case cfg.HasCLIProxy:
		proxy = cfg.Proxy
		explicitEmpty = (cfg.Proxy == "")
	case fileCfg.Proxy != nil:
		proxy = *fileCfg.Proxy
		explicitEmpty = (*fileCfg.Proxy == "")
	default:
		proxy = firstNonEmptyEnv("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy")
	}

	insecure := false
	if cfg.HasCLIInsecure {
		insecure = cfg.Insecure
	} else if fileCfg.Insecure != nil {
		insecure = *fileCfg.Insecure
	}

	jobs := config.DefaultJobs
	if cfg.HasCLIJobs || cfg.Jobs > 0 {
		jobs = config.ClampJobs(cfg.Jobs)
	} else if fileCfg.Jobs != nil {
		jobs = config.ClampJobs(*fileCfg.Jobs)
	}

	cookieDir := cfg.CookieDir
	if cookieDir == "" && fileCfg.CookieDir != nil && *fileCfg.CookieDir != "" {
		cookieDir = *fileCfg.CookieDir
	}
	if cookieDir == "" {
		cookieDir = paths.ConfigDir()
	}

	videoDir := cfg.VideoDir
	if videoDir == "" && fileCfg.VideoDir != nil && *fileCfg.VideoDir != "" {
		videoDir = *fileCfg.VideoDir
	}
	if videoDir == "" {
		videoDir = paths.DefaultVideoDir()
	}

	audioDir := cfg.AudioDir
	if audioDir == "" && fileCfg.AudioDir != nil && *fileCfg.AudioDir != "" {
		audioDir = *fileCfg.AudioDir
	}
	if audioDir == "" {
		audioDir = paths.DefaultAudioDir()
	}

	for _, d := range []string{cookieDir, videoDir, audioDir} {
		_, _ = EnsureDirFn(d)
	}

	grace := cfg.IdleGrace
	if grace <= 0 {
		grace = defaultIdleGrace
	}

	s := &Server{
		token:              randomToken16(),
		staticRoot:         subFS,
		idleGrace:          grace,
		shutdownCh:         make(chan struct{}),
		configPath:         cfgPath,
		mode:               mode,
		jobs:               jobs,
		proxy:              proxy,
		proxyExplicitEmpty: explicitEmpty,
		insecure:           insecure,
		videoDir:           videoDir,
		audioDir:           audioDir,
		cookieDir:          cookieDir,
		cookie: CookieStatus{
			Checking:   true,
			StatusText: "正在检查 Cookie...",
		},
		history: []HistoryItem{},
		clients: make(map[chan []byte]struct{}),
	}

	if loadErr != nil {
		// Defer initial warning emission to clients via initial log if needed; ignore broken file safely.
		_ = loadErr
	}

	return s, nil
}

// Token returns the per-instance session authentication token.
func (s *Server) Token() string {
	return s.token
}

// WaitBackground blocks until all spawned background jobs/checks have exited.
func (s *Server) WaitBackground() {
	s.bgWG.Wait()
}

// ShutdownDone returns a channel closed when graceful server shutdown is requested.
func (s *Server) ShutdownDone() <-chan struct{} {
	return s.shutdownCh
}

// RequestShutdown triggers server termination once.
func (s *Server) RequestShutdown() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		if s.idleTimer != nil {
			s.idleTimer.Stop()
		}
		if s.cancelJob != nil {
			s.cancelJob()
		}
		s.mu.Unlock()
		close(s.shutdownCh)
	})
}

func (s *Server) snapshotLocked() StateSnapshot {
	yt := FindYtDlpFn()
	ff := FindFFmpegFn()
	a2 := FindAria2cFn()
	hist := make([]HistoryItem, len(s.history))
	copy(hist, s.history)
	return StateSnapshot{
		Version:            config.Version,
		ConfigPath:         s.configPath,
		Mode:               s.mode,
		Jobs:               s.jobs,
		Proxy:              s.proxy,
		ProxyExplicitEmpty: s.proxyExplicitEmpty,
		Insecure:           s.insecure,
		VideoDir:           s.videoDir,
		AudioDir:           s.audioDir,
		CookieDir:          s.cookieDir,
		Cookie:             s.cookie,
		Toolchain: ToolchainStatus{
			YtDlpReady:  yt != "",
			YtDlpPath:   yt,
			FFmpegReady: ff != "",
			FFmpegPath:  ff,
			Aria2cReady: a2 != "",
			Aria2cPath:  a2,
		},
		Job:     s.job,
		History: hist,
	}
}

func (s *Server) broadcast(ev sseEvent) {
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	frame := []byte("data: " + string(raw) + "\n\n")
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.clients {
		select {
		case ch <- frame:
		default:
		}
	}
}

func (s *Server) broadcastState() {
	s.mu.Lock()
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.broadcast(sseEvent{Type: "state", State: &snap})
}

func (s *Server) emitLog(level, text string) {
	s.broadcast(sseEvent{
		Type:  "log",
		Level: level,
		Text:  text,
		TS:    time.Now().Format("15:04:05"),
	})
}

func (s *Server) emitMessages(msgs []config.Message) {
	for _, m := range msgs {
		s.emitLog(m.Level, m.Text)
	}
}

func (s *Server) updateIdleTimerLocked() {
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	if s.everConnected && len(s.clients) == 0 && !s.job.Running {
		s.idleTimer = time.AfterFunc(s.idleGrace, func() {
			s.mu.Lock()
			shouldStop := s.everConnected && len(s.clients) == 0 && !s.job.Running
			s.mu.Unlock()
			if shouldStop {
				s.RequestShutdown()
			}
		})
	}
}

func (s *Server) recordCookieStatLocked(cookieDir string, ready bool) {
	if !ready {
		s.cookieCheckedAt = time.Time{}
		s.cookieModTime = time.Time{}
		s.cookieSize = 0
		return
	}
	if fi, err := os.Stat(BiliCookiePathFn(cookieDir)); err == nil {
		s.cookieCheckedAt = time.Now()
		s.cookieModTime = fi.ModTime()
		s.cookieSize = fi.Size()
	} else {
		s.cookieCheckedAt = time.Time{}
		s.cookieModTime = time.Time{}
		s.cookieSize = 0
	}
}

func (s *Server) ensureCookieForJob() CookieStatus {
	s.mu.Lock()
	cookieDir := s.cookieDir
	cached := s.cookie
	checkedAt := s.cookieCheckedAt
	modTime := s.cookieModTime
	size := s.cookieSize
	s.mu.Unlock()

	if cached.Ready && !checkedAt.IsZero() && time.Since(checkedAt) < config.CookieReuseTTL {
		if fi, err := os.Stat(BiliCookiePathFn(cookieDir)); err == nil &&
			fi.ModTime().Equal(modTime) && fi.Size() == size {
			return cached
		}
	}
	return s.RefreshCookie(true)
}

// RefreshCookie runs EnsureCookie (single probe) to update s.cookie and broadcasts state.
func (s *Server) RefreshCookie(emit bool) CookieStatus {
	s.mu.Lock()
	cookieDir := s.cookieDir
	s.cookie.Checking = true
	s.mu.Unlock()
	s.broadcastState()

	ens := EnsureCookieFn(cookieDir)
	if emit {
		s.emitMessages(ens.Messages)
	}

	var status CookieStatus
	if ens.Ready {
		uname := ens.Uname
		txt := "Cookie 就绪"
		if uname != "" && uname != "?" {
			txt = "已登录: " + uname
		} else if len(ens.Messages) > 0 {
			for _, m := range ens.Messages {
				if strings.Contains(m.Text, "本地格式校验通过") {
					txt = "本地校验通过"
				} else if strings.Contains(m.Text, "已登录:") {
					if idx := strings.Index(m.Text, "已登录:"); idx != -1 {
						txt = strings.TrimSpace(m.Text[idx:])
					}
				}
			}
		}
		status = CookieStatus{
			Ready:      true,
			Uname:      uname,
			StatusText: txt,
			Checking:   false,
		}
	} else {
		status = CookieStatus{
			Ready:      false,
			StatusText: "未配置或已失效",
			Checking:   false,
		}
	}

	s.mu.Lock()
	s.cookie = status
	s.recordCookieStatLocked(cookieDir, status.Ready)
	s.mu.Unlock()
	s.broadcastState()
	return status
}

func validLoopbackHost(hostHeader string) bool {
	if hostHeader == "" {
		return false
	}
	host := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		host = h
	}
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func (s *Server) tokenMatches(candidate string) bool {
	if len(candidate) != len(s.token) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(s.token)) == 1
}

func (s *Server) isAuthenticated(r *http.Request) bool {
	if hdr := r.Header.Get("X-Bili-Token"); hdr != "" && s.tokenMatches(hdr) {
		return true
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && s.tokenMatches(c.Value) {
		return true
	}
	return false
}

func writeJSON(w http.ResponseWriter, code int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"ok": false, "error": msg})
}

func decodeBody(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxRequestBodySize))
	return dec.Decode(dst)
}

// Handler returns the authenticated HTTP handler serving static UI files and /api/* routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	fileServer := http.FileServer(http.FS(s.staticRoot))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			if qTok := r.URL.Query().Get("token"); qTok != "" && s.tokenMatches(qTok) {
				http.SetCookie(w, &http.Cookie{
					Name:     sessionCookieName,
					Value:    s.token,
					Path:     "/",
					HttpOnly: true,
					SameSite: http.SameSiteStrictMode,
				})
				w.Header().Set("Cache-Control", "no-store")
				raw, err := fs.ReadFile(s.staticRoot, "index.html")
				if err != nil {
					http.Error(w, "missing UI bundle", http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write(raw)
				return
			}
		}
		if !s.isAuthenticated(r) {
			http.Error(w, "401 Unauthorized — launch bili-dl-gui to open a valid session", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		fileServer.ServeHTTP(w, r)
	})

	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.mu.Lock()
		snap := s.snapshotLocked()
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, snap)
	})

	mux.HandleFunc("/api/events", func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeErr(w, http.StatusInternalServerError, "streaming unsupported")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache, no-store")
		w.Header().Set("Connection", "keep-alive")

		ch := make(chan []byte, 64)
		s.mu.Lock()
		s.clients[ch] = struct{}{}
		s.everConnected = true
		s.updateIdleTimerLocked()
		initSnap := s.snapshotLocked()
		s.mu.Unlock()

		if initBytes, err := json.Marshal(sseEvent{Type: "state", State: &initSnap}); err == nil {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", initBytes)
			flusher.Flush()
		}

		defer func() {
			s.mu.Lock()
			delete(s.clients, ch)
			s.updateIdleTimerLocked()
			s.mu.Unlock()
		}()

		keepAlive := time.NewTicker(20 * time.Second)
		defer keepAlive.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case <-s.shutdownCh:
				return
			case msg := <-ch:
				if _, err := w.Write(msg); err != nil {
					return
				}
				flusher.Flush()
			case <-keepAlive.C:
				if _, err := w.Write([]byte(": ping\n\n")); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	})

	mux.HandleFunc("/api/cookies/check", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		st := s.RefreshCookie(true)
		writeJSON(w, http.StatusOK, map[string]any{"ok": st.Ready, "cookie": st})
	})

	mux.HandleFunc("/api/cookies/import", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Filename string `json:"filename"`
			Content  string `json:"content"`
		}
		if err := decodeBody(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "无效请求内容")
			return
		}
		s.mu.Lock()
		cookieDir := s.cookieDir
		s.mu.Unlock()

		imp := ImportCookieContentFn(req.Content, req.Filename, cookieDir, "")
		s.emitMessages(imp.Messages)
		if !imp.Success {
			errTxt := "导入失败，请确认内容为包含 B 站 Cookie 的 Netscape 格式或请求头 key=value; ... 字符串"
			if len(imp.Messages) > 0 {
				errTxt = imp.Messages[len(imp.Messages)-1].Text
			}
			writeErr(w, http.StatusBadRequest, errTxt)
			return
		}

		val := ValidateCookieFn(cookieDir)
		s.emitMessages(val.Messages)
		st := CookieStatus{
			Ready:      val.Valid,
			Uname:      val.Uname,
			StatusText: "Cookie 已失效，请重新登录导出",
		}
		if val.Valid {
			if val.Uname != "" && val.Uname != "?" {
				st.StatusText = "已登录: " + val.Uname
			} else {
				st.StatusText = "本地校验通过"
			}
		}
		s.mu.Lock()
		s.cookie = st
		s.recordCookieStatLocked(cookieDir, st.Ready)
		s.mu.Unlock()
		s.broadcastState()

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     imp.Success && val.Valid,
			"count":  imp.Count,
			"cookie": st,
		})
	})

	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Mode               string `json:"mode"`
			Jobs               int    `json:"jobs"`
			Proxy              string `json:"proxy"`
			ProxyExplicitEmpty bool   `json:"proxyExplicitEmpty"`
			Insecure           bool   `json:"insecure"`
			VideoDir           string `json:"videoDir"`
			AudioDir           string `json:"audioDir"`
			CookieDir          string `json:"cookieDir"`
		}
		if err := decodeBody(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "无效设置参数")
			return
		}
		if !config.IsValidMode(req.Mode) {
			writeErr(w, http.StatusBadRequest, "无效下载模式")
			return
		}

		vDir := paths.ExpandUser(strings.TrimSpace(req.VideoDir))
		if vDir == "" {
			vDir = paths.DefaultVideoDir()
		}
		aDir := paths.ExpandUser(strings.TrimSpace(req.AudioDir))
		if aDir == "" {
			aDir = paths.DefaultAudioDir()
		}
		cDir := paths.ExpandUser(strings.TrimSpace(req.CookieDir))
		if cDir == "" {
			cDir = paths.ConfigDir()
		}
		for _, dir := range []string{cDir, vDir, aDir} {
			if _, err := EnsureDirFn(dir); err != nil {
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("无法创建目录 %s: %v", dir, err))
				return
			}
		}

		proxyVal := strings.TrimSpace(req.Proxy)
		var proxyPtr *string
		if req.ProxyExplicitEmpty {
			empty := ""
			proxyPtr = &empty
			proxyVal = ""
		} else if proxyVal != "" {
			proxyPtr = &proxyVal
		}

		modeVal := req.Mode
		insecVal := req.Insecure
		jobsVal := config.ClampJobs(req.Jobs)
		toSave := settings.Settings{
			Mode:      &modeVal,
			Proxy:     proxyPtr,
			Insecure:  &insecVal,
			Jobs:      &jobsVal,
			VideoDir:  &vDir,
			AudioDir:  &aDir,
			CookieDir: &cDir,
		}

		s.mu.Lock()
		cfgPath := s.configPath
		oldCookieDir := s.cookieDir
		if req.Jobs <= 0 {
			jobsVal = s.jobs
			toSave.Jobs = &jobsVal
		}
		s.mu.Unlock()

		if err := settings.Save(cfgPath, toSave); err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("保存配置文件失败: %v", err))
			return
		}

		resolvedProxy := proxyVal
		if !req.ProxyExplicitEmpty && resolvedProxy == "" {
			resolvedProxy = firstNonEmptyEnv("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy")
		}

		s.mu.Lock()
		s.mode = modeVal
		s.jobs = jobsVal
		s.proxy = resolvedProxy
		s.proxyExplicitEmpty = req.ProxyExplicitEmpty
		s.insecure = insecVal
		s.videoDir = vDir
		s.audioDir = aDir
		s.cookieDir = cDir
		snap := s.snapshotLocked()
		s.mu.Unlock()

		s.emitLog("ok", fmt.Sprintf("[设置] 已保存配置 -> %s", cfgPath))
		s.broadcastState()
		if oldCookieDir != cDir {
			s.bgWG.Add(1)
			go func() {
				defer s.bgWG.Done()
				s.RefreshCookie(false)
			}()
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": snap})
	})

	mux.HandleFunc("/api/toolchain/update", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.mu.Lock()
		if s.job.Running {
			s.mu.Unlock()
			writeErr(w, http.StatusConflict, "当前已有任务正在运行，请稍候")
			return
		}
		tcOpts := toolchain.Options{
			Proxy:    s.proxy,
			Insecure: s.insecure,
		}
		s.job = JobStatus{Running: true, Kind: "toolchain"}
		s.updateIdleTimerLocked()
		s.mu.Unlock()
		s.broadcastState()

		s.bgWG.Add(1)
		go func() {
			defer s.bgWG.Done()
			defer func() {
				s.mu.Lock()
				s.job = JobStatus{}
				s.updateIdleTimerLocked()
				s.mu.Unlock()
				s.broadcastState()
			}()
			s.emitLog("info", "[组件] 开始检查并更新 yt-dlp 与 ffmpeg...")
			res := UpdateDepsFn(tcOpts)
			s.emitMessages(res.Messages)
		}()

		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/download", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Text string `json:"text"`
			Mode string `json:"mode"`
		}
		if err := decodeBody(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "无效下载请求")
			return
		}

		var urls []string
		for _, line := range strings.Split(strings.ReplaceAll(req.Text, "\r\n", "\n"), "\n") {
			t := strings.TrimSpace(line)
			if t != "" && !strings.HasPrefix(t, "#") {
				urls = append(urls, t)
			}
		}
		if len(urls) == 0 {
			writeErr(w, http.StatusBadRequest, "请输入至少一个有效的 B 站视频链接")
			return
		}

		s.mu.Lock()
		if s.job.Running {
			s.mu.Unlock()
			writeErr(w, http.StatusConflict, "当前已有下载或更新任务正在运行")
			return
		}
		mode := req.Mode
		if !config.IsValidMode(mode) {
			mode = s.mode
		} else {
			s.mode = mode
		}
		ctx, cancel := context.WithCancel(context.Background())
		s.cancelJob = cancel
		s.job = JobStatus{
			Running:    true,
			Kind:       "download",
			Current:    0,
			Total:      len(urls),
			CurrentURL: urls[0],
		}
		s.updateIdleTimerLocked()
		s.mu.Unlock()
		s.broadcastState()

		s.bgWG.Add(1)
		jobs := s.jobs
		go func() {
			defer s.bgWG.Done()
			s.runDownloadJob(ctx, urls, mode, jobs)
		}()
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "count": len(urls)})
	})

	mux.HandleFunc("/api/download/cancel", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.mu.Lock()
		cancel := s.cancelJob
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/open-dir", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Kind string `json:"kind"`
		}
		if err := decodeBody(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "无效参数")
			return
		}
		s.mu.Lock()
		var target string
		switch req.Kind {
		case "video":
			target = s.videoDir
		case "audio":
			target = s.audioDir
		case "cookie":
			target = s.cookieDir
		}
		s.mu.Unlock()
		if target == "" {
			writeErr(w, http.StatusBadRequest, "未知目录类型")
			return
		}
		if err := OpenDirFn(target); err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("无法打开目录: %v", err))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": target})
	})

	mux.HandleFunc("/api/shutdown", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		go func() {
			time.Sleep(80 * time.Millisecond)
			s.RequestShutdown()
		}()
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !validLoopbackHost(r.Host) {
			http.Error(w, "403 Forbidden: invalid Host header", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if !s.isAuthenticated(r) {
				writeErr(w, http.StatusUnauthorized, "未授权会话，请重新打开应用窗口")
				return
			}
			if r.Method == http.MethodPost && r.Header.Get("X-Bili-CSRF") != "1" {
				writeErr(w, http.StatusForbidden, "缺少安全请求头 X-Bili-CSRF")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) runDownloadJob(ctx context.Context, urls []string, mode string, jobs int) {
	defer func() {
		s.mu.Lock()
		s.job = JobStatus{}
		s.cancelJob = nil
		s.updateIdleTimerLocked()
		s.mu.Unlock()
		s.broadcastState()
	}()

	s.mu.Lock()
	proxy := s.proxy
	insecure := s.insecure
	videoDir := s.videoDir
	audioDir := s.audioDir
	cookieDir := s.cookieDir
	s.mu.Unlock()

	tcOpts := toolchain.Options{Proxy: proxy, Insecure: insecure}

	ytdlp := FindYtDlpFn()
	if ytdlp == "" {
		res := BootstrapYtDlpFn(tcOpts, false)
		s.emitMessages(res.Messages)
		ytdlp = res.Path
	}
	if ytdlp == "" {
		s.emitLog("error", "[失败] 未能准备 yt-dlp，请检查网络或代理设置后重试")
		return
	}

	ffmpegBin := FindFFmpegFn()
	if ffmpegBin == "" {
		res := BootstrapFFmpegFn(tcOpts, false)
		s.emitMessages(res.Messages)
		ffmpegBin = res.Path
	}
	useAria2c := FindAria2cFn() != ""
	s.broadcastState()

	cookieStatus := s.ensureCookieForJob()
	if !cookieStatus.Ready {
		s.emitLog("error", "[失败] 没有可用的 B 站 Cookie，请点击顶部「导入 Cookie」拖入 .txt 文件或直接粘贴 Cookie（支持 Netscape 或 key=value; ... 格式）")
		return
	}

	total := len(urls)
	workers := config.ClampJobs(jobs)
	if workers > total {
		workers = total
	}
	if total > 1 {
		if workers > 1 {
			s.emitLog("info", fmt.Sprintf("[批量] 开始下载，共 %d 个链接（模式: %s，并发: %d）", total, mode, workers))
		} else {
			s.emitLog("info", fmt.Sprintf("[批量] 开始下载，共 %d 个链接（模式: %s）", total, mode))
		}
	}

	recordHistory := func(u string, res downloader.DownloadResult) {
		item := HistoryItem{
			URL:        u,
			Mode:       mode,
			OutputPath: res.OutputPath,
			Success:    res.Success,
			Time:       time.Now().Format("15:04:05"),
		}
		if item.OutputPath != "" {
			item.OutputPath = filepath.Clean(item.OutputPath)
		}
		s.mu.Lock()
		s.history = append([]HistoryItem{item}, s.history...)
		if len(s.history) > maxHistoryEntries {
			s.history = s.history[:maxHistoryEntries]
		}
		s.mu.Unlock()
		s.broadcastState()
	}

	makeProgressEventHandler := func(u string) func(downloader.ProgressEvent) {
		return func(ev downloader.ProgressEvent) {
			var transferred, speed, eta string
			if ev.TotalBytes > 0 {
				transferred = fmt.Sprintf("%s / %s", downloader.FormatMiB(ev.Downloaded), downloader.FormatMiB(ev.TotalBytes))
			}
			if ev.SpeedBPS > 0 {
				speed = downloader.FormatSpeedMiBps(ev.SpeedBPS)
			}
			if ev.Stage == downloader.StageDownload && !ev.Done {
				eta = downloader.FormatETA(ev.ETASeconds)
			}

			s.mu.Lock()
			s.job.Stage = ev.Stage
			s.job.StageIndex = ev.StageIndex
			s.job.StageLabel = ev.StageLabel
			s.job.Percent = ev.Percent
			s.job.Transferred = transferred
			s.job.Speed = speed
			s.job.ETA = eta
			if ev.CDNHost != "" {
				s.job.CDNHost = ev.CDNHost
			}
			if ev.Streams > 0 {
				s.job.Streams = ev.Streams
			}
			s.job.CurrentURL = u
			cur, tot := s.job.Current, s.job.Total
			cdnHost, streams := s.job.CDNHost, s.job.Streams
			s.mu.Unlock()

			s.broadcast(sseEvent{
				Type:        "progress",
				Stage:       ev.Stage,
				StageIndex:  ev.StageIndex,
				StageLabel:  ev.StageLabel,
				Percent:     ev.Percent,
				Transferred: transferred,
				Speed:       speed,
				ETA:         eta,
				CDNHost:     cdnHost,
				Streams:     streams,
				Raw:         ev.Detail,
				Current:     cur,
				Total:       tot,
				URL:         u,
			})

			if ev.Done && ev.Stage != downloader.StageDownload {
				detail := ev.Detail
				if detail == "" {
					detail = "完成"
				}
				s.emitLog("info", fmt.Sprintf("[%d/%d %s] ✓ %s", ev.StageIndex, ev.StageTotal, ev.StageLabel, detail))
			}
		}
	}

	var failures atomic.Int32
	if workers <= 1 {
		for i, u := range urls {
			if ctx.Err() != nil {
				s.emitLog("warn", "[已取消] 剩余下载队列已停止")
				return
			}

			s.mu.Lock()
			s.job.Current = i + 1
			s.job.CurrentURL = u
			s.job.Stage = downloader.StageResolve
			s.job.StageIndex = 1
			s.job.StageLabel = "解析视频"
			s.job.Percent = 0
			s.job.Transferred = ""
			s.job.Speed = ""
			s.job.ETA = ""
			s.job.CDNHost = ""
			s.job.Streams = 0
			s.mu.Unlock()
			s.broadcastState()

			s.emitLog("info", fmt.Sprintf("[开始] (%d/%d) %s", i+1, total, u))

			dlCfg := downloader.DownloadConfig{
				Mode:            mode,
				VideoDir:        videoDir,
				AudioDir:        audioDir,
				CookiePath:      BiliCookiePathFn(cookieDir),
				Proxy:           proxy,
				Insecure:        insecure,
				YtDlp:           ytdlp,
				FFmpegBin:       ffmpegBin,
				UseAria2c:       useAria2c,
				Context:         ctx,
				OnProgressEvent: makeProgressEventHandler(u),
				OnProgress: func(line string) {
					if p := ParseProgressLine(line); p.IsProgress {
						s.mu.Lock()
						s.job.Stage = downloader.StageDownload
						s.job.StageIndex = 3
						s.job.StageLabel = "高速下载"
						s.job.Percent = p.Percent
						if p.Speed != "" {
							s.job.Speed = p.Speed
						}
						if p.ETA != "" {
							s.job.ETA = p.ETA
						}
						cur, tot := s.job.Current, s.job.Total
						s.mu.Unlock()
						s.broadcast(sseEvent{
							Type:       "progress",
							Stage:      downloader.StageDownload,
							StageIndex: 3,
							StageLabel: "高速下载",
							Percent:    p.Percent,
							Speed:      p.Speed,
							ETA:        p.ETA,
							Raw:        line,
							Current:    cur,
							Total:      tot,
							URL:        u,
						})
						return
					}
					s.emitLog("info", line)
				},
			}

			res := DownloadFn(u, dlCfg)
			s.emitMessages(res.Messages)
			recordHistory(u, res)
			if !res.Success {
				failures.Add(1)
			}
		}
	} else {
		type dlTask struct {
			idx int
			url string
		}
		taskCh := make(chan dlTask, total)
		for i, u := range urls {
			taskCh <- dlTask{idx: i + 1, url: u}
		}
		close(taskCh)

		var started atomic.Int32
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			stagger := time.Duration(w) * BatchStagger
			go func(delay time.Duration) {
				defer wg.Done()
				if delay > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(delay):
					}
				}
				for task := range taskCh {
					if ctx.Err() != nil {
						return
					}
					curNum := int(started.Add(1))
					s.mu.Lock()
					s.job.Current = curNum
					s.job.CurrentURL = task.url
					s.mu.Unlock()
					s.broadcastState()

					s.emitLog("info", fmt.Sprintf("[开始] (%d/%d) %s", task.idx, total, task.url))

					u := task.url
					dlCfg := downloader.DownloadConfig{
						Mode:            mode,
						VideoDir:        videoDir,
						AudioDir:        audioDir,
						CookiePath:      BiliCookiePathFn(cookieDir),
						Proxy:           proxy,
						Insecure:        insecure,
						YtDlp:           ytdlp,
						FFmpegBin:       ffmpegBin,
						UseAria2c:       useAria2c,
						Context:         ctx,
						OnProgressEvent: makeProgressEventHandler(u),
						OnProgress: func(line string) {
							if p := ParseProgressLine(line); p.IsProgress {
								s.mu.Lock()
								s.job.Percent = p.Percent
								if p.Speed != "" {
									s.job.Speed = p.Speed
								}
								if p.ETA != "" {
									s.job.ETA = p.ETA
								}
								s.job.CurrentURL = u
								cur, tot := s.job.Current, s.job.Total
								s.mu.Unlock()
								s.broadcast(sseEvent{
									Type:    "progress",
									Percent: p.Percent,
									Speed:   p.Speed,
									ETA:     p.ETA,
									Raw:     line,
									Current: cur,
									Total:   tot,
									URL:     u,
								})
								return
							}
							s.emitLog("info", line)
						},
					}

					res := DownloadFn(u, dlCfg)
					s.emitMessages(res.Messages)
					recordHistory(u, res)
					if !res.Success {
						failures.Add(1)
					}
				}
			}(stagger)
		}
		wg.Wait()
		if ctx.Err() != nil {
			s.emitLog("warn", "[已取消] 剩余下载队列已停止")
			return
		}
	}

	if total > 1 {
		failCount := int(failures.Load())
		if failCount > 0 {
			s.emitLog("warn", fmt.Sprintf("[批量] 完成: %d 成功, %d 失败", total-failCount, failCount))
		} else {
			s.emitLog("ok", fmt.Sprintf("[批量] 全部完成: %d 个链接", total))
		}
	}
}

// Run starts the loopback Web UI server, opens the desktop app window unless
// cfg.NoOpen is true, and blocks until shutdown is requested or an OS signal arrives.
func Run(cfg Config) error {
	srv, err := NewServer(cfg)
	if err != nil {
		return err
	}

	addr := cfg.ListenAddr
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("无法绑定本地端口 (%s): %w", addr, err)
	}

	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if serveErr := httpSrv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()

	// Non-blocking initial cookie check so window startup is instantaneous.
	srv.bgWG.Add(1)
	go func() {
		defer srv.bgWG.Done()
		srv.RefreshCookie(false)
	}()

	launchURL := fmt.Sprintf("http://%s/?token=%s", ln.Addr().String(), srv.Token())
	if cfg.OnReady != nil {
		cfg.OnReady(launchURL)
	}
	if !cfg.NoOpen {
		_ = OpenWindowFn(launchURL)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	select {
	case serveErr := <-errCh:
		return serveErr
	case <-sigCh:
	case <-srv.ShutdownDone():
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
	srv.WaitBackground()
	return nil
}

// Main is the process entrypoint for the standalone windowed GUI executable (bili-dl-gui).
func Main(argv []string) int {
	var cfg Config
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		next := func() (string, bool) {
			if i+1 >= len(argv) {
				return "", false
			}
			i++
			return argv[i], true
		}
		switch {
		case arg == "--no-open":
			cfg.NoOpen = true
		case arg == "-k" || arg == "--insecure":
			cfg.Insecure = true
			cfg.HasCLIInsecure = true
		case arg == "-a" || arg == "--audio":
			cfg.Mode = "a"
		case arg == "-v" || arg == "--video":
			cfg.Mode = "v"
		case arg == "--all":
			cfg.Mode = "all"
		case arg == "-j" || arg == "--jobs":
			if v, ok := next(); ok {
				if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 1 {
					cfg.Jobs = config.ClampJobs(n)
					cfg.HasCLIJobs = true
				}
			}
		case strings.HasPrefix(arg, "--jobs="):
			if n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(arg, "--jobs="))); err == nil && n >= 1 {
				cfg.Jobs = config.ClampJobs(n)
				cfg.HasCLIJobs = true
			}
		case arg == "--proxy":
			if v, ok := next(); ok {
				cfg.Proxy = v
				cfg.HasCLIProxy = true
			}
		case strings.HasPrefix(arg, "--proxy="):
			cfg.Proxy = strings.TrimPrefix(arg, "--proxy=")
			cfg.HasCLIProxy = true
		case arg == "--config":
			if v, ok := next(); ok {
				cfg.ConfigPath = paths.ExpandUser(v)
			}
		case strings.HasPrefix(arg, "--config="):
			cfg.ConfigPath = paths.ExpandUser(strings.TrimPrefix(arg, "--config="))
		case arg == "--cookie-dir":
			if v, ok := next(); ok {
				cfg.CookieDir = paths.ExpandUser(v)
			}
		case strings.HasPrefix(arg, "--cookie-dir="):
			cfg.CookieDir = paths.ExpandUser(strings.TrimPrefix(arg, "--cookie-dir="))
		case arg == "--output-dir":
			if v, ok := next(); ok {
				cfg.VideoDir = paths.ExpandUser(v)
			}
		case strings.HasPrefix(arg, "--output-dir="):
			cfg.VideoDir = paths.ExpandUser(strings.TrimPrefix(arg, "--output-dir="))
		case arg == "--audio-dir":
			if v, ok := next(); ok {
				cfg.AudioDir = paths.ExpandUser(v)
			}
		case strings.HasPrefix(arg, "--audio-dir="):
			cfg.AudioDir = paths.ExpandUser(strings.TrimPrefix(arg, "--audio-dir="))
		}
	}

	if err := Run(cfg); err != nil {
		return 1
	}
	return 0
}
