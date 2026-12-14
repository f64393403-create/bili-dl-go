package downloader_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/downloader"
	"github.com/f64393403-create/bili-dl-go/internal/ffmpeg"
)

func TestProgressFormattingHelpers(t *testing.T) {
	if got := downloader.RenderASCIIBar(-5, 10); got != "[░░░░░░░░░░]" {
		t.Fatalf("negative bar mismatch: %q", got)
	}
	if got := downloader.RenderASCIIBar(50, 10); got != "[█████░░░░░]" {
		t.Fatalf("50%% bar mismatch: %q", got)
	}
	if got := downloader.RenderASCIIBar(120, 4); len([]rune(got)) != 22 {
		t.Fatalf("120%% min-width bar mismatch: %q", got)
	}
	if got := downloader.FormatETA(0); got != "00:00" {
		t.Fatalf("FormatETA(0) = %q", got)
	}
	if got := downloader.FormatETA(3661); got != "01:01:01" {
		t.Fatalf("FormatETA(3661) = %q", got)
	}
	if got := downloader.FormatSpeedMiBps(0); got != "-- MiB/s" {
		t.Fatalf("FormatSpeedMiBps(0) = %q", got)
	}

	line := downloader.FormatTransferLine(downloader.ProgressEvent{
		Stage:      downloader.StageDownload,
		StageIndex: 3,
		StageTotal: 4,
		StageLabel: "高速下载",
		Percent:    50.0,
		Downloaded: 5 * 1024 * 1024,
		TotalBytes: 10 * 1024 * 1024,
		SpeedBPS:   20 * 1024 * 1024,
		ETASeconds: 12,
	})
	for _, want := range []string{"[3/4 高速下载]", "50.0%", "5.0 MiB / 10.0 MiB", "20.00 MiB/s", "ETA 00:12"} {
		if !strings.Contains(line, want) {
			t.Errorf("FormatTransferLine missing %q in %q", want, line)
		}
	}

	stageLine := downloader.FormatTransferLine(downloader.ProgressEvent{
		Stage:      downloader.StageResolve,
		StageIndex: 1,
		StageTotal: 4,
		StageLabel: "解析视频",
		Percent:    100,
		Detail:     "test video",
	})
	if !strings.Contains(stageLine, "test video") {
		t.Fatalf("stage line missing detail: %q", stageLine)
	}
}

