package toolchain_test

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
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
	origFFAsset := toolchain.FFmpegAssetForFn
	origPathGOOS := paths.GOOS
	origHome := paths.HomeDir

	tmpHome := t.TempDir()
	paths.GOOS = "linux"
	paths.HomeDir = func() string { return tmpHome }
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmpHome, ".local", "share"))
	t.Setenv("BILI_DL_FFMPEG_MIRROR", "")

	toolchain.GOOS = "linux"
	toolchain.GOARCH = "amd64"

	t.Cleanup(func() {
		toolchain.GOOS = origGOOS
		toolchain.GOARCH = origGOARCH
		toolchain.LookPathFn = origLook
		toolchain.NewHTTPClientFn = origClient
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

func TestFFmpegAssetMatrix(t *testing.T) {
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

func TestFindFFmpegPrecedence(t *testing.T) {
	binDir := setupToolchain(t)
	toolchain.LookPathFn = func(name string) (string, error) {
		return "/usr/bin/" + name, nil
	}

	// 1. Falls back to PATH when managed BinDir is empty
	if got := toolchain.FindFFmpeg(); got != "/usr/bin/ffmpeg" {
		t.Fatalf("expected PATH ffmpeg, got %q", got)
	}

	// 2. Empty 0-byte file in BinDir is ignored -> still uses PATH
	_ = os.MkdirAll(binDir, 0o755)
	managedFF := filepath.Join(binDir, "ffmpeg")
	_ = os.WriteFile(managedFF, nil, 0o755)
	if got := toolchain.FindFFmpeg(); got != "/usr/bin/ffmpeg" {
		t.Fatalf("expected 0-byte managed file ignored, got %q", got)
	}

	// 3. Valid managed binary takes precedence over PATH
	_ = os.WriteFile(managedFF, []byte("bin"), 0o755)
	if got := toolchain.FindFFmpeg(); got != managedFF {
		t.Fatalf("expected managed ffmpeg %q, got %q", managedFF, got)
	}

	// 4. Windows .exe naming + missing from both managed and PATH
	toolchain.GOOS = "windows"
	toolchain.LookPathFn = func(string) (string, error) { return "", errors.New("not found") }
	if got := toolchain.FindFFmpeg(); got != "" {
		t.Fatalf("expected empty on windows when .exe missing, got %q", got)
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
	if upFail.Success || upFail.FFmpegPath != "" {
		t.Fatalf("expected failure on unsupported platform, got %+v", upFail)
	}

	// Mirror env var + UpdateAll full success
	toolchain.GOOS = "linux"
	toolchain.GOARCH = "amd64"
	ffRaw := []byte("ff-bin")
	ffGz := gzipBytes(t, ffRaw)
	toolchain.FFmpegAssetForFn = func(string, string) (toolchain.FFmpegSpec, bool) {
		return toolchain.FFmpegSpec{AssetGz: "ffmpeg-linux-x64.gz", LocalName: "ffmpeg", SHA256: sha256Hex(ffGz)}, true
	}

	t.Setenv("BILI_DL_FFMPEG_MIRROR", "https://mirror.example.com/ffmpeg/")

	var seenHosts []string
	toolchain.NewHTTPClientFn = func(string, bool) (*http.Client, error) {
		return &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				seenHosts = append(seenHosts, r.URL.Host)
				if strings.HasSuffix(r.URL.Path, "/ffmpeg-linux-x64.gz") {
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(ffGz))}, nil
				}
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(""))}, nil
			}),
		}, nil
	}

	upOK := toolchain.UpdateAll(toolchain.Options{BinDir: binDir})
	if !upOK.Success || upOK.FFmpegPath == "" {
		t.Fatalf("expected UpdateAll success, got %+v", upOK)
	}
	for _, h := range seenHosts {
		if h != "mirror.example.com" {
			t.Fatalf("expected mirror host used, got %q", h)
		}
	}

	// Additional error branches: invalid proxy and HTTP 502 on ffmpeg
	toolchain.NewHTTPClientFn = toolchain.DefaultNewHTTPClient
	if res := toolchain.BootstrapFFmpeg(toolchain.Options{BinDir: binDir, Proxy: "bad-proxy"}, false); res.Path != "" {
		t.Fatal("expected failure on invalid proxy for ffmpeg")
	}

	toolchain.NewHTTPClientFn = func(string, bool) (*http.Client, error) {
		return &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 502, Body: io.NopCloser(strings.NewReader("bad gateway"))}, nil
			}),
		}, nil
	}
	if res := toolchain.BootstrapFFmpeg(toolchain.Options{BinDir: t.TempDir(), FFmpegBaseURL: "https://x.test"}, false); res.Path != "" {
		t.Fatal("expected failure on HTTP 502 ffmpeg")
	}
}
