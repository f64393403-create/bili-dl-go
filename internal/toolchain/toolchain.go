// Package toolchain manages automatic discovery, on-demand downloading, SHA-256
// verification, and updates for standalone yt-dlp and ffmpeg binaries.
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
	maxSumsBytes   = 1 << 20   // 1 MiB cap for SHA2-256SUMS manifest
	maxBinaryBytes = 256 << 20 // 256 MiB cap for binary / decompressed stream
	ffmpegStamp    = "ffmpeg.version"
)

// Injectable platform, lookup, and HTTP hooks for deterministic unit testing.
var (
	GOOS             = runtime.GOOS
	GOARCH           = runtime.GOARCH
	LookPathFn       = exec.LookPath
	NewHTTPClientFn  = DefaultNewHTTPClient
	YtDlpAssetForFn  = YtDlpAssetFor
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
	YtDlpBaseURL  string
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
	YtDlpPath  string
	FFmpegPath string
	Messages   []config.Message
}

// YtDlpAssetFor maps (goos, goarch) to the standalone yt-dlp release asset name
// and local executable filename.
func YtDlpAssetFor(goos, goarch string) (assetName, localName string, ok bool) {
	switch goos {
	case "windows":
		switch goarch {
		case "amd64":
			return "yt-dlp.exe", "yt-dlp.exe", true
		case "arm64":
			return "yt-dlp_arm64.exe", "yt-dlp.exe", true
		case "386":
			return "yt-dlp_x86.exe", "yt-dlp.exe", true
		}
	case "darwin":
		if goarch == "amd64" || goarch == "arm64" {
			return "yt-dlp_macos", "yt-dlp", true
		}
	case "linux":
		switch goarch {
		case "amd64":
			return "yt-dlp_linux", "yt-dlp", true
		case "arm64":
			return "yt-dlp_linux_aarch64", "yt-dlp", true
		}
	}
	return "", "", false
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

func resolveYtDlpBase(override string) string {
	if override != "" {
		return strings.TrimRight(override, "/")
	}
	if env := os.Getenv("BILI_DL_YTDLP_MIRROR"); env != "" {
		return strings.TrimRight(env, "/")
	}
	return config.YtDlpReleaseBaseURL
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

// FindManagedYtDlp returns the managed yt-dlp binary path if installed, or "".
func FindManagedYtDlp(binDir string) string {
	p := filepath.Join(resolveBinDir(binDir), executableName("yt-dlp"))
	if isUsableFile(p) {
		return p
	}
	return ""
}

// FindManagedFFmpeg returns the managed ffmpeg binary path if installed, or "".
func FindManagedFFmpeg(binDir string) string {
	p := filepath.Join(resolveBinDir(binDir), executableName("ffmpeg"))
	if isUsableFile(p) {
		return p
	}
	return ""
}

// FindYtDlp locates yt-dlp, checking the managed BinDir first and falling back to PATH.
func FindYtDlp() string {
	if p := FindManagedYtDlp(""); p != "" {
		return p
	}
	p, err := LookPathFn("yt-dlp")
	if err != nil {
		return ""
	}
	return p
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

// ParseSHA256Sums extracts the expected hex SHA-256 digest for targetFile from a
// standard GNU coreutils SHA2-256SUMS manifest.
func ParseSHA256Sums(manifest, targetFile string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(manifest, "\r\n", "\n"), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hash := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		if name == targetFile && len(hash) == 64 {
			if _, err := hex.DecodeString(hash); err == nil {
				return hash, nil
			}
		}
	}
	return "", fmt.Errorf("SHA2-256SUMS 中未找到 %s 的校验值", targetFile)
}

func randomHex8() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(b[:])
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func doGet(client *http.Client, targetURL string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", config.AppName+"/"+config.Version)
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

// BootstrapYtDlp downloads (or updates when forceUpdate is true) the standalone
// yt-dlp binary into BinDir and verifies it against upstream SHA2-256SUMS.
func BootstrapYtDlp(opts Options, forceUpdate bool) ToolResult {
	asset, localName, ok := YtDlpAssetForFn(GOOS, GOARCH)
	if !ok {
		return ToolResult{
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[错误] 当前平台 (%s/%s) 暂不支持自动下载 yt-dlp，请手动安装", GOOS, GOARCH)},
			},
		}
	}

	binDir := resolveBinDir(opts.BinDir)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return ToolResult{
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[错误] 无法创建组件目录 %s: %v", binDir, err)},
			},
		}
	}

	client, err := NewHTTPClientFn(opts.Proxy, opts.Insecure)
	if err != nil {
		return ToolResult{
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[错误] 下载器初始化失败: %v", err)},
			},
		}
	}

	var msgs []config.Message
	if forceUpdate {
		msgs = append(msgs, config.Message{Level: "info", Text: fmt.Sprintf("[组件] 正在检查并更新 yt-dlp (%s)...", asset)})
	} else {
		msgs = append(msgs, config.Message{Level: "info", Text: fmt.Sprintf("[组件] 未检测到 yt-dlp，正在自动下载独立运行版 (%s)...", asset)})
	}

	baseURL := resolveYtDlpBase(opts.YtDlpBaseURL)
	sumsResp, err := doGet(client, baseURL+"/SHA2-256SUMS")
	if err != nil {
		msgs = append(msgs, config.Message{Level: "error", Text: fmt.Sprintf("[错误] 获取 yt-dlp 校验文件失败: %v", err)})
		return ToolResult{Messages: msgs}
	}
	sumsBytes, readErr := io.ReadAll(io.LimitReader(sumsResp.Body, maxSumsBytes))
	_ = sumsResp.Body.Close()
	if readErr != nil {
		msgs = append(msgs, config.Message{Level: "error", Text: fmt.Sprintf("[错误] 读取 yt-dlp 校验文件失败: %v", readErr)})
		return ToolResult{Messages: msgs}
	}

	expectedSHA, err := ParseSHA256Sums(string(sumsBytes), asset)
	if err != nil {
		msgs = append(msgs, config.Message{Level: "error", Text: fmt.Sprintf("[错误] 解析 yt-dlp 校验值失败: %v", err)})
		return ToolResult{Messages: msgs}
	}

	destPath := filepath.Join(binDir, localName)
	if forceUpdate && isUsableFile(destPath) {
		if curSHA, shaErr := fileSHA256(destPath); shaErr == nil && strings.EqualFold(curSHA, expectedSHA) {
			if GOOS != "windows" {
				_ = os.Chmod(destPath, 0o755)
			}
			msgs = append(msgs, config.Message{Level: "ok", Text: fmt.Sprintf("[OK] yt-dlp 已是最新版本 -> %s", destPath)})
			return ToolResult{Path: destPath, Messages: msgs}
		}
	}

	binResp, err := doGet(client, baseURL+"/"+asset)
	if err != nil {
		msgs = append(msgs, config.Message{Level: "error", Text: fmt.Sprintf("[错误] 下载 yt-dlp 失败: %v", err)})
		return ToolResult{Messages: msgs}
	}

	tempPath := filepath.Join(binDir, fmt.Sprintf("_temp_%s_%s", localName, randomHex8()))
	outFile, err := os.OpenFile(tempPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		_ = binResp.Body.Close()
		msgs = append(msgs, config.Message{Level: "error", Text: fmt.Sprintf("[错误] 创建临时文件失败: %v", err)})
		return ToolResult{Messages: msgs}
	}

	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(outFile, hasher), io.LimitReader(binResp.Body, maxBinaryBytes))
	closeErr := outFile.Close()
	_ = binResp.Body.Close()

	if copyErr != nil || closeErr != nil || written == 0 {
		_ = os.Remove(tempPath)
		errDetail := copyErr
		if errDetail == nil {
			errDetail = closeErr
		}
		if errDetail == nil {
			errDetail = errors.New("空响应内容")
		}
		msgs = append(msgs, config.Message{Level: "error", Text: fmt.Sprintf("[错误] 下载 yt-dlp 写入失败: %v", errDetail)})
		return ToolResult{Messages: msgs}
	}

	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actualSHA, expectedSHA) {
		_ = os.Remove(tempPath)
		msgs = append(msgs, config.Message{
			Level: "error",
			Text:  fmt.Sprintf("[错误] yt-dlp SHA-256 校验失败（期望 %s，实际 %s）", expectedSHA[:12], actualSHA[:12]),
		})
		return ToolResult{Messages: msgs}
	}

	if err := replaceExecutable(tempPath, destPath); err != nil {
		_ = os.Remove(tempPath)
		msgs = append(msgs, config.Message{Level: "error", Text: fmt.Sprintf("[错误] 安装 yt-dlp 失败: %v", err)})
		return ToolResult{Messages: msgs}
	}

	action := "已自动准备就绪"
	if forceUpdate {
		action = "已更新至最新版本"
	}
	msgs = append(msgs, config.Message{Level: "ok", Text: fmt.Sprintf("[OK] yt-dlp %s -> %s", action, destPath)})
	return ToolResult{Path: destPath, Messages: msgs}
}

// BootstrapFFmpeg downloads, SHA-256 verifies, and gunzips the static ffmpeg binary
// into BinDir. When forceUpdate is false, failures emit "warn" messages so callers
// can degrade gracefully without aborting video downloads.
func BootstrapFFmpeg(opts Options, forceUpdate bool) ToolResult {
	failLevel := "warn"
	failPrefix := "[警告]"
	failSuffix := "，将跳过音频提取与容器修复"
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

// UpdateAll installs or updates both yt-dlp and ffmpeg in BinDir (used by --update-deps).
func UpdateAll(opts Options) UpdateResult {
	var msgs []config.Message
	ytRes := BootstrapYtDlp(opts, true)
	msgs = append(msgs, ytRes.Messages...)

	ffRes := BootstrapFFmpeg(opts, true)
	msgs = append(msgs, ffRes.Messages...)

	return UpdateResult{
		Success:    ytRes.Path != "" && ffRes.Path != "",
		YtDlpPath:  ytRes.Path,
		FFmpegPath: ffRes.Path,
		Messages:   msgs,
	}
}
