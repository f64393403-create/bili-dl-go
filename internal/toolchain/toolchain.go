// Package toolchain manages automatic discovery, on-demand downloading, SHA-256
// verification, and updates for the standalone static ffmpeg binary.
//
// Pure logic — returns structured result structs + []config.Message and never
// imports or calls ui functions directly.
package toolchain

import (
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/paths"
)

const (
	maxBinaryBytes = 256 << 20 // 256 MiB cap for binary / decompressed stream
	ffmpegStamp    = "ffmpeg.version"
)

// Injectable platform, lookup, and HTTP hooks for deterministic unit testing.
var (
	GOOS             = runtime.GOOS
	GOARCH           = runtime.GOARCH
	LookPathFn       = exec.LookPath
	NewHTTPClientFn  = DefaultNewHTTPClient
	FFmpegAssetForFn = FFmpegAssetFor
)

// FFmpegSpec describes a platform-specific static ffmpeg .gz release asset.
type FFmpegSpec struct {
	AssetGz   string
	LocalName string
	SHA256    string
}

// Options configures managed binary resolution and network downloads.
type Options struct {
	BinDir        string
	Proxy         string
	Insecure      bool
	FFmpegBaseURL string
}

// ToolResult holds the outcome of resolving or bootstrapping a single binary.
type ToolResult struct {
	Path     string
	Messages []config.Message
}

// UpdateResult holds the outcome of an explicit --update-deps operation.
type UpdateResult struct {
	Success    bool
	FFmpegPath string
	Messages   []config.Message
}

// FFmpegAssetFor maps (goos, goarch) to the pinned ffmpeg-static b6.1.1 .gz asset
// and its immutable SHA-256 digest.
func FFmpegAssetFor(goos, goarch string) (FFmpegSpec, bool) {
	switch goos {
	case "darwin":
		switch goarch {
		case "arm64":
			return FFmpegSpec{
				AssetGz:   "ffmpeg-darwin-arm64.gz",
				LocalName: "ffmpeg",
				SHA256:    "8923876afa8db5585022d7860ec7e589af192f441c56793971276d450ed3bbfa",
			}, true
		case "amd64":
			return FFmpegSpec{
				AssetGz:   "ffmpeg-darwin-x64.gz",
				LocalName: "ffmpeg",
				SHA256:    "929b375c1182d956c51f7ac25e0b2b0411fb01f6f407aa15c9758efeb4242106",
			}, true
		}
	case "linux":
		switch goarch {
		case "amd64":
			return FFmpegSpec{
				AssetGz:   "ffmpeg-linux-x64.gz",
				LocalName: "ffmpeg",
				SHA256:    "bfe8a8fc511530457b528c48d77b5737527b504a3797a9bc4866aeca69c2dffa",
			}, true
		case "arm64":
			return FFmpegSpec{
				AssetGz:   "ffmpeg-linux-arm64.gz",
				LocalName: "ffmpeg",
				SHA256:    "754a678672298bc68156adff58aa7385a592c2b30b1d0ae8750c45c915c4bac0",
			}, true
		case "386":
			return FFmpegSpec{
				AssetGz:   "ffmpeg-linux-ia32.gz",
				LocalName: "ffmpeg",
				SHA256:    "169b27c078a8ecedb814cac67afccf15a9868d63e9d74ef86088adefaa500d00",
			}, true
		case "arm":
			return FFmpegSpec{
				AssetGz:   "ffmpeg-linux-arm.gz",
				LocalName: "ffmpeg",
				SHA256:    "64b115a12f0ab77c277e3c418aae8b40ef881e75e746a0e2d066a206b9bc5172",
			}, true
		}
	case "windows":
		if goarch == "amd64" || goarch == "arm64" {
			return FFmpegSpec{
				AssetGz:   "ffmpeg-win32-x64.gz",
				LocalName: "ffmpeg.exe",
				SHA256:    "8883a3dffbd0a16cf4ef95206ea05283f78908dbfb118f73c83f4951dcc06d77",
			}, true
		}
	}
	return FFmpegSpec{}, false
}

