package bilidl_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/f64393403-create/bili-dl-go/bilidl"
	"github.com/f64393403-create/bili-dl-go/internal/cookiestore"
	"github.com/f64393403-create/bili-dl-go/internal/downloader"
	"github.com/f64393403-create/bili-dl-go/internal/ffmpeg"
	"github.com/f64393403-create/bili-dl-go/internal/paths"
	"github.com/f64393403-create/bili-dl-go/internal/toolchain"
)

func setupSDKTest(t *testing.T) string {
	t.Helper()
	origHome := paths.HomeDir
	origNav := cookiestore.NavProbeFn
	origAPI := downloader.BiliAPIBaseURL
	origMirrors := downloader.UPOSMirrors
	origMux := downloader.MuxMP4Fn
	origRemux := downloader.RemuxAudioStreamFn
	origLook := toolchain.LookPathFn
	origWD := bilidl.WorkDirFn

	tmpHome := t.TempDir()
	workDir := filepath.Join(tmpHome, "workdir")
	_ = os.MkdirAll(workDir, 0o755)
	paths.HomeDir = func() string { return tmpHome }
	bilidl.WorkDirFn = func() (string, error) { return workDir, nil }
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpHome, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmpHome, ".local", "share"))
	t.Setenv("XDG_DOWNLOAD_DIR", filepath.Join(tmpHome, "Downloads"))
	t.Setenv("APPDATA", filepath.Join(tmpHome, "AppData"))
	t.Setenv("LOCALAPPDATA", filepath.Join(tmpHome, "LocalAppData"))
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(k, "")
	}

	cookiestore.NavProbeFn = func(string) (map[string]any, string) {
		return map[string]any{
			"code": float64(0),
			"data": map[string]any{"isLogin": true, "uname": "sdk_user"},
		}, ""
	}
	toolchain.LookPathFn = func(string) (string, error) { return "/usr/bin/ffmpeg", nil }
	downloader.UPOSMirrors = nil
	downloader.ResetWBICache()
	downloader.ResetDNSCache()

	t.Cleanup(func() {
		paths.HomeDir = origHome
		bilidl.WorkDirFn = origWD
		cookiestore.NavProbeFn = origNav
		downloader.BiliAPIBaseURL = origAPI
		downloader.UPOSMirrors = origMirrors
		downloader.MuxMP4Fn = origMux
		downloader.RemuxAudioStreamFn = origRemux
		toolchain.LookPathFn = origLook
		downloader.ResetWBICache()
		downloader.ResetDNSCache()
	})
	return tmpHome
}

func serveRange(w http.ResponseWriter, r *http.Request, data []byte) {
	rng := r.Header.Get("Range")
	if !strings.HasPrefix(rng, "bytes=") {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
		return
	}
	parts := strings.Split(strings.TrimPrefix(rng, "bytes="), "-")
	start, _ := strconv.Atoi(parts[0])
	end := len(data) - 1
	if len(parts) == 2 && parts[1] != "" {
		if e, err := strconv.Atoi(parts[1]); err == nil && e < end {
			end = e
		}
	}
	slice := data[start : end+1]
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
	w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(slice)
}

func TestVersionDirsCookiesAndProgressFormatting(t *testing.T) {
	tmp := setupSDKTest(t)

	if v := bilidl.Version(); v == "" {
		t.Fatal("Version() returned empty string")
	}
	if bilidl.DefaultConfigDir() == "" || bilidl.DefaultVideoDir() == "" || bilidl.DefaultAudioDir() == "" {
		t.Fatal("expected non-empty OS default directories")
	}
	if ff := bilidl.FindFFmpeg(); ff != "/usr/bin/ffmpeg" {
		t.Fatalf("FindFFmpeg() = %q", ff)
	}
	if ff, _, err := bilidl.EnsureFFmpeg("", false); err != nil || ff != "/usr/bin/ffmpeg" {
		t.Fatalf("EnsureFFmpeg() = %q, err=%v", ff, err)
	}

	line := bilidl.FormatProgressLine(bilidl.ProgressEvent{
		Stage:      bilidl.StageDownload,
		StageIndex: 3,
		StageTotal: 4,
		StageLabel: "高速下载",
		Percent:    50,
		Downloaded: 5 << 20,
		TotalBytes: 10 << 20,
		SpeedBPS:   20 << 20,
		ETASeconds: 1,
	})
	if !strings.Contains(line, "50.0%") {
		t.Fatalf("unexpected progress line: %q", line)
	}

	// Missing cookie returns ErrCookieNotReady
	emptyDir := filepath.Join(tmp, "empty_cookies")
	if _, err := bilidl.EnsureCookie(emptyDir); !errors.Is(err, bilidl.ErrCookieNotReady) {
		t.Fatalf("expected ErrCookieNotReady, got %v", err)
	}

	// ImportCookieText with HTTP Cookie header string
	cookieDir := filepath.Join(tmp, "imported_cookies")
	st, err := bilidl.ImportCookieText("buvid3=abc; SESSDATA=sess_val; bili_jct=csrf_val", "header", cookieDir)
	if err != nil || !st.Ready || st.Username != "sdk_user" {
		t.Fatalf("ImportCookieText failed: st=%+v err=%v", st, err)
	}

	// EnsureCookie now succeeds on cookieDir
	st2, err := bilidl.EnsureCookie(cookieDir)
	if err != nil || !st2.Ready {
		t.Fatalf("EnsureCookie failed: st=%+v err=%v", st2, err)
	}

	// ImportCookieFile with header cookie.txt
	hdrFile := filepath.Join(tmp, "cookie.txt")
	_ = os.WriteFile(hdrFile, []byte("SESSDATA=file_sess; bili_jct=file_csrf\n"), 0o600)
	fileDir := filepath.Join(tmp, "file_cookies")
	st3, err := bilidl.ImportCookieFile(hdrFile, fileDir)
	if err != nil || !st3.Ready {
		t.Fatalf("ImportCookieFile failed: st=%+v err=%v", st3, err)
	}
	if _, err := bilidl.ImportCookieFile(filepath.Join(tmp, "missing.txt"), fileDir); err == nil {
		t.Fatal("expected error for missing cookie file")
	}
}

