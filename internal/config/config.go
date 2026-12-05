// Package config holds project-wide constants and shared value types.
// It is a leaf package with zero internal dependencies and no mutable runtime state.
package config

import "time"

const (
	// Version is the application semantic version.
	Version = "0.2.9"

	// AppName is used for per-user config directory naming and CLI prog name.
	AppName = "bili-dl"

	// Bilibili endpoints.
	NavAPI  = "https://api.bilibili.com/x/web-interface/nav"
	Referer = "https://www.bilibili.com"

	// UserAgent is sent for the nav validity probe. Bilibili returns HTTP 412 to
	// default non-browser HTTP client User-Agents — must masquerade as a browser.
	// Used only by the cookie validity check; yt-dlp sends its own UA when downloading.
	UserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36"

	// BiliCookieFilename is the extracted cookie output (only Bilibili-domain entries).
	BiliCookieFilename = "cookies_bilibili.txt"

	// ConfigFilename is the user TOML configuration file name inside ConfigDir.
	ConfigFilename = "config.toml"

	// yt-dlp format selectors:
	//   all / v : "b/bv+ba/b"     — best progressive OR best DASH video+audio
	//   a       : "ba[ext=m4a]/ba" — prefer m4a audio stream
	FmtAV    = "b/bv+ba/b"
	FmtAudio = "ba[ext=m4a]/ba"

	// Transfer & batch concurrency tuning parameters.
	ConcurrentFragments  = 4
	HTTPBufferSize       = "64K"
	HTTPChunkSize        = "10M"
	Aria2cDownloaderArgs = "aria2c:-x 8 -s 8 -k 1M --file-allocation=none --summary-interval=1"
	DefaultJobs          = 1
	MaxJobs              = 4

	// NavTimeout is the HTTP timeout for the nav validity probe.
	NavTimeout = 5 * time.Second

	// CookieReuseTTL is how long a verified Cookie status is reused before re-probing
	// when the underlying cookies_bilibili.txt file has not changed on disk.
	CookieReuseTTL = 5 * time.Minute

	// RepairMinSizeRatio is the minimum ratio of (new size / original size) for
	// a remuxed audio file to be considered valid (guards against truncated output).
	RepairMinSizeRatio = 0.5

	// Managed external binary bootstrap endpoints & timeouts.
	YtDlpReleaseBaseURL  = "https://github.com/yt-dlp/yt-dlp/releases/latest/download"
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
