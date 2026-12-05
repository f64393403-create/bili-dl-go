package settings_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/f64393403-create/bili-dl-go/internal/settings"
)

func TestLoadMissingFile(t *testing.T) {
	s, err := settings.Load(filepath.Join(t.TempDir(), "nope.toml"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s != (settings.Settings{}) {
		t.Fatalf("expected empty Settings, got %+v", s)
	}
}

func TestLoadComplete(t *testing.T) {
	f := filepath.Join(t.TempDir(), "config.toml")
	content := `mode = "a"
proxy = "http://127.0.0.1:7890"
insecure = true
video_dir = "/tmp/v"
audio_dir = "/tmp/a"
cookie_dir = "/tmp/c"
`
	if err := os.WriteFile(f, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := settings.Load(f)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s.Mode == nil || *s.Mode != "a" {
		t.Fatalf("mode = %v", s.Mode)
	}
	if s.Proxy == nil || *s.Proxy != "http://127.0.0.1:7890" {
		t.Fatalf("proxy = %v", s.Proxy)
	}
	if s.Insecure == nil || *s.Insecure != true {
		t.Fatalf("insecure = %v", s.Insecure)
	}
	if s.VideoDir == nil || *s.VideoDir != "/tmp/v" {
		t.Fatalf("video_dir = %v", s.VideoDir)
	}
	if s.AudioDir == nil || *s.AudioDir != "/tmp/a" {
		t.Fatalf("audio_dir = %v", s.AudioDir)
	}
	if s.CookieDir == nil || *s.CookieDir != "/tmp/c" {
		t.Fatalf("cookie_dir = %v", s.CookieDir)
	}
}

func TestLoadPartial(t *testing.T) {
	f := filepath.Join(t.TempDir(), "config.toml")
	_ = os.WriteFile(f, []byte("mode = \"v\"\n"), 0o644)
	s, err := settings.Load(f)
	if err != nil {
		t.Fatal(err)
	}
	if s.Mode == nil || *s.Mode != "v" {
		t.Fatalf("mode = %v", s.Mode)
	}
	if s.Proxy != nil || s.Insecure != nil || s.VideoDir != nil {
		t.Fatalf("expected unset fields to remain nil, got %+v", s)
	}
}

func TestLoadEmptyProxyPreserved(t *testing.T) {
	f := filepath.Join(t.TempDir(), "config.toml")
	_ = os.WriteFile(f, []byte("proxy = \"\"\n"), 0o644)
	s, err := settings.Load(f)
	if err != nil {
		t.Fatal(err)
	}
	if s.Proxy == nil || *s.Proxy != "" {
		t.Fatalf("expected non-nil empty proxy string, got %v", s.Proxy)
	}
}

func TestLoadEmptyFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "config.toml")
	_ = os.WriteFile(f, []byte(""), 0o644)
	s, err := settings.Load(f)
	if err != nil {
		t.Fatal(err)
	}
	if s != (settings.Settings{}) {
		t.Fatalf("expected empty Settings, got %+v", s)
	}
}

func TestLoadMalformedRaises(t *testing.T) {
	cases := []string{
		"mode = \n",
		"[unclosed\n",
		"mode = \"unterminated\n",
		"mode = 'unterminated\n",
		"mode = bogus_ident\n",
		"no_equals_here\n",
		"mode = \"a\"\nmode = \"v\"\n",
		"arr = [1, 2\n",
		"bad = \"\\q\"\n",
	}
	for _, tc := range cases {
		f := filepath.Join(t.TempDir(), "config.toml")
		_ = os.WriteFile(f, []byte(tc), 0o644)
		_, err := settings.Load(f)
		var decErr *settings.DecodeError
		if !errors.As(err, &decErr) {
			t.Fatalf("input %q: expected *DecodeError, got %v", tc, err)
		}
		if decErr.Error() == "" {
			t.Fatal("empty DecodeError string")
		}
	}
}

func TestLoadInsecureNonBoolCoercedToNil(t *testing.T) {
	for _, content := range []string{`insecure = "yes"` + "\n", "insecure = 1\n"} {
		f := filepath.Join(t.TempDir(), "config.toml")
		_ = os.WriteFile(f, []byte(content), 0o644)
		s, err := settings.Load(f)
		if err != nil {
			t.Fatal(err)
		}
		if s.Insecure != nil {
			t.Fatalf("content %q: expected Insecure == nil, got %v", content, *s.Insecure)
		}
	}
}

func TestParseTOMLFeatures(t *testing.T) {
	doc := "\xef\xbb\xbf" + `
# full-line comment
mode = 'a' # inline comment
proxy = "http://localhost:7890\u002Fpath"
multiline = """
hello \
world\n"""
raw_multi = '''
C:\Users\alice\Videos'''
arr = [1, 2.5, false]

[extra.section]
ignored = "nested"

[[items]]
name = "x"
`
	m, err := settings.ParseTOML(doc)
	if err != nil {
		t.Fatalf("ParseTOML error: %v", err)
	}
	if m["mode"] != "a" {
		t.Fatalf("mode = %v", m["mode"])
	}
	if m["proxy"] != "http://localhost:7890/path" {
		t.Fatalf("proxy = %v", m["proxy"])
	}
	if m["multiline"] != "hello world\n" {
		t.Fatalf("multiline = %q", m["multiline"])
	}
	if m["raw_multi"] != `C:\Users\alice\Videos` {
		t.Fatalf("raw_multi = %q", m["raw_multi"])
	}
	if m["extra.section.ignored"] != "nested" {
		t.Fatalf("section key missing: %v", m)
	}
}

func TestSaveAndLoadRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "sub", "config.toml")
	mode := "a"
	proxy := ""
	insecure := true
	jobs := 99 // clamped to config.MaxJobs on save & load
	vDir := `C:\Users\alice\Videos\bilibili`
	aDir := "/tmp/audio"
	cDir := "/tmp/cookies"

	in := settings.Settings{
		Mode:      &mode,
		Proxy:     &proxy,
		Insecure:  &insecure,
		Jobs:      &jobs,
		VideoDir:  &vDir,
		AudioDir:  &aDir,
		CookieDir: &cDir,
	}
	if err := settings.Save(cfgPath, in); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	out, err := settings.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load after Save failed: %v", err)
	}
	if out.Mode == nil || *out.Mode != "a" || out.Proxy == nil || *out.Proxy != "" || out.Insecure == nil || !*out.Insecure {
		t.Fatalf("scalar round-trip mismatch: %+v", out)
	}
	if out.Jobs == nil || *out.Jobs != 4 {
		t.Fatalf("expected clamped jobs=4, got %v", out.Jobs)
	}
	if out.VideoDir == nil || *out.VideoDir != vDir || out.AudioDir == nil || *out.AudioDir != aDir || out.CookieDir == nil || *out.CookieDir != cDir {
		t.Fatalf("dir round-trip mismatch: %+v", out)
	}
}
