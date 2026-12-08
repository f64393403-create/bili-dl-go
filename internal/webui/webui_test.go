package webui_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/cookiestore"
	"github.com/f64393403-create/bili-dl-go/internal/downloader"
	"github.com/f64393403-create/bili-dl-go/internal/paths"
	"github.com/f64393403-create/bili-dl-go/internal/settings"
	"github.com/f64393403-create/bili-dl-go/internal/toolchain"
	"github.com/f64393403-create/bili-dl-go/internal/webui"
)

func setupWebUI(t *testing.T) string {
	t.Helper()
	origGOOS := webui.GOOS
	origLook := webui.LookPathFn
	origStat := webui.StatFn
	origStart := webui.StartCmdFn
	origOpenWin := webui.OpenWindowFn
	origOpenDir := webui.OpenDirFn
	origPickDir := webui.PickDirFn
	origFindFF := webui.FindFFmpegFn
	origStagger := webui.BatchStagger
	origBootFF := webui.BootstrapFFmpegFn
	origUpdate := webui.UpdateDepsFn
	origEnsureCookie := webui.EnsureCookieFn
	origValCookie := webui.ValidateCookieFn
	origImportCookie := webui.ImportCookieContentFn
	origCookiePath := webui.BiliCookiePathFn
	origDownload := webui.DownloadFn
	origEnsureDir := webui.EnsureDirFn
	origHome := paths.HomeDir

	tmpHome := t.TempDir()
	paths.HomeDir = func() string { return tmpHome }
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpHome, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmpHome, ".local", "share"))
	t.Setenv("XDG_DOWNLOAD_DIR", filepath.Join(tmpHome, "Downloads"))
	t.Setenv("APPDATA", filepath.Join(tmpHome, "AppData"))
	t.Setenv("LOCALAPPDATA", filepath.Join(tmpHome, "LocalAppData"))

	webui.FindFFmpegFn = func() string { return "/managed/ffmpeg" }
	webui.BatchStagger = 0
	webui.BootstrapFFmpegFn = func(toolchain.Options, bool) toolchain.ToolResult { return toolchain.ToolResult{} }
	webui.EnsureCookieFn = func(string) cookiestore.EnsureResult {
		return cookiestore.EnsureResult{Ready: true}
	}
	webui.ValidateCookieFn = func(string) cookiestore.ValidationResult {
		return cookiestore.ValidationResult{Valid: true, Uname: "tester"}
	}
	webui.OpenWindowFn = func(string) error { return nil }
	webui.OpenDirFn = func(string) error { return nil }
	webui.PickDirFn = func(string, string) (string, bool, error) { return "", true, nil }

	t.Cleanup(func() {
		webui.GOOS = origGOOS
		webui.LookPathFn = origLook
		webui.StatFn = origStat
		webui.StartCmdFn = origStart
		webui.OpenWindowFn = origOpenWin
		webui.OpenDirFn = origOpenDir
		webui.PickDirFn = origPickDir
		webui.FindFFmpegFn = origFindFF
		webui.BatchStagger = origStagger
		webui.BootstrapFFmpegFn = origBootFF
		webui.UpdateDepsFn = origUpdate
		webui.EnsureCookieFn = origEnsureCookie
		webui.ValidateCookieFn = origValCookie
		webui.ImportCookieContentFn = origImportCookie
		webui.BiliCookiePathFn = origCookiePath
		webui.DownloadFn = origDownload
		webui.EnsureDirFn = origEnsureDir
		paths.HomeDir = origHome
	})

	return tmpHome
}

