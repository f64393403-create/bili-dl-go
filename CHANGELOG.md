# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Embedded zero-dependency Desktop Web UI (`internal/webui`, `cmd/bili-dl-gui`,
  and `bili-dl --gui`) with loopback token/Host/CSRF protection, chromeless
  Edge/Chrome `--app` window launcher, real-time SSE `yt-dlp` progress bar and
  logs, drag-and-drop/paste Netscape Cookie import, visual `config.toml`
  editor, task cancellation, and automatic process exit on window close.
- Windows x64 packaging target (`make build-windows`) producing both windowed
  `bili-dl-gui.exe` (`-ldflags="-s -w -H=windowsgui"` + `CREATE_NO_WINDOW`
  child-process console suppression) and full CLI `bili-dl.exe`.
- Automatic first-run bootstrap and managed per-user cache (`internal/toolchain`)
  for standalone `yt-dlp` and static `ffmpeg` binaries when absent from `PATH`,
  with SHA-256 verification (`SHA2-256SUMS` for `yt-dlp`, pinned SHA-256 +
  streaming gzip decompression for `ffmpeg`), proxy/`--insecure` support, and
  optional `BILI_DL_YTDLP_MIRROR` / `BILI_DL_FFMPEG_MIRROR` mirror overrides.
- `--update-deps` CLI flag to install or update managed `yt-dlp` and `ffmpeg`
  binaries in `paths.BinDir()`, skipping re-downloads when hashes/version stamps
  already match.
- Explicit `--ffmpeg-location` forwarding in `downloader.CommonArgs` so `yt-dlp`
  DASH `bv+ba` stream merging uses the managed `ffmpeg` binary even when `ffmpeg`
  is not installed on `PATH`.

## [0.2.9] - 2026-12-02 (Go Edition)

### Added

- Complete 1:1 Go port of `bili-dl` v0.2.9 with **zero external Go module
  dependencies** (pure Go standard library).
- Layered `internal/` package architecture preserving strict separation between
  pure domain logic (`config`, `paths`, `settings`, `cookiesource`,
  `cookiestore`, `ffmpeg`, `downloader`) and the sole presentation controller
  (`cli` -> `ui`).
- Built-in TOML configuration parser (`internal/settings`) supporting strings,
  escapes, literal strings, multiline strings, booleans, numbers, arrays, and
  tables, preserving `proxy = ""` to block environment proxy fallback and
  expanding `~/` user paths.
- Domain-column-scoped Netscape cookie filter (`cookiesource.IsBiliLine`) with
  `#HttpOnly_` normalization, dot-domain column-2 fix (`TRUE`), and timestamped
  `.bak_YYYYMMDD_HHMMSS` backups.
- Online Bilibili `/x/web-interface/nav` probe (`cookiestore`) with Chrome
  `User-Agent` and precise error classification (`http:{code}`, `badjson`,
  `network`) degrading gracefully to local `SESSDATA` column-6 validation.
- Two-phase `yt-dlp` download orchestration (`downloader`) with Windows
  `CP_ACP` -> UTF-8 filename decoding for CJK titles and artifact-first success
  verification (`out_path` existence as ground truth, non-zero exit codes as
  advisory warnings).
- Zero-loss `ffmpeg` audio remuxing (`-c:a copy -movflags +faststart`) across
  both `-a` and `--all` modes with UUID-suffixed temporary files and a 50%
  minimum size ratio guard.
- Full clig.dev compliance: all terminal messages and REPL prompts go to
  `stderr`, `NO_COLOR`/`TERM=dumb`/`--no-color` support, Windows
  `ENABLE_VIRTUAL_TERMINAL_PROCESSING`, non-TTY `stdin` guard, batch downloads,
  and GNU/argparse-compatible CLI flag parsing.
