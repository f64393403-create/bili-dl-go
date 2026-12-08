# Contributing to bili-dl (Go Edition)

Thank you for your interest in contributing to `bili-dl`! To keep the project
fast, portable, auditable, and easy to install across Linux, macOS, and Windows,
please review the core design invariants below before submitting changes.

## Core Design Invariants

1. **Zero External Go Dependencies (`go.mod`):**
   - `bili-dl` is built exclusively on the Go 1.22+ standard library with
     `CGO_ENABLED=0`. Do not add third-party `require` entries to `go.mod`.
2. **Strict One-Way Package DAG:**
   - `internal/config` is a pure leaf package.
   - Domain packages (`paths`, `settings`, `cookiesource`, `cookiestore`,
     `toolchain`, `ffmpeg`, `downloader`) must remain pure logic: never import
     `internal/ui` or `internal/webui`, and return structured `*Result` structs
     with `[]config.Message`.
   - `internal/ui` is imported **only** by `internal/cli` (all diagnostics go to
     `stderr` per [clig.dev](https://clig.dev)).
3. **Cookie Privacy & Secret Hygiene:**
   - Never log, print, or commit raw `SESSDATA`, `bili_jct`, or real user cookie
     files (`cookie.txt`, `cookies_bilibili.txt`).
   - Multi-site cookie imports must discard non-Bilibili entries in memory and
     write `cookies_bilibili.txt` with `0600` permissions.
4. **Cross-Platform & Consoleless Windows GUI Compatibility:**
   - Platform-specific syscalls (such as Win32 VT processing or COM
     `IFileOpenDialog` in `internal/webui/picker_windows.go`) must use explicit
     `//go:build windows` / `//go:build !windows` file pairs and compile cleanly
     with `CGO_ENABLED=0`.
   - Any child process spawned on Windows must set `CREATE_NO_WINDOW` so
     `bili-dl-gui.exe` (`-H=windowsgui`) never flashes console windows.

## Development & Verification Checklist

Run the full check suite locally before opening a pull request:

```bash
# 1. Format code
make fmt

# 2. Run gofmt check + cross-platform go vet (Linux, Windows, macOS)
make lint

# 3. Run unit tests with the race detector and coverage check (>= 70% required)
go test -race -cover ./...

# 4. Verify native and Windows cross-compilation
make build
make build-windows
```

## Pull Request Guidelines

- Keep pull requests focused on a single concern with clear commit messages.
- Add deterministic unit tests (using injectable hooks or `httptest.NewServer`
  rather than live external network calls) for new behavior and edge cases.
- Update `README.md` and `CHANGELOG.md` when adding user-facing flags, config
  keys, or UI features.