func TestSecurityGuardsHostTokenAndCSRF(t *testing.T) {
	setupWebUI(t)
	srv, err := webui.NewServer(webui.Config{NoOpen: true})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. DNS rebinding check: non-loopback Host rejected with 403
	rEvil := httptest.NewRequest(http.MethodGet, "http://evil.example.com/api/state", nil)
	rEvil.Header.Set("X-Bili-Token", srv.Token())
	wEvil := httptest.NewRecorder()
	h.ServeHTTP(wEvil, rEvil)
	if wEvil.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on evil Host, got %d", wEvil.Code)
	}

	// 2. Unauthenticated request rejected with 401
	rUnauth := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/state", nil)
	wUnauth := httptest.NewRecorder()
	h.ServeHTTP(wUnauth, rUnauth)
	if wUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", wUnauth.Code)
	}

	// 3. Initial GET /?token=... exchanges into HttpOnly SameSite=Strict cookie
	rBoot := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/?token="+srv.Token(), nil)
	wBoot := httptest.NewRecorder()
	h.ServeHTTP(wBoot, rBoot)
	if wBoot.Code != http.StatusOK || !strings.Contains(wBoot.Body.String(), "bili-dl") {
		t.Fatalf("expected 200 HTML on valid token bootstrap, got %d", wBoot.Code)
	}
	cookies := wBoot.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected HttpOnly SameSite=Strict cookie, got %+v", cookies)
	}

	// 4. POST without X-Bili-CSRF rejected with 403 even with valid session cookie
	rNoCSRF := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/cookies/check", strings.NewReader("{}"))
	rNoCSRF.AddCookie(cookies[0])
	wNoCSRF := httptest.NewRecorder()
	h.ServeHTTP(wNoCSRF, rNoCSRF)
	if wNoCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without X-Bili-CSRF, got %d", wNoCSRF.Code)
	}
}

