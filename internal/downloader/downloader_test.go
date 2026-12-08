package downloader_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/downloader"
	"github.com/f64393403-create/bili-dl-go/internal/ffmpeg"
)

func resetDownloaderHooks(t *testing.T) {
	t.Helper()
	origRep := downloader.RepairAudioFn
	origExt := downloader.ExtractFn
	origMux := downloader.MuxMP4Fn
	origRemux := downloader.RemuxAudioStreamFn
	t.Cleanup(func() {
		downloader.RepairAudioFn = origRep
		downloader.ExtractFn = origExt
		downloader.MuxMP4Fn = origMux
		downloader.RemuxAudioStreamFn = origRemux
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

func TestNativeDownloadValidationAndErrorPaths(t *testing.T) {
	resetDownloaderHooks(t)
	tmp := t.TempDir()

	// 1. Invalid proxy configuration
	resBadProxy := downloader.Download("https://www.bilibili.com/video/BV1r3CgzoEkU", downloader.DownloadConfig{
		Mode:     "v",
		VideoDir: tmp,
		AudioDir: tmp,
		Proxy:    "ftp://unsupported-proxy:21",
	})
	if resBadProxy.Success || !hasSubMsg(resBadProxy.Messages, "不支持的代理协议") {
		t.Fatalf("expected invalid proxy error, got %+v", resBadProxy)
	}

	// 2. Unrecognized non-Bilibili URL
	resBadURL := downloader.Download("https://example.com/not-a-bili-video", downloader.DownloadConfig{
		Mode:     "v",
		VideoDir: tmp,
		AudioDir: tmp,
	})
	if resBadURL.Success || !hasSubMsg(resBadURL.Messages, "无法识别的 B 站视频链接") {
		t.Fatalf("expected unrecognized URL error, got %+v", resBadURL)
	}

	// 3. Metadata API error (e.g. -404 video deleted)
	origAPI := downloader.BiliAPIBaseURL
	t.Cleanup(func() {
		downloader.BiliAPIBaseURL = origAPI
		downloader.ResetWBICache()
	})
	apiErrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    -404,
			"message": "啥都木有",
		})
	}))
	defer apiErrSrv.Close()
	downloader.BiliAPIBaseURL = apiErrSrv.URL
	downloader.ResetWBICache()

	resMetaErr := downloader.Download("https://www.bilibili.com/video/BV1r3CgzoEkU", downloader.DownloadConfig{
		Mode:     "v",
		VideoDir: tmp,
		AudioDir: tmp,
	})
	if resMetaErr.Success || !hasSubMsg(resMetaErr.Messages, "无法获取视频信息") {
		t.Fatalf("expected metadata error, got %+v", resMetaErr)
	}
}

