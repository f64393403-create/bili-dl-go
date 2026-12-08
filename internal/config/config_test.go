package config_test

import (
	"runtime/debug"
	"strings"
	"testing"
	"unicode"

	"github.com/f64393403-create/bili-dl-go/internal/config"
)

func TestVersionSemverAndEffectiveVersion(t *testing.T) {
	parts := strings.Split(config.Version, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3 semver parts, got %q", config.Version)
	}
	for _, p := range parts {
		if p == "" {
			t.Fatalf("empty semver segment in %q", config.Version)
		}
		for _, r := range p {
			if !unicode.IsDigit(r) {
				t.Fatalf("non-digit in semver %q", config.Version)
			}
		}
	}

	origRead := config.ReadBuildInfoFn
	origVer := config.Version
	t.Cleanup(func() {
		config.ReadBuildInfoFn = origRead
		config.Version = origVer
	})

	// 1. Devel and Go 1.24 VCS pseudo-versions fall back to config.Version
	for _, develVer := range []string{
		"(devel)",
		"v0.0.0-20261208072614-de2bb7a755b9+dirty",
		"v0.3.1-0.20261208072614-de2bb7a755b9",
		"v0.3.0+dirty",
	} {
		mv := develVer
		config.ReadBuildInfoFn = func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Main: debug.Module{Version: mv}}, true
		}
		if got := config.EffectiveVersion(); got != origVer {
			t.Fatalf("EffectiveVersion() for %q = %q, want %q", mv, got, origVer)
		}
	}

	// 2. Clean module-installed release build (go install ...@v0.3.2) uses Main.Version
	config.ReadBuildInfoFn = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{Main: debug.Module{Version: "v0.3.2"}}, true
	}
	if got := config.EffectiveVersion(); got != "0.3.2" {
		t.Fatalf("EffectiveVersion() module = %q, want 0.3.2", got)
	}

	// 3. Explicit -ldflags "-X .../config.Version=..." override always wins
	config.Version = "v0.4.0"
	if got := config.EffectiveVersion(); got != "0.4.0" {
		t.Fatalf("EffectiveVersion() ldflags override = %q, want 0.4.0", got)
	}

	// 4. Unavailable build info falls back cleanly
	config.Version = origVer
	config.ReadBuildInfoFn = func() (*debug.BuildInfo, bool) {
		return nil, false
	}
	if got := config.EffectiveVersion(); got != origVer {
		t.Fatalf("EffectiveVersion() no-info = %q, want %q", got, origVer)
	}
}

func TestIsValidMode(t *testing.T) {
	for _, m := range []string{"all", "v", "a"} {
		if !config.IsValidMode(m) {
			t.Errorf("expected %q to be valid", m)
		}
	}
	if config.IsValidMode("bogus") {
		t.Errorf("expected bogus mode to be invalid")
	}
}

func TestClampJobs(t *testing.T) {
	if got := config.ClampJobs(0); got != config.DefaultJobs {
		t.Fatalf("ClampJobs(0) = %d, want %d", got, config.DefaultJobs)
	}
	if got := config.ClampJobs(-3); got != config.DefaultJobs {
		t.Fatalf("ClampJobs(-3) = %d, want %d", got, config.DefaultJobs)
	}
	if got := config.ClampJobs(2); got != 2 {
		t.Fatalf("ClampJobs(2) = %d, want 2", got)
	}
	if got := config.ClampJobs(99); got != config.MaxJobs {
		t.Fatalf("ClampJobs(99) = %d, want %d", got, config.MaxJobs)
	}
}