func TestWBISignSanitizeAndShortURLParsing(t *testing.T) {
	sig := downloader.SignWBI(
		map[string]string{"bvid": "BV1r3CgzoEkU", "cid": "123", "note": "a!b'c(d)e*f"},
		"7cd084941338484aae1ad9425b84077c",
		"4932caff0ff746eab6f01bf08b70ac45",
		1700000000,
	)
	if !strings.Contains(sig, "w_rid=") || !strings.Contains(sig, "wts=1700000000") || strings.ContainsAny(sig, "!'()*") {
		t.Fatalf("unexpected WBI signed query: %q", sig)
	}

	san := downloader.SanitizeFilename(`  A/B\C:D*E?F"G<H>I|J... `)
	if strings.ContainsAny(san, `/\:*"<>|`) || strings.HasSuffix(san, ".") {
		t.Fatalf("unsafe filename survived SanitizeFilename: %q", san)
	}
	if got := downloader.SanitizeFilename("   ...   "); got != "bilibili_video" {
		t.Fatalf("expected fallback filename, got %q", got)
	}
	longTitle := strings.Repeat("中", 120)
	if got := downloader.SanitizeFilename(longTitle); len(got) > 200 {
		t.Fatalf("expected UTF-8 byte length <= 200, got %d", len(got))
	}

	// Shortlink b23.tv redirect + ?p=2 parsing + av12345 parsing
	shortSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://www.bilibili.com/video/BV1r3CgzoEkU?p=2", http.StatusFound)
	}))
	defer shortSrv.Close()

	// Rewrite URL to contain b23.tv query hint? ParseBiliVideoRef checks b23.tv/ in URL; test direct BV & av + b23.tv via custom transport!
	refAV, ok := downloader.ParseBiliVideoRef(context.Background(), "https://www.bilibili.com/video/av987654?p=3", nil)
	if !ok || refAV.AID != "987654" || refAV.Page != 3 {
		t.Fatalf("unexpected av parse: %+v, ok=%v", refAV, ok)
	}

	b23Client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			h := make(http.Header)
			h.Set("Location", "https://www.bilibili.com/video/BV1r3CgzoEkU?p=4")
			return &http.Response{StatusCode: http.StatusFound, Header: h, Body: io.NopCloser(strings.NewReader(""))}, nil
		}),
	}
	refShort, ok := downloader.ParseBiliVideoRef(context.Background(), "https://b23.tv/abcXYZ", b23Client)
	if !ok || refShort.BVID != "BV1r3CgzoEkU" || refShort.Page != 4 {
		t.Fatalf("unexpected b23.tv redirect parse: %+v, ok=%v", refShort, ok)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func serveRangePayload(w http.ResponseWriter, r *http.Request, payload []byte) {
	rng := r.Header.Get("Range")
	if !strings.HasPrefix(rng, "bytes=") {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
		return
	}
	parts := strings.Split(strings.TrimPrefix(rng, "bytes="), "-")
	start, _ := strconv.Atoi(parts[0])
	end := len(payload) - 1
	if len(parts) == 2 && parts[1] != "" {
		if e, err := strconv.Atoi(parts[1]); err == nil && e < end {
			end = e
		}
	}
	if start < 0 || start >= len(payload) || start > end {
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	slice := payload[start : end+1]
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
	w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(slice)
}

func TestTurboDownloadEndToEndFailoverModesAndCancel(t *testing.T) {
	resetDownloaderHooks(t)
	origAPI := downloader.BiliAPIBaseURL
	origMirrors := downloader.UPOSMirrors
	t.Cleanup(func() {
		downloader.BiliAPIBaseURL = origAPI
		downloader.UPOSMirrors = origMirrors
		downloader.ResetWBICache()
	})
	downloader.ResetWBICache()
	downloader.UPOSMirrors = nil // Keep tests strictly local (no external UPOS probes)

	videoBytes := make([]byte, 320*1024) // 320 KiB -> 5 chunks of 64 KiB
	for i := range videoBytes {
		videoBytes[i] = byte((i * 31) % 251)
	}
	audioBytes := make([]byte, 150*1024) // 150 KiB -> 3 chunks of 64 KiB
	for i := range audioBytes {
		audioBytes[i] = byte((i * 17) % 253)
	}

	// Backup CDN server (always healthy)
	backupCDN := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "audio") {
			serveRangePayload(w, r, audioBytes)
			return
		}
		serveRangePayload(w, r, videoBytes)
	}))
	defer backupCDN.Close()

	// Primary CDN server: drops the first mid-file chunk request with HTTP 503 to verify mirror failover!
	var injectedFault atomic.Bool
	primaryCDN := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("Range"), "bytes=65536-") && !injectedFault.Swap(true) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if strings.Contains(r.URL.Path, "audio") {
			serveRangePayload(w, r, audioBytes)
			return
		}
		serveRangePayload(w, r, videoBytes)
	}))
	defer primaryCDN.Close()

	// Mock Bilibili API server (nav + view + playurl)
	var useProgressive atomic.Bool
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
					"title": "Turbo 测试: 视频/音频",
					"cid":   888999,
					"pages": []map[string]any{
						{"page": 1, "cid": 888999, "part": "P1"},
						{"page": 2, "cid": 889000, "part": "第二集"},
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/x/player/wbi/playurl"):
			if useProgressive.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"durl": []map[string]any{
							{
								"url":        primaryCDN.URL + "/upgcxcode/prog.mp4",
								"backup_url": []string{backupCDN.URL + "/upgcxcode/prog.mp4"},
							},
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"accept_quality":     []int{80, 64},
					"accept_description": []string{"高清 1080P", "高清 720P"},
					"dash": map[string]any{
						"video": []map[string]any{
							{
								"id":         80,
								"codecs":     "avc1.640033",
								"bandwidth":  3500000,
								"width":      1920,
								"height":     1080,
								"base_url":   primaryCDN.URL + "/upgcxcode/video.m4s",
								"backup_url": []string{backupCDN.URL + "/upgcxcode/video.m4s"},
							},
						},
						"audio": []map[string]any{
							{
								"id":         30280,
								"codecs":     "mp4a.40.2",
								"bandwidth":  192000,
								"base_url":   primaryCDN.URL + "/upgcxcode/audio.m4s",
								"backup_url": []string{backupCDN.URL + "/upgcxcode/audio.m4s"},
							},
						},
					},
				},
			})
		}
	}))
	defer apiSrv.Close()
	downloader.BiliAPIBaseURL = apiSrv.URL

	// Stub MuxMP4Fn & RemuxAudioStreamFn to verify exact downloaded byte integrity!
	var gotVideoBytes, gotAudioBytes []byte
	downloader.MuxMP4Fn = func(vPart, aPart, outMP4, _ string) ffmpeg.MuxResult {
		vb, _ := os.ReadFile(vPart)
		ab, _ := os.ReadFile(aPart)
		gotVideoBytes = vb
		gotAudioBytes = ab
		_ = os.MkdirAll(filepath.Dir(outMP4), 0o755)
		_ = os.WriteFile(outMP4, append(append([]byte{}, vb...), ab...), 0o644)
		return ffmpeg.MuxResult{Success: true, OutputPath: outMP4}
	}
	downloader.RemuxAudioStreamFn = func(aPart, outM4A, _ string) ffmpeg.RepairResult {
		ab, _ := os.ReadFile(aPart)
		_ = os.MkdirAll(filepath.Dir(outM4A), 0o755)
		_ = os.WriteFile(outM4A, ab, 0o644)
		return ffmpeg.RepairResult{
			Success:  true,
			Messages: []config.Message{{Level: "ok", Text: "[完成!] 容器已修复: " + outM4A}},
		}
	}

	tmp := t.TempDir()
	cookieFile := filepath.Join(tmp, "cookies_bilibili.txt")
	_ = os.WriteFile(cookieFile, []byte("# Netscape HTTP Cookie File\n.bilibili.com\tTRUE\t/\tFALSE\t0\tSESSDATA\tsess123\n"), 0o600)

	// 1. Mode "all" with failover + 4-stage progress events
	stagesSeen := map[string]bool{}
	resAll := downloader.Download("https://www.bilibili.com/video/BV1r3CgzoEkU?p=2", downloader.DownloadConfig{
		Mode:           "all",
		VideoDir:       filepath.Join(tmp, "v"),
		AudioDir:       filepath.Join(tmp, "a"),
		CookiePath:     cookieFile,
		FFmpegBin:      "ffmpeg",
		DisableMirrors: true,
		TurboStreams:   6,
		TurboChunkSize: 64 * 1024,
		OnProgressEvent: func(ev downloader.ProgressEvent) {
			stagesSeen[ev.Stage] = true
		},
	})
	if !resAll.Success {
		t.Fatalf("expected mode=all Turbo success, got %+v", resAll)
	}
	if !bytes.Equal(gotVideoBytes, videoBytes) || !bytes.Equal(gotAudioBytes, audioBytes) {
		t.Fatalf("downloaded bytes corrupted! videoMatch=%v audioMatch=%v", bytes.Equal(gotVideoBytes, videoBytes), bytes.Equal(gotAudioBytes, audioBytes))
	}
	for _, stg := range []string{downloader.StageResolve, downloader.StageCDNRace, downloader.StageDownload, downloader.StageMux} {
		if !stagesSeen[stg] {
			t.Errorf("missing progress stage %q", stg)
		}
	}

	// 2. Mode "a" (audio only)
	resA := downloader.Download("https://www.bilibili.com/video/BV1r3CgzoEkU", downloader.DownloadConfig{
		Mode:           "a",
		VideoDir:       filepath.Join(tmp, "v"),
		AudioDir:       filepath.Join(tmp, "a"),
		CookiePath:     cookieFile,
		FFmpegBin:      "ffmpeg",
		DisableMirrors: true,
		TurboStreams:   4,
		TurboChunkSize: 64 * 1024,
	})
	if !resA.Success || !strings.HasSuffix(resA.OutputPath, ".m4a") {
		t.Fatalf("expected mode=a Turbo success, got %+v", resA)
	}

	// 3. Progressive durl mode when FFmpegBin == ""
	useProgressive.Store(true)
	resProg := downloader.Download("https://www.bilibili.com/video/BV1r3CgzoEkU", downloader.DownloadConfig{
		Mode:           "v",
		VideoDir:       filepath.Join(tmp, "vp"),
		AudioDir:       filepath.Join(tmp, "ap"),
		CookiePath:     cookieFile,
		DisableMirrors: true,
		TurboStreams:   4,
		TurboChunkSize: 64 * 1024,
	})
	if !resProg.Success {
		t.Fatalf("expected progressive durl Turbo success, got %+v", resProg)
	}

	// 4. Cancelled context aborts cleanly with [已取消]
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	resCancel := downloader.Download("https://www.bilibili.com/video/BV1r3CgzoEkU", downloader.DownloadConfig{
		Mode:       "v",
		VideoDir:   filepath.Join(tmp, "vc"),
		AudioDir:   filepath.Join(tmp, "ac"),
		CookiePath: cookieFile,
		Context:    ctx,
	})
	if resCancel.Success || !hasSubMsg(resCancel.Messages, "已取消") {
		t.Fatalf("expected cancelled result, got %+v", resCancel)
	}
}

