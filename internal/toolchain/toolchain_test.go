package toolchain_test

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/paths"
	"github.com/f64393403-create/bili-dl-go/internal/toolchain"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func setupToolchain(t *testing.T) string {
	t.Helper()
	origGOOS := toolchain.GOOS
	origGOARCH := toolchain.GOARCH
	origLook := toolchain.LookPathFn
	origClient := toolchain.NewHTTPClientFn
	origYtAsset := toolchain.YtDlpAssetForFn
	origFFAsset := toolchain.FFmpegAssetForFn
	origPathGOOS := paths.GOOS
	origHome := paths.HomeDir

	tmpHome := t.TempDir()
	paths.GOOS = "linux"
	paths.HomeDir = func() string { return tmpHome }
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmpHome, ".local", "share"))
	t.Setenv("BILI_DL_YTDLP_MIRROR", "")
	t.Setenv("BILI_DL_FFMPEG_MIRROR", "")

	toolchain.GOOS = "linux"
	toolchain.GOARCH = "amd64"

	t.Cleanup(func() {
		toolchain.GOOS = origGOOS
		toolchain.GOARCH = origGOARCH
		toolchain.LookPathFn = origLook
		toolchain.NewHTTPClientFn = origClient
		toolchain.YtDlpAssetForFn = origYtAsset
		toolchain.FFmpegAssetForFn = origFFAsset
		paths.GOOS = origPathGOOS
		paths.HomeDir = origHome
	})

	return filepath.Join(tmpHome, ".local", "share", "bili-dl", "bin")
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func hasMsgText(msgs []config.Message, sub string) bool {
	for _, m := range msgs {
		if strings.Contains(m.Text, sub) {
			return true
		}
	}
	return false
}

func TestAssetMatrices(t *testing.T) {
	ytCases := []struct {
		goos, goarch    string
		wantAsset, want string
		ok              bool
	}{
		{"windows", "amd64", "yt-dlp.exe", "yt-dlp.exe", true},
		{"windows", "arm64", "yt-dlp_arm64.exe", "yt-dlp.exe", true},
		{"windows", "386", "yt-dlp_x86.exe", "yt-dlp.exe", true},
		{"darwin", "arm64", "yt-dlp_macos", "yt-dlp", true},
		{"darwin", "amd64", "yt-dlp_macos", "yt-dlp", true},
		{"linux", "amd64", "yt-dlp_linux", "yt-dlp", true},
		{"linux", "arm64", "yt-dlp_linux_aarch64", "yt-dlp", true},
		{"freebsd", "riscv64", "", "", false},
	}
	for _, tc := range ytCases {
		asset, local, ok := toolchain.YtDlpAssetFor(tc.goos, tc.goarch)
		if ok != tc.ok || asset != tc.wantAsset || local != tc.want {
			t.Fatalf("%s/%s: got (%q,%q,%v), want (%q,%q,%v)", tc.goos, tc.goarch, asset, local, ok, tc.wantAsset, tc.want, tc.ok)
		}
	}

	ffPlatforms := [][2]string{
		{"darwin", "arm64"},
		{"darwin", "amd64"},
		{"linux", "amd64"},
		{"linux", "arm64"},
		{"linux", "386"},
		{"linux", "arm"},
		{"windows", "amd64"},
		{"windows", "arm64"},
	}
	for _, p := range ffPlatforms {
		spec, ok := toolchain.FFmpegAssetFor(p[0], p[1])
		if !ok || spec.AssetGz == "" || len(spec.SHA256) != 64 {
			t.Fatalf("invalid ffmpeg spec for %v: %+v, ok=%v", p, spec, ok)
		}
		if _, err := hex.DecodeString(spec.SHA256); err != nil {
			t.Fatalf("non-hex SHA256 for %v: %v", p, err)
		}
	}
	if _, ok := toolchain.FFmpegAssetFor("plan9", "amd64"); ok {
		t.Fatal("expected unsupported platform false")
	}
}

