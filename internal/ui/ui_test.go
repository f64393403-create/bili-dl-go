package ui_test

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/f64393403-create/bili-dl-go/internal/ui"
)

func setupUI(t *testing.T) *bytes.Buffer {
	t.Helper()
	origStderr := ui.Stderr
	origStdin := ui.Stdin
	origGOOS := ui.GOOS
	origIsTTY := ui.IsStderrTTY
	origWinVT := ui.EnableWinVT

	var buf bytes.Buffer
	ui.Stderr = &buf
	ui.ResetState()

	t.Cleanup(func() {
		ui.Stderr = origStderr
		ui.Stdin = origStdin
		ui.GOOS = origGOOS
		ui.IsStderrTTY = origIsTTY
		ui.EnableWinVT = origWinVT
		ui.ResetState()
	})
	return &buf
}

func TestInitDisabledWhenNotTTY(t *testing.T) {
	setupUI(t)
	ui.IsStderrTTY = func() bool { return false }
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	if ui.Enabled() {
		t.Fatal("expected color disabled when stderr is not a TTY")
	}
}

func TestInitEnabledOnPOSIXTTY(t *testing.T) {
	setupUI(t)
	ui.GOOS = "linux"
	ui.IsStderrTTY = func() bool { return true }
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	if !ui.Enabled() {
		t.Fatal("expected color enabled on POSIX TTY")
	}
}

func TestInitDisabledByNoColorEnv(t *testing.T) {
	setupUI(t)
	ui.GOOS = "linux"
	ui.IsStderrTTY = func() bool { return true }
	t.Setenv("NO_COLOR", "1")
	if ui.Enabled() {
		t.Fatal("expected NO_COLOR=1 to disable color")
	}
}

func TestInitDisabledByTermDumb(t *testing.T) {
	setupUI(t)
	ui.GOOS = "linux"
	ui.IsStderrTTY = func() bool { return true }
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "dumb")
	if ui.Enabled() {
		t.Fatal("expected TERM=dumb to disable color")
	}
}

func TestDisableColorWinsOverTTY(t *testing.T) {
	setupUI(t)
	ui.GOOS = "linux"
	ui.IsStderrTTY = func() bool { return true }
	t.Setenv("NO_COLOR", "")
	ui.DisableColor()
	if ui.Enabled() {
		t.Fatal("expected DisableColor to keep color off")
	}
	if got := ui.Colorize("hello", "red"); got != "hello" {
		t.Fatalf("got %q, want plain text", got)
	}
}

func TestColorizeAllColorsWhenEnabled(t *testing.T) {
	setupUI(t)
	ui.GOOS = "linux"
	ui.IsStderrTTY = func() bool { return true }
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm")

	cases := map[string]string{
		"red":    "\x1b[31m",
		"green":  "\x1b[32m",
		"yellow": "\x1b[33m",
		"cyan":   "\x1b[36m",
	}
	for name, seq := range cases {
		got := ui.Colorize("msg", name)
		if !strings.Contains(got, seq) || !strings.Contains(got, "\x1b[0m") {
			t.Fatalf("color %s missing ANSI sequence: %q", name, got)
		}
	}
	if got := ui.Colorize("msg", "unknown"); got != "msg" {
		t.Fatalf("unknown color should passthrough, got %q", got)
	}
}

func TestOutputFunctionsWriteToStderr(t *testing.T) {
	buf := setupUI(t)
	ui.IsStderrTTY = func() bool { return false }

	ui.Info("info-msg")
	ui.Ok("ok-msg")
	ui.Warn("warn-msg")
	ui.Error("err-msg")

	out := buf.String()
	for _, want := range []string{"info-msg", "ok-msg", "warn-msg", "err-msg"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in stderr %q", want, out)
		}
	}
}

func TestPromptWritesToStderrAndReadsStdin(t *testing.T) {
	buf := setupUI(t)
	ui.Stdin = strings.NewReader("first line\r\nsecond line")

	line1, err := ui.Prompt("> ")
	if err != nil || line1 != "first line" {
		t.Fatalf("line1=%q, err=%v", line1, err)
	}
	line2, err := ui.Prompt("> ")
	if err != nil || line2 != "second line" {
		t.Fatalf("line2=%q, err=%v", line2, err)
	}
	_, err = ui.Prompt("> ")
	if err != io.EOF {
		t.Fatalf("expected io.EOF, got %v", err)
	}
	if !strings.Contains(buf.String(), "> ") {
		t.Fatalf("expected prompt written to stderr, got %q", buf.String())
	}
}

func TestModeLabel(t *testing.T) {
	if !strings.Contains(ui.ModeLabel("all"), "视频") {
		t.Fatalf("unexpected label for all: %q", ui.ModeLabel("all"))
	}
	if !strings.Contains(ui.ModeLabel("a"), "音频") {
		t.Fatalf("unexpected label for a: %q", ui.ModeLabel("a"))
	}
	if got := ui.ModeLabel("bogus"); got != "bogus" {
		t.Fatalf("expected fallback 'bogus', got %q", got)
	}
}

func TestWindowsVTBranches(t *testing.T) {
	setupUI(t)
	ui.GOOS = "windows"
	ui.IsStderrTTY = func() bool { return true }
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "")

	ui.EnableWinVT = func() bool { return true }
	if !ui.Enabled() {
		t.Fatal("expected Windows VT success to enable color")
	}

	ui.ResetState()
	ui.GOOS = "windows"
	ui.IsStderrTTY = func() bool { return true }
	ui.EnableWinVT = func() bool { return false }
	if ui.Enabled() {
		t.Fatal("expected Windows VT failure to leave color disabled")
	}
}

func TestDefaultIsStderrTTYOnNonFileAndTempFile(t *testing.T) {
	origStderr := ui.Stderr
	t.Cleanup(func() {
		ui.Stderr = origStderr
		ui.ResetState()
	})
	// bytes.Buffer is not *os.File -> false
	ui.Stderr = &bytes.Buffer{}
	if ui.IsStderrTTY() {
		t.Fatal("expected non-file writer to not be TTY")
	}
	// Regular temp file is *os.File without ModeCharDevice -> false
	f, err := os.CreateTemp(t.TempDir(), "stderr-*.log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ui.Stderr = f
	if ui.IsStderrTTY() {
		t.Fatal("expected regular file to not be TTY")
	}
}