func TestDownloadAndBatchDownloadEndToEnd(t *testing.T) {
	tmp := setupSDKTest(t)

	payload := make([]byte, 128*1024)
	for i := range payload {
		payload[i] = byte((i * 7) % 251)
	}
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveRange(w, r, payload)
	}))
	defer cdn.Close()

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/x/web-interface/nav"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"wbi_img": map[string]any{
						"img_url": "https://i0.hdslb.com/bfs/wbi/7cd084941338484aae1ad9425b84077c.png",
						"sub_url": "https://i0.hdslb.com/bfs/wbi/4932caff0ff746eab6f01bf08b70ac45.png",
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/x/web-interface/view"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"bvid":  "BV1r3CgzoEkU",
					"title": "SDK_Test_Video",
					"cid":   112233,
				},
			})
		case strings.HasPrefix(r.URL.Path, "/x/player/wbi/playurl"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"accept_quality":     []int{80},
					"accept_description": []string{"高清 1080P"},
					"dash": map[string]any{
						"video": []map[string]any{
							{"id": 80, "codecs": "avc1.640033", "bandwidth": 2000000, "base_url": cdn.URL + "/upgcxcode/v.m4s"},
						},
						"audio": []map[string]any{
							{"id": 30280, "codecs": "mp4a.40.2", "bandwidth": 192000, "base_url": cdn.URL + "/upgcxcode/a.m4s"},
						},
					},
				},
			})
		}
	}))
	defer api.Close()
	downloader.BiliAPIBaseURL = api.URL

	downloader.MuxMP4Fn = func(vPart, _, outMP4, _ string) ffmpeg.MuxResult {
		b, _ := os.ReadFile(vPart)
		_ = os.MkdirAll(filepath.Dir(outMP4), 0o755)
		_ = os.WriteFile(outMP4, b, 0o644)
		return ffmpeg.MuxResult{Success: true, OutputPath: outMP4}
	}
	downloader.RemuxAudioStreamFn = func(aPart, outM4A, _ string) ffmpeg.RepairResult {
		b, _ := os.ReadFile(aPart)
		_ = os.MkdirAll(filepath.Dir(outM4A), 0o755)
		_ = os.WriteFile(outM4A, b, 0o644)
		return ffmpeg.RepairResult{Success: true}
	}

	// Validation error branches
	if _, err := bilidl.Download(context.Background(), "  ", bilidl.Options{}); err == nil {
		t.Fatal("expected error for empty URL")
	}
	if _, err := bilidl.Download(context.Background(), "https://www.bilibili.com/video/BV1r3CgzoEkU", bilidl.Options{Mode: "invalid"}); err == nil {
		t.Fatal("expected error for invalid mode")
	}

	// 1. Single Download with inline CookieText + progress events + ModeAll (populates both OutputPath and AudioPath)
	var sawDownloadStage bool
	vDir := filepath.Join(tmp, "v_out")
	aDir := filepath.Join(tmp, "a_out")
	res, err := bilidl.Download(context.Background(), "https://www.bilibili.com/video/BV1r3CgzoEkU", bilidl.Options{
		Mode:              bilidl.ModeAll,
		VideoDir:          vDir,
		AudioDir:          aDir,
		CookieText:        "SESSDATA=inline_sess; bili_jct=inline_csrf",
		DisableCDNMirrors: true,
		Streams:           4,
		ChunkSize:         64 * 1024,
		OnProgress: func(ev bilidl.ProgressEvent) {
			if ev.Stage == bilidl.StageDownload {
				sawDownloadStage = true
			}
		},
	})
	if err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	if !sawDownloadStage || !strings.HasSuffix(res.OutputPath, ".mp4") || !strings.HasSuffix(res.AudioPath, ".m4a") {
		t.Fatalf("unexpected Download result: sawStage=%v res=%+v", sawDownloadStage, res)
	}

	// 2. Parallel BatchDownload (jobs=2) using header CookieFile
	hdrCookieFile := filepath.Join(tmp, "raw_header_cookie.txt")
	_ = os.WriteFile(hdrCookieFile, []byte("SESSDATA=batch_sess; bili_jct=batch_csrf"), 0o600)
	batchRes, err := bilidl.BatchDownload(
		context.Background(),
		[]string{
			"https://www.bilibili.com/video/BV1r3CgzoEkU",
			"https://www.bilibili.com/video/BV1r3CgzoEkU?p=1",
		},
		2,
		bilidl.Options{
			Mode:              bilidl.ModeAudio,
			AudioDir:          aDir,
			CookieFile:        hdrCookieFile,
			DisableCDNMirrors: true,
			Streams:           4,
			ChunkSize:         64 * 1024,
		},
	)
	if err != nil || len(batchRes) != 2 || !strings.HasSuffix(batchRes[0].OutputPath, ".m4a") {
		t.Fatalf("BatchDownload failed: res=%+v err=%v", batchRes, err)
	}

	// 3. Empty BatchDownload and sequential BatchDownload (jobs=1)
	if emptyRes, err := bilidl.BatchDownload(nil, nil, 1, bilidl.Options{}); err != nil || len(emptyRes) != 0 {
		t.Fatalf("expected nil empty batch, got %+v err=%v", emptyRes, err)
	}
	seqRes, err := bilidl.BatchDownload(
		context.Background(),
		[]string{"https://www.bilibili.com/video/BV1r3CgzoEkU"},
		1,
		bilidl.Options{
			Mode:              bilidl.ModeVideo,
			VideoDir:          vDir,
			CookieText:        "SESSDATA=seq_sess; bili_jct=seq_csrf",
			DisableCDNMirrors: true,
			Streams:           2,
			ChunkSize:         64 * 1024,
		},
	)
	if err != nil || len(seqRes) != 1 || !strings.HasSuffix(seqRes[0].OutputPath, ".mp4") {
		t.Fatalf("sequential BatchDownload failed: res=%+v err=%v", seqRes, err)
	}

	// 4. Cancelled context propagates context.Canceled
	ctxCancel, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := bilidl.Download(ctxCancel, "https://www.bilibili.com/video/BV1r3CgzoEkU", bilidl.Options{
		CookieText: "SESSDATA=cancel_sess; bili_jct=cancel_csrf",
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// 5. Working-directory ./cookie.txt automatic pickup + dead ALL_PROXY @env auto-rescue!
	wd, _ := bilidl.WorkDirFn()
	_ = os.WriteFile(filepath.Join(wd, "cookie.txt"), []byte("buvid3=wd; SESSDATA=wd_sess; bili_jct=wd_csrf\n"), 0o600)
	t.Setenv("ALL_PROXY", "socks5://127.0.0.1:1") // Dead local SOCKS5 proxy port left over in shell
	rescueRes, err := bilidl.Download(context.Background(), "https://www.bilibili.com/video/BV1r3CgzoEkU", bilidl.Options{
		Mode:              bilidl.ModeAudio,
		AudioDir:          aDir,
		DisableCDNMirrors: true,
		Streams:           2,
		ChunkSize:         64 * 1024,
	})
	if err != nil || !strings.HasSuffix(rescueRes.OutputPath, ".m4a") {
		t.Fatalf("expected ./cookie.txt pickup + dead ALL_PROXY rescue to succeed, got res=%+v err=%v", rescueRes, err)
	}

	// ForceDirect bypasses ALL_PROXY without needing retry rescue
	directRes, err := bilidl.Download(context.Background(), "https://www.bilibili.com/video/BV1r3CgzoEkU", bilidl.Options{
		Mode:              bilidl.ModeAudio,
		AudioDir:          aDir,
		ForceDirect:       true,
		DisableCDNMirrors: true,
		Streams:           2,
		ChunkSize:         64 * 1024,
	})
	if err != nil || !strings.HasSuffix(directRes.OutputPath, ".m4a") {
		t.Fatalf("ForceDirect download failed: res=%+v err=%v", directRes, err)
	}
	t.Setenv("ALL_PROXY", "")

	// 6. EnsureFFmpeg error when missing and bootstrap fails on invalid proxy
	toolchain.LookPathFn = func(string) (string, error) { return "", errors.New("missing") }
	if _, _, err := bilidl.EnsureFFmpeg("not-a-valid-proxy", false); err == nil {
		t.Fatal("expected EnsureFFmpeg error when ffmpeg missing and proxy invalid")
	}
}