func TestParseSHA256Sums(t *testing.T) {
	validHash := strings.Repeat("a1", 32)
	manifest := fmt.Sprintf("# comment\r\n\r\n%s  *yt-dlp_linux\r\n%s  yt-dlp.exe\r\n", validHash, strings.Repeat("b2", 32))

	got, err := toolchain.ParseSHA256Sums(manifest, "yt-dlp_linux")
	if err != nil || got != validHash {
		t.Fatalf("got %q, err=%v", got, err)
	}
	if _, err := toolchain.ParseSHA256Sums(manifest, "missing_bin"); err == nil {
		t.Fatal("expected error for missing file")
	}
	if _, err := toolchain.ParseSHA256Sums(strings.Repeat("zz", 32)+"  yt-dlp_linux\n", "yt-dlp_linux"); err == nil {
		t.Fatal("expected error for invalid hex")
	}
}

func TestDefaultNewHTTPClient(t *testing.T) {
	c1, err := toolchain.DefaultNewHTTPClient("", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tr1 := c1.Transport.(*http.Transport)
	if tr1.Proxy != nil {
		t.Fatal("expected nil Proxy function when proxy string is empty")
	}

	c2, err := toolchain.DefaultNewHTTPClient("http://127.0.0.1:7890", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	tr2 := c2.Transport.(*http.Transport)
	if tr2.Proxy == nil || tr2.TLSClientConfig == nil || !tr2.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("expected proxy and InsecureSkipVerify configured")
	}

	if _, err := toolchain.DefaultNewHTTPClient("not-a-valid-proxy", false); err == nil {
		t.Fatal("expected error on invalid proxy URL")
	}
}

func TestFindYtDlpAndFFmpegPrecedence(t *testing.T) {
	binDir := setupToolchain(t)
	toolchain.LookPathFn = func(name string) (string, error) {
		return "/usr/bin/" + name, nil
	}

	// 1. Falls back to PATH when managed BinDir is empty
	if got := toolchain.FindYtDlp(); got != "/usr/bin/yt-dlp" {
		t.Fatalf("expected PATH yt-dlp, got %q", got)
	}
	if got := toolchain.FindFFmpeg(); got != "/usr/bin/ffmpeg" {
		t.Fatalf("expected PATH ffmpeg, got %q", got)
	}

	// 2. Empty 0-byte file in BinDir is ignored -> still uses PATH
	_ = os.MkdirAll(binDir, 0o755)
	managedYt := filepath.Join(binDir, "yt-dlp")
	managedFF := filepath.Join(binDir, "ffmpeg")
	_ = os.WriteFile(managedYt, nil, 0o755)
	if got := toolchain.FindYtDlp(); got != "/usr/bin/yt-dlp" {
		t.Fatalf("expected 0-byte managed file ignored, got %q", got)
	}

	// 3. Valid managed binary takes precedence over PATH
	_ = os.WriteFile(managedYt, []byte("bin"), 0o755)
	_ = os.WriteFile(managedFF, []byte("bin"), 0o755)
	if got := toolchain.FindYtDlp(); got != managedYt {
		t.Fatalf("expected managed yt-dlp %q, got %q", managedYt, got)
	}
	if got := toolchain.FindFFmpeg(); got != managedFF {
		t.Fatalf("expected managed ffmpeg %q, got %q", managedFF, got)
	}

	// 4. Windows .exe naming + missing from both managed and PATH
	toolchain.GOOS = "windows"
	toolchain.LookPathFn = func(string) (string, error) { return "", errors.New("not found") }
	if got := toolchain.FindYtDlp(); got != "" {
		t.Fatalf("expected empty on windows when .exe missing, got %q", got)
	}
	if got := toolchain.FindFFmpeg(); got != "" {
		t.Fatalf("expected empty on windows when .exe missing, got %q", got)
	}
}

func TestBootstrapYtDlpDownloadUpdateAndChecksumReject(t *testing.T) {
	binDir := setupToolchain(t)
	payloadV1 := []byte("#!/bin/sh\necho ytdlp-v1\n")
	hashV1 := sha256Hex(payloadV1)

	binDownloads := 0
	var currentPayload = payloadV1
	var currentSums = fmt.Sprintf("%s  yt-dlp_linux\n", hashV1)

	toolchain.NewHTTPClientFn = func(string, bool) (*http.Client, error) {
		return &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/SHA2-256SUMS"):
					return &http.Response{
						StatusCode: 200,
						Body:       io.NopCloser(strings.NewReader(currentSums)),
					}, nil
				case strings.HasSuffix(r.URL.Path, "/yt-dlp_linux"):
					binDownloads++
					return &http.Response{
						StatusCode: 200,
						Body:       io.NopCloser(bytes.NewReader(currentPayload)),
					}, nil
				default:
					return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("not found"))}, nil
				}
			}),
		}, nil
	}

	// 1. Initial auto-bootstrap
	res1 := toolchain.BootstrapYtDlp(toolchain.Options{BinDir: binDir}, false)
	wantPath := filepath.Join(binDir, "yt-dlp")
	if res1.Path != wantPath || binDownloads != 1 {
		t.Fatalf("bootstrap failed: res=%+v downloads=%d", res1, binDownloads)
	}
	gotBytes, err := os.ReadFile(wantPath)
	if err != nil || !bytes.Equal(gotBytes, payloadV1) {
		t.Fatalf("installed bytes mismatch: %q, err=%v", gotBytes, err)
	}

	// 2. --update-deps when already matching upstream SHA-256 -> skips re-downloading binary!
	res2 := toolchain.BootstrapYtDlp(toolchain.Options{BinDir: binDir}, true)
	if res2.Path != wantPath || binDownloads != 1 || !hasMsgText(res2.Messages, "已是最新版本") {
		t.Fatalf("expected skip download when up-to-date, downloads=%d res=%+v", binDownloads, res2)
	}

	// 3. Upstream publishes v2 -> --update-deps downloads and replaces
	payloadV2 := []byte("#!/bin/sh\necho ytdlp-v2\n")
	currentPayload = payloadV2
	currentSums = fmt.Sprintf("%s  yt-dlp_linux\n", sha256Hex(payloadV2))
	res3 := toolchain.BootstrapYtDlp(toolchain.Options{BinDir: binDir}, true)
	if res3.Path != wantPath || binDownloads != 2 || !hasMsgText(res3.Messages, "已更新至最新版本") {
		t.Fatalf("expected v2 update, downloads=%d res=%+v", binDownloads, res3)
	}
	gotV2, _ := os.ReadFile(wantPath)
	if !bytes.Equal(gotV2, payloadV2) {
		t.Fatalf("expected v2 content, got %q", gotV2)
	}

	// 4. Tampered payload rejected by SHA-256 check, existing binary preserved, temp cleaned
	currentSums = fmt.Sprintf("%s  yt-dlp_linux\n", sha256Hex([]byte("expected-v3-binary")))
	currentPayload = []byte("tampered-evil-binary")
	resTamper := toolchain.BootstrapYtDlp(toolchain.Options{BinDir: binDir}, true)
	if resTamper.Path != "" || !hasMsgText(resTamper.Messages, "SHA-256 校验失败") {
		t.Fatalf("expected SHA-256 failure, got %+v", resTamper)
	}
	stillV2, _ := os.ReadFile(wantPath)
	if !bytes.Equal(stillV2, payloadV2) {
		t.Fatal("existing valid binary should remain untouched on failed update")
	}
	temps, _ := filepath.Glob(filepath.Join(binDir, "_temp_*"))
	if len(temps) != 0 {
		t.Fatalf("leftover temp files: %v", temps)
	}
}