// DefaultNewHTTPClient builds an *http.Client honoring explicit proxy and TLS settings.
// When proxyStr is empty, environment proxies are intentionally ignored so config.toml's
// proxy = "" invariant holds for binary downloads as well.
func DefaultNewHTTPClient(proxyStr string, insecure bool) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	if proxyStr != "" {
		u, err := url.Parse(proxyStr)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return nil, fmt.Errorf("无效代理地址 %q", proxyStr)
		}
		tr.Proxy = http.ProxyURL(u)
	}
	if insecure {
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec
		} else {
			tr.TLSClientConfig = tr.TLSClientConfig.Clone()
			tr.TLSClientConfig.InsecureSkipVerify = true
		}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   config.BootstrapTimeout,
	}, nil
}

func resolveBinDir(binDir string) string {
	if binDir != "" {
		return binDir
	}
	return paths.BinDir()
}

func resolveFFmpegBase(override string) string {
	if override != "" {
		return strings.TrimRight(override, "/")
	}
	if env := os.Getenv("BILI_DL_FFMPEG_MIRROR"); env != "" {
		return strings.TrimRight(env, "/")
	}
	return config.FFmpegReleaseBaseURL
}

func executableName(base string) string {
	if GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

func isUsableFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir() && fi.Size() > 0
}

// FindManagedFFmpeg returns the managed ffmpeg binary path if installed, or "".
func FindManagedFFmpeg(binDir string) string {
	p := filepath.Join(resolveBinDir(binDir), executableName("ffmpeg"))
	if isUsableFile(p) {
		return p
	}
	return ""
}

// FindFFmpeg locates ffmpeg, checking the managed BinDir first and falling back to PATH.
func FindFFmpeg() string {
	if p := FindManagedFFmpeg(""); p != "" {
		return p
	}
	p, err := LookPathFn("ffmpeg")
	if err != nil {
		return ""
	}
	return p
}

func randomHex8() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(b[:])
}

func doGet(client *http.Client, targetURL string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", config.AppName+"/"+config.EffectiveVersion())
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d (%s)", resp.StatusCode, targetURL)
	}
	return resp, nil
}

func replaceExecutable(tempPath, destPath string) error {
	if GOOS != "windows" {
		if err := os.Chmod(tempPath, 0o755); err != nil {
			return err
		}
	}
	if _, err := os.Stat(destPath); err == nil {
		_ = os.Chmod(destPath, 0o755)
	}
	return os.Rename(tempPath, destPath)
}

