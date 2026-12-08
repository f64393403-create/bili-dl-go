package downloader_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
