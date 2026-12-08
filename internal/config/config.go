// Package config holds project-wide constants and shared value types.
// It is a leaf package with zero internal dependencies and no mutable runtime state.
package config

import (
	"runtime/debug"
	"strings"
	"time"
)

const defaultVersion = "0.3.0"

// Version is the semantic version of bili-dl. It may be overridden at link time via:
//
//	-ldflags="-X github.com/f64393403-create/bili-dl-go/internal/config.Version=x.y.z"
var Version = defaultVersion

// ReadBuildInfoFn is the build-info reader used by EffectiveVersion (overridable in tests).
var ReadBuildInfoFn = debug.ReadBuildInfo

func isCleanModuleReleaseVersion(v string) bool {
	if !strings.HasPrefix(v, "v") || strings.HasPrefix(v, "v0.0.0-") || strings.Contains(v, "+dirty") {
		return false
	}
	// Exclude Go VCS pseudo-versions such as v0.3.1-0.20261208072614-de2bb7a755b9.
	if idx := strings.Index(v, "-0.20"); idx != -1 {
		return false
	}
	return len(v) > 1
}

// EffectiveVersion returns the active semantic version without a leading "v".
// Explicit link-time overrides (-ldflags "-X ...") always take precedence;
// otherwise clean module release versions from `go install ...@vX.Y.Z` are used,
// falling back to Version for local/untagged VCS builds.
func EffectiveVersion() string {
	base := strings.TrimPrefix(strings.TrimSpace(Version), "v")
	if Version != defaultVersion && base != "" {
		return base
	}
	if bi, ok := ReadBuildInfoFn(); ok && bi != nil {
		mv := strings.TrimSpace(bi.Main.Version)
		if isCleanModuleReleaseVersion(mv) {
			return strings.TrimPrefix(mv, "v")
		}
	}
	return base
}

const (
	// AppName is used for per-user config directory naming and CLI prog name.
	AppName = "bili-dl"

	// Bilibili endpoints.
	NavAPI  = "https://api.bilibili.com/x/web-interface/nav"
	Referer = "https://www.bilibili.com"

	// UserAgent is sent for Bilibili API and CDN requests. Bilibili returns
	// HTTP 412 to non-browser User-Agents.
	UserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36"

	// BiliCookieFilename is the extracted cookie output (only Bilibili-domain entries).
	BiliCookieFilename = "cookies_bilibili.txt"

	// ConfigFilename is the user TOML configuration file name inside ConfigDir.
	ConfigFilename = "config.toml"

	// Batch concurrency bounds.
	DefaultJobs = 1
	MaxJobs     = 4

	// NavTimeout is the HTTP timeout for the nav validity probe.
	NavTimeout = 5 * time.Second

	// CookieReuseTTL is how long a verified Cookie status is reused before re-probing
	// when the underlying cookies_bilibili.txt file has not changed on disk.
	CookieReuseTTL = 5 * time.Minute

	// RepairMinSizeRatio is the minimum ratio of (new size / original size) for
	// a remuxed audio file to be considered valid (guards against truncated output).
	RepairMinSizeRatio = 0.5

	// Managed static ffmpeg bootstrap endpoint & timeout.
	FFmpegReleaseTag     = "b6.1.1"
	FFmpegReleaseBaseURL = "https://github.com/eugeneware/ffmpeg-static/releases/download/" + FFmpegReleaseTag
	BootstrapTimeout     = 10 * time.Minute
)

// ModeLabels maps valid download modes to short localized labels for CLI/REPL prompts.
var ModeLabels = map[string]string{
	"all": "all 视频+音频",
	"v":   "v   仅视频",
	"a":   "a   仅音频",
}

// ValidModes lists all supported download mode identifiers.
var ValidModes = []string{"all", "v", "a"}

// IsValidMode reports whether mode is one of ("all", "v", "a").
func IsValidMode(mode string) bool {
	for _, m := range ValidModes {
		if m == mode {
			return true
		}
	}
	return false
}

// ClampJobs constrains a batch worker count to [1, MaxJobs].
func ClampJobs(jobs int) int {
	if jobs < 1 {
		return DefaultJobs
	}
	if jobs > MaxJobs {
		return MaxJobs
	}
	return jobs
}

// Message is a structured (level, text) pair returned by logic packages so they
// remain decoupled from terminal I/O. Valid levels are "info", "ok", "warn", "error".
type Message struct {
	Level string
	Text  string
}