func TestSOCKS5TransportHandshake(t *testing.T) {
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("socks5-ok"))
	}))
	defer targetSrv.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	// Minimal RFC 1928 + RFC 1929 SOCKS5 test server
	go func() {
		for {
			c, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				var verN [2]byte
				if _, err := io.ReadFull(conn, verN[:]); err != nil {
					return
				}
				methods := make([]byte, verN[1])
				_, _ = io.ReadFull(conn, methods)
				// Require username/password auth (0x02)
				_, _ = conn.Write([]byte{0x05, 0x02})

				var authHdr [2]byte
				_, _ = io.ReadFull(conn, authHdr[:])
				uBuf := make([]byte, authHdr[1])
				_, _ = io.ReadFull(conn, uBuf)
				var pLen [1]byte
				_, _ = io.ReadFull(conn, pLen[:])
				pBuf := make([]byte, pLen[0])
				_, _ = io.ReadFull(conn, pBuf)
				if string(uBuf) != "alice" || string(pBuf) != "secret" {
					_, _ = conn.Write([]byte{0x01, 0x01})
					return
				}
				_, _ = conn.Write([]byte{0x01, 0x00})

				var reqHdr [4]byte
				_, _ = io.ReadFull(conn, reqHdr[:])
				var host string
				switch reqHdr[3] {
				case 0x01:
					var ip4 [4]byte
					_, _ = io.ReadFull(conn, ip4[:])
					host = net.IP(ip4[:]).String()
				case 0x03:
					var dlen [1]byte
					_, _ = io.ReadFull(conn, dlen[:])
					d := make([]byte, dlen[0])
					_, _ = io.ReadFull(conn, d)
					host = string(d)
				}
				var portBuf [2]byte
				_, _ = io.ReadFull(conn, portBuf[:])
				port := binary.BigEndian.Uint16(portBuf[:])

				up, dialErr := net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(int(port))))
				if dialErr != nil {
					_, _ = conn.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				defer up.Close()
				_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
				go func() { _, _ = io.Copy(up, conn) }()
				_, _ = io.Copy(conn, up)
			}(c)
		}
	}()

	tr, err := downloader.BuildHTTPTransport("socks5://alice:secret@"+ln.Addr().String(), true)
	if err != nil {
		t.Fatalf("BuildHTTPTransport failed: %v", err)
	}
	defer tr.CloseIdleConnections()

	resp, err := (&http.Client{Transport: tr}).Get(targetSrv.URL)
	if err != nil {
		t.Fatalf("GET via SOCKS5 failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "socks5-ok" {
		t.Fatalf("unexpected SOCKS5 response body: %q", string(body))
	}

	if _, badErr := downloader.BuildHTTPTransport("ftp://bad-scheme:21", false); badErr == nil {
		t.Fatal("expected error for unsupported proxy scheme")
	}
}