func TestBootstrapFFmpegDownloadStampAndErrorModes(t *testing.T) {
	binDir := setupToolchain(t)
	rawFF := []byte("\x7fELF-fake-static-ffmpeg")
	gzFF := gzipBytes(t, rawFF)
	gzHash := sha256Hex(gzFF)

	toolchain.FFmpegAssetForFn = func(string, string) (toolchain.FFmpegSpec, bool) {
		return toolchain.FFmpegSpec{
			AssetGz:   "ffmpeg-linux-x64.gz",
			LocalName: "ffmpeg",
			SHA256:    gzHash,
		}, true
	}

	ffDownloads := 0
	serveBytes := gzFF
	toolchain.NewHTTPClientFn = func(string, bool) (*http.Client, error) {
		return &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/ffmpeg-linux-x64.gz") {
					ffDownloads++
					return &http.Response{
						StatusCode: 200,
						Body:       io.NopCloser(bytes.NewReader(serveBytes)),
					}, nil
				}
				return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("err"))}, nil
			}),
		}, nil
	}

	// 1. Initial auto-bootstrap gunzips and verifies SHA-256
	res1 := toolchain.BootstrapFFmpeg(toolchain.Options{BinDir: binDir}, false)
	wantFF := filepath.Join(binDir, "ffmpeg")
	if res1.Path != wantFF || ffDownloads != 1 {
		t.Fatalf("ffmpeg bootstrap failed: res=%+v downloads=%d", res1, ffDownloads)
	}
	gotFF, err := os.ReadFile(wantFF)
	if err != nil || !bytes.Equal(gotFF, rawFF) {
		t.Fatalf("gunzipped content mismatch: %q, err=%v", gotFF, err)
	}

	// 2. --update-deps skips re-downloading when stamp matches FFmpegReleaseTag
	res2 := toolchain.BootstrapFFmpeg(toolchain.Options{BinDir: binDir}, true)
	if res2.Path != wantFF || ffDownloads != 1 || !hasMsgText(res2.Messages, "已是内置推荐版本") {
		t.Fatalf("expected stamp hit skip, downloads=%d res=%+v", ffDownloads, res2)
	}

	// 3. Tampered gzip -> non-forced returns "warn", forced returns "error"
	badDir := t.TempDir()
	serveBytes = gzipBytes(t, []byte("different-content"))
	resWarn := toolchain.BootstrapFFmpeg(toolchain.Options{BinDir: badDir}, false)
	if resWarn.Path != "" || len(resWarn.Messages) == 0 || resWarn.Messages[len(resWarn.Messages)-1].Level != "warn" {
		t.Fatalf("expected warn degradation on normal run, got %+v", resWarn)
	}
	resErr := toolchain.BootstrapFFmpeg(toolchain.Options{BinDir: badDir}, true)
	if resErr.Path != "" || len(resErr.Messages) == 0 || resErr.Messages[len(resErr.Messages)-1].Level != "error" {
		t.Fatalf("expected error level on forceUpdate, got %+v", resErr)
	}

	// 4. Corrupt non-gzip response
	serveBytes = []byte("not-gzip-at-all")
	resCorrupt := toolchain.BootstrapFFmpeg(toolchain.Options{BinDir: badDir}, false)
	if resCorrupt.Path != "" || !hasMsgText(resCorrupt.Messages, "解压") {
		t.Fatalf("expected gunzip error message, got %+v", resCorrupt)
	}
}

