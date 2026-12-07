// Package ui provides minimal cross-platform colored terminal output.
//
// Zero external dependencies. On Windows 10+ we enable
// ENABLE_VIRTUAL_TERMINAL_PROCESSING on STD_ERROR_HANDLE so ANSI escape codes
// work in conhost / Windows Terminal; POSIX terminals already support ANSI.
// Falls back to plain text when:
//   - stderr is not a TTY (piped/redirected)
//   - NO_COLOR env var is set and non-empty (no-color.org standard)
//   - TERM is "dumb"
//   - --no-color was passed (via DisableColor)
//
// All output goes to stderr — terminal messages are never the primary output
// (files on disk are). This keeps `bili-dl URL | grep` clean (clig.dev).
package ui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/f64393403-create/bili-dl-go/internal/config"
)

const ansiReset = "\x1b[0m"

var ansiColors = map[string]string{
	"red":    "\x1b[31m",
	"green":  "\x1b[32m",
	"yellow": "\x1b[33m",
	"cyan":   "\x1b[36m",
}

// Injectable streams and platform hooks (overridable in unit tests).
var (
	Stderr      io.Writer = os.Stderr
	Stdin       io.Reader = os.Stdin
	GOOS                  = runtime.GOOS
	IsStderrTTY           = defaultIsStderrTTY
	EnableWinVT           = enableWindowsVT
)

var (
	enabled      bool
	initialized  bool
	userDisabled bool

	cachedStdin io.Reader
	stdinReader *bufio.Reader
)

func defaultIsStderrTTY() bool {
	f, ok := Stderr.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// ResetState resets color initialization state (used by unit tests).
func ResetState() {
	enabled = false
	initialized = false
	userDisabled = false
	cachedStdin = nil
	stdinReader = nil
}

// DisableColor explicitly disables colored output (e.g. via --no-color).
func DisableColor() {
	userDisabled = true
	enabled = false
	initialized = true
}

// Enabled reports whether ANSI color is currently enabled (initializes if needed).
func Enabled() bool {
	initColor()
	return enabled
}

func initColor() {
	if initialized {
		return
	}
	initialized = true
	if userDisabled {
		return
	}
	if os.Getenv("NO_COLOR") != "" {
		return
	}
	if os.Getenv("TERM") == "dumb" {
		return
	}
	if !IsStderrTTY() {
		return
	}
	if GOOS == "windows" {
		enabled = EnableWinVT()
	} else {
		enabled = true
	}
}

// Colorize wraps text in the given ANSI color when color is enabled.
func Colorize(text, color string) string {
	initColor()
	if !enabled {
		return text
	}
	code, ok := ansiColors[color]
	if !ok {
		return text
	}
	return code + text + ansiReset
}

// Info writes a plain message line to stderr.
func Info(text string) {
	fmt.Fprintln(Stderr, text)
}

// Ok writes a green message line to stderr.
func Ok(text string) {
	fmt.Fprintln(Stderr, Colorize(text, "green"))
}

// Warn writes a yellow message line to stderr.
func Warn(text string) {
	fmt.Fprintln(Stderr, Colorize(text, "yellow"))
}

// Error writes a red message line to stderr.
func Error(text string) {
	fmt.Fprintln(Stderr, Colorize(text, "red"))
}

// StatusLine renders an in-place single-line status/progress bar on stderr when
// connected to an interactive TTY. No-op when stderr is not a TTY.
func StatusLine(text string) {
	if !IsStderrTTY() {
		return
	}
	_, _ = fmt.Fprintf(Stderr, "\r\x1b[K%s", Colorize(text, "cyan"))
}

// ClearStatusLine erases any active in-place TTY status line on stderr.
func ClearStatusLine() {
	if !IsStderrTTY() {
		return
	}
	_, _ = io.WriteString(Stderr, "\r\x1b[K")
}

// Prompt writes the prompt text to stderr and reads one line from Stdin.
// Returns io.EOF if Stdin reaches EOF before any bytes are read.
func Prompt(text string) (string, error) {
	_, _ = io.WriteString(Stderr, text)
	if f, ok := Stderr.(*os.File); ok {
		_ = f.Sync()
	}
	if cachedStdin != Stdin || stdinReader == nil {
		cachedStdin = Stdin
		stdinReader = bufio.NewReader(Stdin)
	}
	line, err := stdinReader.ReadString('\n')
	if err != nil {
		if err == io.EOF && len(line) > 0 {
			return strings.TrimRight(line, "\r\n"), nil
		}
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// ModeLabel returns the localized mode label for prompts, falling back to mode.
func ModeLabel(mode string) string {
	if lbl, ok := config.ModeLabels[mode]; ok {
		return lbl
	}
	return mode
}
