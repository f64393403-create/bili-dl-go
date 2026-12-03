// Package paths implements cross-platform directory resolution for bili-dl.
//
// Uses only the Go standard library + XDG conventions so the same code runs on
// Windows, macOS, and Linux without platform-specific C/Win32 bindings.
package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/f64393403-create/bili-dl-go/internal/config"
)

// Hooks overridden in unit tests to exercise all platform branches on any OS.
var (
	GOOS    = runtime.GOOS
	HomeDir = defaultHomeDir
	MkdirFn = os.MkdirAll
)

func defaultHomeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

// ExpandUser expands a leading "~" or "~/..." (or "~\...") to HomeDir().
func ExpandUser(p string) string {
	if p == "~" {
		return HomeDir()
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return filepath.Join(HomeDir(), p[2:])
	}
	return p
}

func xdg(envVar, fallback string) string {
	if val := os.Getenv(envVar); val != "" {
		return ExpandUser(val)
	}
	return fallback
}

// ConfigDir returns the per-user configuration/state directory:
//   - Windows : %APPDATA%\bili-dl (roaming, survives reinstalls)
//   - macOS   : ~/Library/Application Support/bili-dl
//   - Linux   : $XDG_CONFIG_HOME/bili-dl (fallback ~/.config/bili-dl)
func ConfigDir() string {
	switch GOOS {
	case "windows":
		base := os.Getenv("APPDATA")
		if base == "" {
			base = HomeDir()
		}
		return filepath.Join(base, config.AppName)
	case "darwin":
		return filepath.Join(HomeDir(), "Library", "Application Support", config.AppName)
	default:
		return filepath.Join(xdg("XDG_CONFIG_HOME", filepath.Join(HomeDir(), ".config")), config.AppName)
	}
}

// DefaultVideoDir returns the default directory for downloaded videos:
//   - Windows : ~/Videos/bilibili_videos
//   - macOS   : ~/Movies/bilibili_videos
//   - Linux   : $XDG_DOWNLOAD_DIR/bilibili_videos (fallback ~/Downloads/bilibili_videos)
func DefaultVideoDir() string {
	switch GOOS {
	case "darwin":
		return filepath.Join(HomeDir(), "Movies", "bilibili_videos")
	case "windows":
		return filepath.Join(HomeDir(), "Videos", "bilibili_videos")
	default:
		return filepath.Join(xdg("XDG_DOWNLOAD_DIR", filepath.Join(HomeDir(), "Downloads")), "bilibili_videos")
	}
}

// DefaultAudioDir returns the default directory for downloaded/extracted audio (m4a):
//   - Windows : ~/Music/bilibili_audio
//   - macOS   : ~/Music/bilibili_audio
//   - Linux   : $XDG_DOWNLOAD_DIR/bilibili_audio (fallback ~/Downloads/bilibili_audio)
func DefaultAudioDir() string {
	switch GOOS {
	case "darwin", "windows":
		return filepath.Join(HomeDir(), "Music", "bilibili_audio")
	default:
		return filepath.Join(xdg("XDG_DOWNLOAD_DIR", filepath.Join(HomeDir(), "Downloads")), "bilibili_audio")
	}
}

// EnsureDir creates path and any necessary parents, returning path.
func EnsureDir(path string) (string, error) {
	if err := MkdirFn(path, 0o755); err != nil {
		return "", err
	}
	return path, nil
}

// ConfigFilePath returns the default user configuration file path (ConfigDir/config.toml).
func ConfigFilePath() string {
	return filepath.Join(ConfigDir(), config.ConfigFilename)
}

// BinDir returns the per-user directory for auto-downloaded managed binaries (yt-dlp, ffmpeg):
//   - Windows : %LOCALAPPDATA%\bili-dl\bin (fallback ConfigDir\bin)
//   - macOS   : ~/Library/Application Support/bili-dl/bin
//   - Linux   : $XDG_DATA_HOME/bili-dl/bin (fallback ~/.local/share/bili-dl/bin)
func BinDir() string {
	switch GOOS {
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			return filepath.Join(ConfigDir(), "bin")
		}
		return filepath.Join(base, config.AppName, "bin")
	case "darwin":
		return filepath.Join(ConfigDir(), "bin")
	default:
		return filepath.Join(xdg("XDG_DATA_HOME", filepath.Join(HomeDir(), ".local", "share")), config.AppName, "bin")
	}
}