func TestHugeVideoResilienceTrickleStallResumeDemotionAndKeepAlive(t *testing.T) {
	resetDownloaderHooks(t)
	origAPI := downloader.BiliAPIBaseURL
	origMirrors := downloader.UPOSMirrors
	origStall := downloader.ChunkStallTimeout
	t.Cleanup(func() {
		downloader.BiliAPIBaseURL = origAPI
		downloader.UPOSMirrors = origMirrors
		downloader.ChunkStallTimeout = origStall
		downloader.ResetWBICache()
	})
	downloader.ResetWBICache()
	downloader.UPOSMirrors = nil

	payload := make([]byte, 256*1024) // 256 KiB -> 4 chunks of 64 KiB
	for i := range payload {
		payload[i] = byte((i*41 + 7) % 251)
	}

	// Subtest 1: Slow trickle transfer exceeding 2x ChunkStallTimeout in total wall-clock
	// time NEVER fails as long as bytes keep arriving within ChunkStallTimeout, AND
	// reuses a single Keep-Alive TCP socket across all chunks.
	t.Run("SlowTrickleAndKeepAliveReuse", func(t *testing.T) {
		downloader.ChunkStallTimeout = 140 * time.Millisecond

		var newConns atomic.Int64
		trickleCDN := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rng := r.Header.Get("Range")
			if strings.HasPrefix(rng, "bytes=0-524287") {
				serveRangePayload(w, r, payload)
				return
			}
			// Drip 16 KiB every 35ms -> 4 drips = ~140-175ms total per 64 KiB chunk
			// (> ChunkStallTimeout wall-clock, while idle gap is only 35ms << 140ms).
			parts := strings.Split(strings.TrimPrefix(rng, "bytes="), "-")
			start, _ := strconv.Atoi(parts[0])
			end, _ := strconv.Atoi(parts[1])
			if end >= len(payload) {
				end = len(payload) - 1
			}
			slice := payload[start : end+1]
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
			w.WriteHeader(http.StatusPartialContent)
			flusher, _ := w.(http.Flusher)
			step := 16 * 1024
			for off := 0; off < len(slice); off += step {
				hi := off + step
				if hi > len(slice) {
					hi = len(slice)
				}
				_, _ = w.Write(slice[off:hi])
				if flusher != nil {
					flusher.Flush()
				}
				if hi < len(slice) {
					time.Sleep(35 * time.Millisecond)
				}
			}
		}))
		trickleCDN.Config.ConnState = func(_ net.Conn, st http.ConnState) {
			if st == http.StateNew {
				newConns.Add(1)
			}
		}
		trickleCDN.Start()
		defer trickleCDN.Close()

		apiSrv := newMockProgBiliAPI(trickleCDN.URL+"/upgcxcode/trickle.mp4", nil)
		defer apiSrv.Close()
		downloader.BiliAPIBaseURL = apiSrv.URL

		tmp := t.TempDir()
		res := downloader.Download("https://www.bilibili.com/video/BV1r3CgzoEkU", downloader.DownloadConfig{
			Mode:           "v",
			VideoDir:       tmp,
			AudioDir:       tmp,
			DisableMirrors: true,
			TurboStreams:   1,
			TurboChunkSize: 64 * 1024,
		})
		if !res.Success {
			t.Fatalf("expected slow trickle download to succeed without deadline error, got: %+v", res)
		}
		got, err := os.ReadFile(res.OutputPath)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("downloaded payload mismatch (err=%v, len=%d)", err, len(got))
		}
		if c := newConns.Load(); c > 2 {
			t.Fatalf("expected Keep-Alive socket reuse across chunks (<= 2 TCP connections), got %d", c)
		}
	})

	// Subtest 2: Mid-chunk stall triggers watchdog, resumes from exact sub-chunk byte offset
	// on backup mirror, and demotes stalled primary mirror for remaining chunks.
	t.Run("MidChunkStallSubChunkResumeAndMirrorDemotion", func(t *testing.T) {
		downloader.ChunkStallTimeout = 130 * time.Millisecond

		var mu sync.Mutex
		var backupRanges []string
		var primaryChunkHits atomic.Int64

		backupCDN := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rng := r.Header.Get("Range")
			if rng != "bytes=0-524287" {
				mu.Lock()
				backupRanges = append(backupRanges, rng)
				mu.Unlock()
			}
			if rng == "bytes=0-524287" {
				// Slightly slower on Stage-2 probe so primaryCDN wins rank 0 initially.
				time.Sleep(25 * time.Millisecond)
			}
			serveRangePayload(w, r, payload)
		}))
		defer backupCDN.Close()

		primaryCDN := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rng := r.Header.Get("Range")
			if rng == "bytes=0-524287" {
				// Fast Stage-2 sprint winner.
				serveRangePayload(w, r, payload)
				return
			}
			primaryChunkHits.Add(1)
			// Serve first 32 KiB of the 64 KiB chunk, flush, and then stall past ChunkStallTimeout!
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-65535/%d", len(payload)))
			w.Header().Set("Content-Length", "65536")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[:32768])
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		}))
		defer primaryCDN.Close()

		apiSrv := newMockProgBiliAPI(
			primaryCDN.URL+"/upgcxcode/stall.mp4",
			[]string{backupCDN.URL + "/upgcxcode/stall.mp4"},
		)
		defer apiSrv.Close()
		downloader.BiliAPIBaseURL = apiSrv.URL

		tmp := t.TempDir()
		res := downloader.Download("https://www.bilibili.com/video/BV1r3CgzoEkU", downloader.DownloadConfig{
			Mode:           "v",
			VideoDir:       tmp,
			AudioDir:       tmp,
			DisableMirrors: true,
			TurboStreams:   1,
			TurboChunkSize: 64 * 1024,
		})
		if !res.Success {
			t.Fatalf("expected mid-chunk stall failover to succeed, got: %+v", res)
		}
		got, err := os.ReadFile(res.OutputPath)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("resumed file corrupted! err=%v match=%v", err, bytes.Equal(got, payload))
		}
		if hits := primaryChunkHits.Load(); hits != 1 {
			t.Fatalf("expected stalled primary mirror to be demoted after 1 chunk stall, got %d hits", hits)
		}
		mu.Lock()
		defer mu.Unlock()
		foundSubChunkResume := false
		for _, rng := range backupRanges {
			if rng == "bytes=32768-65535" {
				foundSubChunkResume = true
				break
			}
		}
		if !foundSubChunkResume {
			t.Fatalf("expected byte-exact sub-chunk resume Range bytes=32768-65535 on backup mirror, got ranges: %v", backupRanges)
		}
	})

	// Subtest 3: Mid-download HTTP 403 (expired CDN URL signature on multi-hour transfers)
	// automatically refreshes playurl tokens in flight and finishes seamlessly.
	t.Run("InFlightHTTP403SignedURLAutoRefresh", func(t *testing.T) {
		downloader.ChunkStallTimeout = 2 * time.Second

		var playurlCalls atomic.Int64
		cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rng := r.Header.Get("Range")
			tok := r.URL.Query().Get("token")
			// Simulate token expiring mid-download starting at chunk 2 (offset >= 131072).
			if tok == "old" && strings.HasPrefix(rng, "bytes=131072-") {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			serveRangePayload(w, r, payload)
		}))
		defer cdnSrv.Close()

		apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
					"data": map[string]any{"bvid": "BV1r3CgzoEkU", "title": "TokenRefreshTest", "cid": 777},
				})
			case strings.HasPrefix(r.URL.Path, "/x/player/wbi/playurl"):
				callIdx := playurlCalls.Add(1)
				tok := "old"
				if callIdx >= 2 {
					tok = "fresh"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"durl": []map[string]any{
							{"url": cdnSrv.URL + "/upgcxcode/refresh.mp4?token=" + tok},
						},
					},
				})
			}
		}))
		defer apiSrv.Close()
		downloader.BiliAPIBaseURL = apiSrv.URL

		tmp := t.TempDir()
		res := downloader.Download("https://www.bilibili.com/video/BV1r3CgzoEkU", downloader.DownloadConfig{
			Mode:           "v",
			VideoDir:       tmp,
			AudioDir:       tmp,
			DisableMirrors: true,
			TurboStreams:   1,
			TurboChunkSize: 64 * 1024,
		})
		if !res.Success {
			t.Fatalf("expected HTTP 403 auto-refresh download to succeed, got: %+v", res)
		}
		if playurlCalls.Load() < 2 {
			t.Fatalf("expected playurl to be refreshed on HTTP 403, calls=%d", playurlCalls.Load())
		}
		got, err := os.ReadFile(res.OutputPath)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("refreshed download payload mismatch: err=%v", err)
		}
	})
}

func newMockProgBiliAPI(primaryURL string, backupURLs []string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				"data": map[string]any{"bvid": "BV1r3CgzoEkU", "title": "HugeResilienceTest", "cid": 1001},
			})
		case strings.HasPrefix(r.URL.Path, "/x/player/wbi/playurl"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"durl": []map[string]any{
						{
							"url":        primaryURL,
							"backup_url": backupURLs,
						},
					},
				},
			})
		}
	}))
}