func TestBangumiPGCEpisodeAndFFmpeglessFallbacks(t *testing.T) {
	resetDownloaderHooks(t)
	origAPI := downloader.BiliAPIBaseURL
	origMirrors := downloader.UPOSMirrors
	t.Cleanup(func() {
		downloader.BiliAPIBaseURL = origAPI
		downloader.UPOSMirrors = origMirrors
		downloader.ResetWBICache()
	})
	downloader.ResetWBICache()
	downloader.UPOSMirrors = nil

	mediaPayload := make([]byte, 128*1024)
	for i := range mediaPayload {
		mediaPayload[i] = byte((i * 13) % 251)
	}

	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveRangePayload(w, r, mediaPayload)
	}))
	defer cdnSrv.Close()

	pgcAPISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/pgc/view/web/season"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"result": map[string]any{
					"title": "测试番剧",
					"episodes": []map[string]any{
						{
							"id":         123456,
							"aid":        999888,
							"bvid":       "BV1r3CgzoEkU",
							"cid":        777666,
							"title":      "第1话",
							"long_title": "启程",
						},
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/pgc/player/web/playurl"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"result": map[string]any{
					"accept_quality":     []int{80},
					"accept_description": []string{"高清 1080P"},
					"dash": map[string]any{
						"video": []map[string]any{
							{
								"id":        80,
								"codecs":    "avc1.640033",
								"bandwidth": 3000000,
								"base_url":  cdnSrv.URL + "/upgcxcode/ep_video.m4s",
							},
						},
						"audio": []map[string]any{
							{
								"id":        30280,
								"codecs":    "mp4a.40.2",
								"bandwidth": 192000,
								"base_url":  cdnSrv.URL + "/upgcxcode/ep_audio.m4s",
							},
						},
					},
					"durl": []map[string]any{
						{
							"url": cdnSrv.URL + "/upgcxcode/ep_prog.mp4",
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer pgcAPISrv.Close()
	downloader.BiliAPIBaseURL = pgcAPISrv.URL

	tmp := t.TempDir()

	// 1. Bangumi ep123456 in mode="a" WITHOUT ffmpeg -> saves raw M4A with graceful warning
	resAudioNoFF := downloader.Download("https://www.bilibili.com/bangumi/play/ep123456", downloader.DownloadConfig{
		Mode:           "a",
		VideoDir:       filepath.Join(tmp, "v"),
		AudioDir:       filepath.Join(tmp, "a"),
		DisableMirrors: true,
		TurboStreams:   4,
		TurboChunkSize: 64 * 1024,
	})
	if !resAudioNoFF.Success || !strings.HasSuffix(resAudioNoFF.OutputPath, ".m4a") || !hasSubMsg(resAudioNoFF.Messages, "跳过") {
		t.Fatalf("expected Bangumi mode=a without ffmpeg to succeed with warning, got %+v", resAudioNoFF)
	}
	if fi, err := os.Stat(resAudioNoFF.OutputPath); err != nil || fi.Size() != int64(len(mediaPayload)) {
		t.Fatalf("unexpected saved audio file: fi=%+v err=%v", fi, err)
	}

	// 2. Bangumi ss999 in mode="all" WITHOUT ffmpeg -> progressive MP4 saved + warns skip audio extraction
	resAllNoFF := downloader.Download("https://www.bilibili.com/bangumi/play/ss999", downloader.DownloadConfig{
		Mode:           "all",
		VideoDir:       filepath.Join(tmp, "v2"),
		AudioDir:       filepath.Join(tmp, "a2"),
		DisableMirrors: true,
		TurboStreams:   4,
		TurboChunkSize: 64 * 1024,
	})
	if !resAllNoFF.Success || !strings.HasSuffix(resAllNoFF.OutputPath, ".mp4") || !hasSubMsg(resAllNoFF.Messages, "跳过音频提取") {
		t.Fatalf("expected Bangumi mode=all without ffmpeg to save MP4 and warn, got %+v", resAllNoFF)
	}

	// 3. MuxMP4Fn failure propagates clean error result
	downloader.MuxMP4Fn = func(_, _, _, _ string) ffmpeg.MuxResult {
		return ffmpeg.MuxResult{
			Success:  false,
			Messages: []config.Message{{Level: "error", Text: "[错误] 混流失败"}},
		}
	}
	resMuxFail := downloader.Download("https://www.bilibili.com/bangumi/play/ep123456", downloader.DownloadConfig{
		Mode:           "v",
		VideoDir:       filepath.Join(tmp, "v3"),
		AudioDir:       filepath.Join(tmp, "a3"),
		FFmpegBin:      "ffmpeg",
		DisableMirrors: true,
		TurboStreams:   4,
		TurboChunkSize: 64 * 1024,
	})
	if resMuxFail.Success || !hasSubMsg(resMuxFail.Messages, "混流失败") {
		t.Fatalf("expected mux failure reported, got %+v", resMuxFail)
	}
}

func TestAPIRetryHTTP11FallbackCompactCookiesAndEnvTransport(t *testing.T) {
	resetDownloaderHooks(t)
	origAPI := downloader.BiliAPIBaseURL
	origMirrors := downloader.UPOSMirrors
	t.Cleanup(func() {
		downloader.BiliAPIBaseURL = origAPI
		downloader.UPOSMirrors = origMirrors
		downloader.ResetWBICache()
		downloader.ResetDNSCache()
	})
	downloader.ResetWBICache()
	downloader.ResetDNSCache()
	downloader.UPOSMirrors = nil

	// Verify @env proxy transport & FlushDNSCache helpers
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:7890")
	if got := downloader.ResolveEnvProxy(); got != "http://127.0.0.1:7890" {
		t.Fatalf("ResolveEnvProxy() = %q", got)
	}
	trEnv, err := downloader.BuildHTTPTransport("@env", true)
	if err != nil || trEnv.Proxy == nil {
		t.Fatalf("expected @env transport with Proxy func, err=%v", err)
	}
	h11 := downloader.NewHTTP11FallbackClient(trEnv)
	if h11 == nil {
		t.Fatal("expected non-nil HTTP/1.1 fallback client")
	}
	trEnv.CloseIdleConnections()
	t.Setenv("HTTPS_PROXY", "")
	downloader.FlushDNSCache("api.bilibili.com:443")

	payload := make([]byte, 64*1024)
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveRangePayload(w, r, payload)
	}))
	defer cdn.Close()

	// TLS API server fails first 2 view attempts (502, 503) to exercise:
	// Attempt 0 (HTTP/2) -> Attempt 1 (HTTP/1.1 fallback) -> Attempt 2 (HTTP/1.1 + compactAuthCookieHeader)!
	var viewAttempts atomic.Int32
	var lastViewCookie string
	var lastViewProto string
	tlsAPI := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			n := viewAttempts.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if n == 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			lastViewCookie = r.Header.Get("Cookie")
			lastViewProto = r.Proto
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"bvid": "BV1r3CgzoEkU", "title": "Retry_OK", "cid": 334455},
			})
		case strings.HasPrefix(r.URL.Path, "/x/player/wbi/playurl"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"dash": map[string]any{
						"audio": []map[string]any{
							{"id": 30280, "codecs": "mp4a.40.2", "bandwidth": 192000, "base_url": cdn.URL + "/a.m4s"},
						},
					},
				},
			})
		}
	}))
	defer tlsAPI.Close()
	downloader.BiliAPIBaseURL = tlsAPI.URL

	tmp := t.TempDir()
	ck := filepath.Join(tmp, "cookies_bilibili.txt")
	_ = os.WriteFile(ck, []byte(strings.Join([]string{
		"# Netscape HTTP Cookie File",
		".bilibili.com\tTRUE\t/\tFALSE\t0\tSESSDATA\tsess_ok",
		".bilibili.com\tTRUE\t/\tFALSE\t0\tbmg_af_sc\t{\"bloated\":1}",
	}, "\n")), 0o600)

	res := downloader.Download("https://www.bilibili.com/video/BV1r3CgzoEkU", downloader.DownloadConfig{
		Mode:           "a",
		VideoDir:       tmp,
		AudioDir:       tmp,
		CookiePath:     ck,
		Insecure:       true,
		DisableMirrors: true,
		TurboStreams:   2,
		TurboChunkSize: 64 * 1024,
	})
	if !res.Success {
		t.Fatalf("expected 3rd-attempt HTTP/1.1 + compact-cookie retry to succeed, got %+v", res)
	}
	if lastViewProto != "HTTP/1.1" || strings.Contains(lastViewCookie, "bmg_af_sc") || !strings.Contains(lastViewCookie, "SESSDATA=sess_ok") {
		t.Fatalf("expected HTTP/1.1 with compact cookie header on attempt 3, got proto=%q cookie=%q", lastViewProto, lastViewCookie)
	}
}