func TestUpdateAllAndUnsupportedPlatformAndMirrors(t *testing.T) {
	binDir := setupToolchain(t)

	// Unsupported platform returns clean failure messages without panicking
	toolchain.GOOS = "solaris"
	toolchain.GOARCH = "sparc64"
	upFail := toolchain.UpdateAll(toolchain.Options{BinDir: binDir})
	if upFail.Success || upFail.YtDlpPath != "" || upFail.FFmpegPath != "" {
		t.Fatalf("expected failure on unsupported platform, got %+v", upFail)
	}

	// Mirror env vars + UpdateAll full success
	toolchain.GOOS = "linux"
	toolchain.GOARCH = "amd64"
	ytBytes := []byte("yt-bin")
	ffRaw := []byte("ff-bin")
	ffGz := gzipBytes(t, ffRaw)
	toolchain.FFmpegAssetForFn = func(string, string) (toolchain.FFmpegSpec, bool) {
		return toolchain.FFmpegSpec{AssetGz: "ffmpeg-linux-x64.gz", LocalName: "ffmpeg", SHA256: sha256Hex(ffGz)}, true
	}

	t.Setenv("BILI_DL_YTDLP_MIRROR", "https://mirror.example.com/ytdlp/")
	t.Setenv("BILI_DL_FFMPEG_MIRROR", "https://mirror.example.com/ffmpeg/")

	var seenHosts []string
	toolchain.NewHTTPClientFn = func(string, bool) (*http.Client, error) {
		return &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				seenHosts = append(seenHosts, r.URL.Host)
				switch {
				case strings.HasSuffix(r.URL.Path, "/SHA2-256SUMS"):
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sha256Hex(ytBytes) + "  yt-dlp_linux\n"))}, nil
				case strings.HasSuffix(r.URL.Path, "/yt-dlp_linux"):
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(ytBytes))}, nil
				case strings.HasSuffix(r.URL.Path, "/ffmpeg-linux-x64.gz"):
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(ffGz))}, nil
				default:
					return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			}),
		}, nil
	}

	upOK := toolchain.UpdateAll(toolchain.Options{BinDir: binDir})
	if !upOK.Success || upOK.YtDlpPath == "" || upOK.FFmpegPath == "" {
		t.Fatalf("expected UpdateAll success, got %+v", upOK)
	}
	for _, h := range seenHosts {
		if h != "mirror.example.com" {
			t.Fatalf("expected mirror host used, got %q", h)
		}
	}

	// Additional error branches: invalid proxy, HTTP 500 on sums/binary, missing entry in sums, empty body
	toolchain.NewHTTPClientFn = toolchain.DefaultNewHTTPClient
	if res := toolchain.BootstrapYtDlp(toolchain.Options{BinDir: binDir, Proxy: "bad-proxy"}, false); res.Path != "" {
		t.Fatal("expected failure on invalid proxy for yt-dlp")
	}
	if res := toolchain.BootstrapFFmpeg(toolchain.Options{BinDir: binDir, Proxy: "bad-proxy"}, false); res.Path != "" {
		t.Fatal("expected failure on invalid proxy for ffmpeg")
	}

	// HTTP 500 on SHA2-256SUMS & ffmpeg
	toolchain.NewHTTPClientFn = func(string, bool) (*http.Client, error) {
		return &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 502, Body: io.NopCloser(strings.NewReader("bad gateway"))}, nil
			}),
		}, nil
	}
	if res := toolchain.BootstrapYtDlp(toolchain.Options{BinDir: t.TempDir(), YtDlpBaseURL: "https://x.test"}, false); res.Path != "" {
		t.Fatal("expected failure on HTTP 502 sums")
	}
	if res := toolchain.BootstrapFFmpeg(toolchain.Options{BinDir: t.TempDir(), FFmpegBaseURL: "https://x.test"}, false); res.Path != "" {
		t.Fatal("expected failure on HTTP 502 ffmpeg")
	}

	// Sums missing target + empty binary body
	step := 0
	toolchain.NewHTTPClientFn = func(string, bool) (*http.Client, error) {
		return &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/SHA2-256SUMS") {
					step++
					if step == 1 {
						return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sha256Hex(ytBytes) + "  other_file\n"))}, nil
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sha256Hex(ytBytes) + "  yt-dlp_linux\n"))}, nil
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(nil))}, nil
			}),
		}, nil
	}
	if res := toolchain.BootstrapYtDlp(toolchain.Options{BinDir: t.TempDir()}, false); res.Path != "" {
		t.Fatal("expected failure when sums lacks target asset")
	}
	if res := toolchain.BootstrapYtDlp(toolchain.Options{BinDir: t.TempDir()}, false); res.Path != "" {
		t.Fatal("expected failure on 0-byte binary body")
	}
}