func TestEndpointsSettingsCookiesOpenDirPickDirAndShutdown(t *testing.T) {
	tmp := setupWebUI(t)
	cfgPath := filepath.Join(tmp, "config.toml")
	srv, err := webui.NewServer(webui.Config{ConfigPath: cfgPath, NoOpen: true})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	doAuth := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:9000"+path, strings.NewReader(body))
		req.Header.Set("X-Bili-Token", srv.Token())
		if method == http.MethodPost {
			req.Header.Set("X-Bili-CSRF", "1")
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// 1. GET /api/state
	wState := doAuth(http.MethodGet, "/api/state", "")
	if wState.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d", wState.Code)
	}
	var snap webui.StateSnapshot
	if err := json.Unmarshal(wState.Body.Bytes(), &snap); err != nil || snap.Version != config.Version || !snap.Toolchain.FFmpegReady {
		t.Fatalf("invalid state snapshot: %+v, err=%v", snap, err)
	}

	// 2. POST /api/settings persists config.toml & updates state
	vDir := filepath.Join(tmp, "v_out")
	aDir := filepath.Join(tmp, "a_out")
	cDir := filepath.Join(tmp, "c_out")
	settingsBody, _ := json.Marshal(map[string]any{
		"mode":               "a",
		"proxy":              "",
		"proxyExplicitEmpty": true,
		"insecure":           true,
		"videoDir":           vDir,
		"audioDir":           aDir,
		"cookieDir":          cDir,
	})
	if wSave := doAuth(http.MethodPost, "/api/settings", string(settingsBody)); wSave.Code != http.StatusOK {
		t.Fatalf("POST /api/settings failed: %d %s", wSave.Code, wSave.Body.String())
	}
	srv.WaitBackground()
	loaded, err := settings.Load(cfgPath)
	if err != nil || loaded.Mode == nil || *loaded.Mode != "a" || loaded.Proxy == nil || *loaded.Proxy != "" || !*loaded.Insecure {
		t.Fatalf("saved TOML mismatch: %+v, err=%v", loaded, err)
	}
	if wBadMode := doAuth(http.MethodPost, "/api/settings", `{"mode":"invalid"}`); wBadMode.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid mode, got %d", wBadMode.Code)
	}

	// 3. POST /api/cookies/import & /api/cookies/check
	sample, err := os.ReadFile(filepath.Join("..", "..", "testdata", "sample_cookies_all.txt"))
	if err != nil {
		t.Fatal(err)
	}
	impBody, _ := json.Marshal(map[string]string{
		"filename": "export.txt",
		"content":  string(sample),
	})
	wImp := doAuth(http.MethodPost, "/api/cookies/import", string(impBody))
	if wImp.Code != http.StatusOK || !strings.Contains(wImp.Body.String(), "tester") {
		t.Fatalf("cookie import failed: %d %s", wImp.Code, wImp.Body.String())
	}
	hdrSample, err := os.ReadFile(filepath.Join("..", "..", "testdata", "sample_cookie_header.txt"))
	if err != nil {
		t.Fatal(err)
	}
	hdrImpBody, _ := json.Marshal(map[string]string{
		"filename": "cookie.txt",
		"content":  string(hdrSample),
	})
	if wHdrImp := doAuth(http.MethodPost, "/api/cookies/import", string(hdrImpBody)); wHdrImp.Code != http.StatusOK {
		t.Fatalf("header cookie.txt import failed: %d %s", wHdrImp.Code, wHdrImp.Body.String())
	}
	if wImpBad := doAuth(http.MethodPost, "/api/cookies/import", `{"content":"no-bili"}`); wImpBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on non-bili cookie content, got %d", wImpBad.Code)
	}
	if wChk := doAuth(http.MethodPost, "/api/cookies/check", "{}"); wChk.Code != http.StatusOK {
		t.Fatalf("cookie check failed: %d", wChk.Code)
	}

	// 4. POST /api/open-dir only accepts whitelisted enum values
	var openedDir string
	webui.OpenDirFn = func(p string) error {
		openedDir = p
		return nil
	}
	if wOpen := doAuth(http.MethodPost, "/api/open-dir", `{"kind":"video"}`); wOpen.Code != http.StatusOK || openedDir != vDir {
		t.Fatalf("open-dir video failed: code=%d dir=%q", wOpen.Code, openedDir)
	}
	if wOpenBad := doAuth(http.MethodPost, "/api/open-dir", `{"kind":"../../etc"}`); wOpenBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid dir kind, got %d", wOpenBad.Code)
	}

	// 5. POST /api/pick-dir (native folder picker dialog: cancel, non-persist browse, persist quick-save, error, invalid kind)
	if wPickGet := doAuth(http.MethodGet, "/api/pick-dir", ""); wPickGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET /api/pick-dir, got %d", wPickGet.Code)
	}
	if wPickBad := doAuth(http.MethodPost, "/api/pick-dir", `{"kind":"unknown"}`); wPickBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid pick-dir kind, got %d", wPickBad.Code)
	}

	// 5a. Cancelled folder dialog
	webui.PickDirFn = func(string, string) (string, bool, error) {
		return "", true, nil
	}
	wCancelPick := doAuth(http.MethodPost, "/api/pick-dir", `{"kind":"video","persist":true}`)
	if wCancelPick.Code != http.StatusOK || !strings.Contains(wCancelPick.Body.String(), `"cancelled":true`) {
		t.Fatalf("expected cancelled:true, got %d %s", wCancelPick.Code, wCancelPick.Body.String())
	}

	// 5b. Non-persisted Settings modal browse forwards custom current dir
	pickedBrowseDir := filepath.Join(tmp, "picked_browse_audio")
	var gotInitialDir string
	webui.PickDirFn = func(initial, _ string) (string, bool, error) {
		gotInitialDir = initial
		return pickedBrowseDir, false, nil
	}
	browseReq, _ := json.Marshal(map[string]any{
		"kind":    "audio",
		"current": filepath.Join(tmp, "custom_start"),
		"persist": false,
	})
	wBrowse := doAuth(http.MethodPost, "/api/pick-dir", string(browseReq))
	if wBrowse.Code != http.StatusOK || gotInitialDir != filepath.Join(tmp, "custom_start") || !strings.Contains(wBrowse.Body.String(), "picked_browse_audio") {
		t.Fatalf("browse pick-dir mismatch: code=%d init=%q body=%s", wBrowse.Code, gotInitialDir, wBrowse.Body.String())
	}

	// 5c. Persisted Download Studio quick-picker updates state AND config.toml immediately
	pickedVideoDir := filepath.Join(tmp, "picked_new_videos")
	webui.PickDirFn = func(initial, _ string) (string, bool, error) {
		gotInitialDir = initial
		return pickedVideoDir, false, nil
	}
	wPersistPick := doAuth(http.MethodPost, "/api/pick-dir", `{"kind":"video","persist":true}`)
	if wPersistPick.Code != http.StatusOK || gotInitialDir != vDir {
		t.Fatalf("persisted pick-dir failed: code=%d init=%q body=%s", wPersistPick.Code, gotInitialDir, wPersistPick.Body.String())
	}
	reloadedCfg, err := settings.Load(cfgPath)
	if err != nil || reloadedCfg.VideoDir == nil || *reloadedCfg.VideoDir != pickedVideoDir {
		t.Fatalf("expected config.toml video_dir updated to %q, got %+v (err=%v)", pickedVideoDir, reloadedCfg, err)
	}

	// 5d. Native picker failure returns 500 cleanly
	webui.PickDirFn = func(string, string) (string, bool, error) {
		return "", false, errors.New("dialog unavailable")
	}
	if wPickErr := doAuth(http.MethodPost, "/api/pick-dir", `{"kind":"video","persist":true}`); wPickErr.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on picker error, got %d", wPickErr.Code)
	}

	// 6. POST /api/shutdown closes ShutdownDone
	if wShut := doAuth(http.MethodPost, "/api/shutdown", "{}"); wShut.Code != http.StatusOK {
		t.Fatalf("shutdown failed: %d", wShut.Code)
	}
	select {
	case <-srv.ShutdownDone():
	case <-time.After(time.Second):
		t.Fatal("expected ShutdownDone closed after /api/shutdown")
	}
}

