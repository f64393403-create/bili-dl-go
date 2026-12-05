// Package settings loads user configuration from TOML files.
//
// Single responsibility: read a config.toml file and return a Settings value.
// Pure logic — never calls ui functions directly.
//
// Config file schema (all fields optional):
//
//	mode = "all"          # "all" | "v" | "a"
//	proxy = "http://..."
//	insecure = false
//	video_dir = "/path"
//	audio_dir = "/path"
//	cookie_dir = "/path"
//
// CLI flags always override config file values — config provides defaults,
// flags provide per-invocation overrides.
package settings

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/paths"
)

// Settings holds parsed user configuration. Pointer fields are nil when unset
// in the file, allowing callers to distinguish unset (nil) from explicit empty
// string (e.g. proxy = "" to disable environment proxies).
type Settings struct {
	Mode      *string
	Proxy     *string
	Insecure  *bool
	Jobs      *int
	VideoDir  *string
	AudioDir  *string
	CookieDir *string
}

// Load reads and parses a TOML configuration file.
//
// Returns an empty Settings (all fields nil) if path does not exist or is empty.
// Returns a *DecodeError on malformed TOML so the caller can decide how to report it.
//
// "insecure" is strictly type-checked: a non-bool value (e.g. "yes" or 1) is
// coerced to nil so downstream logic cannot accidentally treat a truthy string/int
// as true.
func Load(path string) (Settings, error) {
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Settings{}, nil
		}
		return Settings{}, err
	}
	if len(rawBytes) == 0 {
		return Settings{}, nil
	}

	data, err := ParseTOML(string(rawBytes))
	if err != nil {
		return Settings{}, err
	}

	var s Settings
	if v, ok := data["mode"].(string); ok {
		s.Mode = &v
	}
	if v, ok := data["proxy"].(string); ok {
		// Preserves "" when explicitly set (blocks HTTPS_PROXY/HTTP_PROXY fallback).
		s.Proxy = &v
	}
	if v, ok := data["insecure"].(bool); ok {
		s.Insecure = &v
	}
	if v, ok := data["jobs"].(int64); ok && v >= 1 {
		j := config.ClampJobs(int(v))
		s.Jobs = &j
	}
	if v, ok := data["video_dir"].(string); ok && v != "" {
		exp := paths.ExpandUser(v)
		s.VideoDir = &exp
	}
	if v, ok := data["audio_dir"].(string); ok && v != "" {
		exp := paths.ExpandUser(v)
		s.AudioDir = &exp
	}
	if v, ok := data["cookie_dir"].(string); ok && v != "" {
		exp := paths.ExpandUser(v)
		s.CookieDir = &exp
	}
	return s, nil
}

// Save writes Settings as a clean TOML configuration file at path (creating parent
// directories if needed). Nil pointer fields are omitted so unset options continue
// falling back to environment variables or defaults.
func Save(path string, s Settings) error {
	var b strings.Builder
	b.WriteString("# bili-dl configuration file\n")
	if s.Mode != nil && *s.Mode != "" {
		fmt.Fprintf(&b, "mode = %s\n", strconv.Quote(*s.Mode))
	}
	if s.Proxy != nil {
		fmt.Fprintf(&b, "proxy = %s\n", strconv.Quote(*s.Proxy))
	}
	if s.Insecure != nil {
		fmt.Fprintf(&b, "insecure = %t\n", *s.Insecure)
	}
	if s.Jobs != nil && *s.Jobs >= 1 {
		fmt.Fprintf(&b, "jobs = %d\n", config.ClampJobs(*s.Jobs))
	}
	if s.VideoDir != nil && *s.VideoDir != "" {
		fmt.Fprintf(&b, "video_dir = %s\n", strconv.Quote(*s.VideoDir))
	}
	if s.AudioDir != nil && *s.AudioDir != "" {
		fmt.Fprintf(&b, "audio_dir = %s\n", strconv.Quote(*s.AudioDir))
	}
	if s.CookieDir != nil && *s.CookieDir != "" {
		fmt.Fprintf(&b, "cookie_dir = %s\n", strconv.Quote(*s.CookieDir))
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}
