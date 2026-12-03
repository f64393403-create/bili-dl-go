package config_test

import (
	"strings"
	"testing"
	"unicode"

	"github.com/f64393403-create/bili-dl-go/internal/config"
)

func TestVersionSemver(t *testing.T) {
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