func TestDownloadAndToolchainJobsAndIdleAutoShutdown(t *testing.T) {
	tmp := setupWebUI(t)

	// Stub DownloadFn to emit structured 4-stage progress events and succeed
	webui.DownloadFn = func(u string, cfg downloader.DownloadConfig) downloader.DownloadResult {
		if cfg.OnProgressEvent != nil {
			cfg.OnProgressEvent(downloader.ProgressEvent{
				Stage:      downloader.StageDownload,
				StageIndex: 3,
				StageTotal: 4,
				StageLabel: "高速下载",
				Percent:    65.0,
				Downloaded: 13 << 20,
				TotalBytes: 20 << 20,
				SpeedBPS:   25 << 20,
				ETASeconds: 1,
				CDNHost:    "upos-sz-mirrorakam.akamaized.net",
				Streams:    32,
			})
		}
		if cfg.OnProgress != nil {
			cfg.OnProgress("muxing streams")
		}
		return downloader.DownloadResult{
			Success:    true,
			OutputPath: filepath.Join(tmp, "out.mp4"),
			Messages:   []config.Message{{Level: "ok", Text: "[完成!] 视频已保存"}},
		}
	}
	webui.UpdateDepsFn = func(toolchain.Options) toolchain.UpdateResult {
		return toolchain.UpdateResult{
			Success:  true,
			Messages: []config.Message{{Level: "ok", Text: "[OK] 组件已更新"}},
		}
	}

	var launchURL string
	readyCh := make(chan struct{})
	runDone := make(chan error, 1)
	go func() {
		runDone <- webui.Run(webui.Config{
			NoOpen:    true,
			IdleGrace: 120 * time.Millisecond,
			OnReady: func(u string) {
				launchURL = u
				close(readyCh)
			},
		})
	}()

	select {
	case <-readyCh:
	case <-time.After(2 * time.Second):
		t.Fatal("server failed to become ready")
	}

	// Extract base URL and token
	parts := strings.Split(launchURL, "/?token=")
	baseURL, tok := parts[0], parts[1]

	// Connect SSE client
	sseCtx, cancelSSE := context.WithCancel(context.Background())
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, baseURL+"/api/events", nil)
	sseReq.Header.Set("X-Bili-Token", tok)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE connect failed: %v", err)
	}

	var mu sync.Mutex
	var events []string
	go func() {
		scanner := bufio.NewScanner(sseResp.Body)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				mu.Lock()
				events = append(events, line)
				mu.Unlock()
			}
		}
	}()

	postAPI := func(path, body string) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, baseURL+path, bytes.NewBufferString(body))
		req.Header.Set("X-Bili-Token", tok)
		req.Header.Set("X-Bili-CSRF", "1")
		req.Header.Set("Content-Type", "application/json")
		resp, reqErr := http.DefaultClient.Do(req)
		if reqErr != nil {
			t.Fatalf("POST %s failed: %v", path, reqErr)
		}
		return resp
	}

	// Trigger download job
	dlResp := postAPI("/api/download", `{"text":"# comment\nhttps://www.bilibili.com/video/BV1","mode":"all"}`)
	_ = dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 from /api/download, got %d", dlResp.StatusCode)
	}

	// Wait until history reflects completion
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		stReq, _ := http.NewRequest(http.MethodGet, baseURL+"/api/state", nil)
		stReq.Header.Set("X-Bili-Token", tok)
		stResp, stErr := http.DefaultClient.Do(stReq)
		if stErr == nil {
			raw, _ := io.ReadAll(stResp.Body)
			_ = stResp.Body.Close()
			if strings.Contains(string(raw), "out.mp4") && !strings.Contains(string(raw), `"running":true`) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Trigger toolchain update job and wait until job returns to idle
	tcResp := postAPI("/api/toolchain/update", "{}")
	_ = tcResp.Body.Close()
	if tcResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 from /api/toolchain/update, got %d", tcResp.StatusCode)
	}
	tcDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(tcDeadline) {
		stReq, _ := http.NewRequest(http.MethodGet, baseURL+"/api/state", nil)
		stReq.Header.Set("X-Bili-Token", tok)
		stResp, stErr := http.DefaultClient.Do(stReq)
		if stErr == nil {
			raw, _ := io.ReadAll(stResp.Body)
			_ = stResp.Body.Close()
			if !strings.Contains(string(raw), `"running":true`) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	joined := strings.Join(events, "\n")
	mu.Unlock()
	if !strings.Contains(joined, `"type":"progress"`) || !strings.Contains(joined, "65") {
		t.Fatalf("expected SSE progress event in %s", joined)
	}

	// Disconnect SSE -> server should auto-shutdown cleanly after IdleGrace (120ms)!
	cancelSSE()

	select {
	case runErr := <-runDone:
		if runErr != nil {
			t.Fatalf("Run returned error: %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("expected server to auto-exit after last SSE client disconnected")
	}
}

func TestLauncherCrossPlatform(t *testing.T) {
	tmp := setupWebUI(t)

	var launched []string
	webui.StartCmdFn = func(name string, args ...string) error {
		launched = append(launched, name+" "+strings.Join(args, " "))
		return nil
	}

	// 1. Windows with Edge installed -> uses --app=...
	webui.GOOS = "windows"
	pf := filepath.Join(tmp, "ProgramFiles")
	edgeExe := filepath.Join(pf, "Microsoft", "Edge", "Application", "msedge.exe")
	_ = os.MkdirAll(filepath.Dir(edgeExe), 0o755)
	_ = os.WriteFile(edgeExe, []byte("exe"), 0o755)
	t.Setenv("ProgramFiles(x86)", "")
	t.Setenv("ProgramFiles", pf)
	if err := webui.DefaultOpenWindow("http://127.0.0.1:1234/"); err != nil {
		t.Fatal(err)
	}
	if len(launched) != 1 || !strings.Contains(launched[0], "--app=http://127.0.0.1:1234/") {
		t.Fatalf("expected Edge --app launch, got %v", launched)
	}

	// 2. Windows fallback to rundll32 when no Chromium browser exists
	launched = nil
	t.Setenv("ProgramFiles", "")
	t.Setenv("LOCALAPPDATA", "")
	webui.LookPathFn = func(string) (string, error) { return "", errors.New("missing") }
	_ = webui.DefaultOpenWindow("http://127.0.0.1:1234/")
	if len(launched) != 1 || !strings.HasPrefix(launched[0], "rundll32 ") {
		t.Fatalf("expected rundll32 fallback, got %v", launched)
	}
	_ = webui.DefaultOpenDir(filepath.Join(tmp, "Videos"))
	if !strings.HasPrefix(launched[len(launched)-1], "explorer.exe ") {
		t.Fatalf("expected explorer.exe for DefaultOpenDir on Windows, got %v", launched)
	}

	// 3. macOS & Linux fallbacks
	webui.StatFn = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	webui.GOOS = "darwin"
	_ = webui.DefaultOpenWindow("http://127.0.0.1:1234/")
	_ = webui.DefaultOpenDir(filepath.Join(tmp, "Videos"))
	webui.GOOS = "linux"
	_ = webui.DefaultOpenWindow("http://127.0.0.1:1234/")
	_ = webui.DefaultOpenDir(filepath.Join(tmp, "Videos"))
	if len(launched) < 6 {
		t.Fatalf("expected darwin/linux launches recorded, got %v", launched)
	}
}

func TestMainFlagsCancelAndJobErrorBranches(t *testing.T) {
	tmp := setupWebUI(t)

	// 1. Cancel endpoint & missing ffmpeg / missing cookie branches in runDownloadJob
	srv, err := webui.NewServer(webui.Config{NoOpen: true})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	post := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080"+path, strings.NewReader(body))
		r.Header.Set("X-Bili-Token", srv.Token())
		r.Header.Set("X-Bili-CSRF", "1")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	if w := post("/api/download", `{"text":"   \n# only comment"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on empty URL list, got %d", w.Code)
	}
	if w := post("/api/download/cancel", "{}"); w.Code != http.StatusOK {
		t.Fatalf("expected 200 on idle cancel, got %d", w.Code)
	}

	// Missing cookie branch (with ffmpeg also absent -> auto-bootstrap attempted gracefully)
	webui.FindFFmpegFn = func() string { return "" }
	webui.EnsureCookieFn = func(string) cookiestore.EnsureResult { return cookiestore.EnsureResult{Ready: false} }
	if w := post("/api/download", `{"text":"https://bilibili.com/video/BV1"}`); w.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", w.Code)
	}
	srv.WaitBackground()

	// 1.5 Cookie TTL cache hit + parallel batch download (jobs=2)
	cDir := filepath.Join(tmp, "cached_cookies")
	_ = os.MkdirAll(cDir, 0o755)
	cFile := cookiestore.BiliCookiePath(cDir)
	_ = os.WriteFile(cFile, []byte("# Netscape HTTP Cookie File\n.bilibili.com\tTRUE\t/\tFALSE\t0\tSESSDATA\tx\n"), 0o600)
	srvPar, err := webui.NewServer(webui.Config{CookieDir: cDir, Jobs: 2, HasCLIJobs: true, NoOpen: true})
	if err != nil {
		t.Fatal(err)
	}
	hPar := srvPar.Handler()
	postPar := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080"+path, strings.NewReader(body))
		r.Header.Set("X-Bili-Token", srvPar.Token())
		r.Header.Set("X-Bili-CSRF", "1")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		hPar.ServeHTTP(w, r)
		return w
	}
	ensureCalls := 0
	webui.EnsureCookieFn = func(string) cookiestore.EnsureResult {
		ensureCalls++
		return cookiestore.EnsureResult{Ready: true, Uname: "cached_user"}
	}
	webui.DownloadFn = func(u string, cfg downloader.DownloadConfig) downloader.DownloadResult {
		if cfg.OnProgressEvent != nil {
			cfg.OnProgressEvent(downloader.ProgressEvent{
				Stage:      downloader.StageDownload,
				StageIndex: 3,
				StageTotal: 4,
				StageLabel: "高速下载",
				Percent:    50,
			})
		}
		return downloader.DownloadResult{Success: true, OutputPath: filepath.Join(tmp, "ok.mp4")}
	}
	srvPar.RefreshCookie(false)
	if ensureCalls != 1 {
		t.Fatalf("expected 1 EnsureCookie call during RefreshCookie, got %d", ensureCalls)
	}
	if w := postPar("/api/download", `{"text":"https://bili/1\nhttps://bili/2"}`); w.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for parallel batch download, got %d", w.Code)
	}
	srvPar.WaitBackground()
	if ensureCalls != 1 {
		t.Fatalf("expected cached cookie reuse (ensureCalls=1), got %d", ensureCalls)
	}

	// 2. webui.Main flag parsing with immediate shutdown via OpenWindowFn hook
	doneCh := make(chan int, 1)
	webui.OpenWindowFn = func(launchURL string) error {
		parts := strings.Split(launchURL, "/?token=")
		req, _ := http.NewRequest(http.MethodPost, parts[0]+"/api/shutdown", strings.NewReader("{}"))
		req.Header.Set("X-Bili-Token", parts[1])
		req.Header.Set("X-Bili-CSRF", "1")
		resp, reqErr := http.DefaultClient.Do(req)
		if reqErr == nil {
			_ = resp.Body.Close()
		}
		return nil
	}
	go func() {
		doneCh <- webui.Main([]string{
			"-a", "-k",
			"--jobs=2",
			"--proxy=http://127.0.0.1:7890",
			"--config=" + filepath.Join(tmp, "c.toml"),
			"--cookie-dir=" + filepath.Join(tmp, "cookies"),
			"--output-dir=" + filepath.Join(tmp, "v"),
			"--audio-dir=" + filepath.Join(tmp, "a"),
		})
	}()
	select {
	case rc := <-doneCh:
		if rc != 0 {
			t.Fatalf("expected Main exit 0, got %d", rc)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("webui.Main timed out")
	}
}