// BootstrapFFmpeg downloads, SHA-256 verifies, and gunzips the static ffmpeg binary
// into BinDir. When forceUpdate is false, failures emit "warn" messages so callers
// can degrade gracefully without aborting video downloads.
func BootstrapFFmpeg(opts Options, forceUpdate bool) ToolResult {
	failLevel := "warn"
	failPrefix := "[警告]"
	failSuffix := "，将降级为单文件直下模式并跳过容器重封装"
	if forceUpdate {
		failLevel = "error"
		failPrefix = "[错误]"
		failSuffix = ""
	}
	failMsg := func(msgs []config.Message, detail string) ToolResult {
		msgs = append(msgs, config.Message{
			Level: failLevel,
			Text:  fmt.Sprintf("%s 自动准备 ffmpeg 失败（%s）%s", failPrefix, detail, failSuffix),
		})
		return ToolResult{Messages: msgs}
	}

	spec, ok := FFmpegAssetForFn(GOOS, GOARCH)
	if !ok {
		return failMsg(nil, fmt.Sprintf("当前平台 %s/%s 暂不支持自动下载 ffmpeg", GOOS, GOARCH))
	}

	binDir := resolveBinDir(opts.BinDir)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return failMsg(nil, fmt.Sprintf("无法创建目录 %s: %v", binDir, err))
	}

	destPath := filepath.Join(binDir, spec.LocalName)
	stampPath := filepath.Join(binDir, ffmpegStamp)
	if forceUpdate && isUsableFile(destPath) {
		if rawStamp, err := os.ReadFile(stampPath); err == nil && strings.TrimSpace(string(rawStamp)) == config.FFmpegReleaseTag {
			if GOOS != "windows" {
				_ = os.Chmod(destPath, 0o755)
			}
			return ToolResult{
				Path: destPath,
				Messages: []config.Message{
					{Level: "ok", Text: fmt.Sprintf("[OK] ffmpeg 已是内置推荐版本 (%s) -> %s", config.FFmpegReleaseTag, destPath)},
				},
			}
		}
	}

	client, err := NewHTTPClientFn(opts.Proxy, opts.Insecure)
	if err != nil {
		return failMsg(nil, err.Error())
	}

	var msgs []config.Message
	if forceUpdate {
		msgs = append(msgs, config.Message{Level: "info", Text: fmt.Sprintf("[组件] 正在下载静态组件 ffmpeg (%s / %s)...", config.FFmpegReleaseTag, spec.AssetGz)})
	} else {
		msgs = append(msgs, config.Message{Level: "info", Text: fmt.Sprintf("[组件] 未检测到 ffmpeg，正在自动下载静态组件 (%s)...", spec.AssetGz)})
	}

	baseURL := resolveFFmpegBase(opts.FFmpegBaseURL)
	resp, err := doGet(client, baseURL+"/"+spec.AssetGz)
	if err != nil {
		return failMsg(msgs, err.Error())
	}

	gzHasher := sha256.New()
	tee := io.TeeReader(io.LimitReader(resp.Body, maxBinaryBytes), gzHasher)
	gzReader, err := gzip.NewReader(tee)
	if err != nil {
		_ = resp.Body.Close()
		return failMsg(msgs, fmt.Sprintf("解压初始化失败: %v", err))
	}

	tempPath := filepath.Join(binDir, fmt.Sprintf("_temp_%s_%s", spec.LocalName, randomHex8()))
	outFile, err := os.OpenFile(tempPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		_ = gzReader.Close()
		_ = resp.Body.Close()
		return failMsg(msgs, fmt.Sprintf("创建临时文件失败: %v", err))
	}

	written, copyErr := io.Copy(outFile, io.LimitReader(gzReader, maxBinaryBytes))
	gzCloseErr := gzReader.Close()
	_, _ = io.Copy(io.Discard, tee)
	fileCloseErr := outFile.Close()
	_ = resp.Body.Close()

	if copyErr != nil || gzCloseErr != nil || fileCloseErr != nil || written == 0 {
		_ = os.Remove(tempPath)
		detail := copyErr
		if detail == nil {
			detail = gzCloseErr
		}
		if detail == nil {
			detail = fileCloseErr
		}
		if detail == nil {
			detail = errors.New("解压内容为空")
		}
		return failMsg(msgs, fmt.Sprintf("下载/解压失败: %v", detail))
	}

	actualSHA := hex.EncodeToString(gzHasher.Sum(nil))
	if !strings.EqualFold(actualSHA, spec.SHA256) {
		_ = os.Remove(tempPath)
		return failMsg(msgs, fmt.Sprintf("SHA-256 校验失败: 期望 %s，实际 %s", spec.SHA256[:12], actualSHA[:12]))
	}

	if err := replaceExecutable(tempPath, destPath); err != nil {
		_ = os.Remove(tempPath)
		return failMsg(msgs, fmt.Sprintf("安装文件失败: %v", err))
	}
	_ = os.WriteFile(stampPath, []byte(config.FFmpegReleaseTag+"\n"), 0o644)

	msgs = append(msgs, config.Message{Level: "ok", Text: fmt.Sprintf("[OK] ffmpeg 已自动准备就绪 -> %s", destPath)})
	return ToolResult{Path: destPath, Messages: msgs}
}

// UpdateAll installs or updates the managed static ffmpeg binary in BinDir (used by --update-deps).
func UpdateAll(opts Options) UpdateResult {
	ffRes := BootstrapFFmpeg(opts, true)
	return UpdateResult{
		Success:    ffRes.Path != "",
		FFmpegPath: ffRes.Path,
		Messages:   ffRes.Messages,
	}
}
