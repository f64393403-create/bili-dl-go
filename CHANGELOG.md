# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.3.3] - 2026-12-14

### Fixed

- **Seamless Full-Speed Multi-GB Video Downloads (`internal/downloader`)**:
  - Added `NewCDNStreamClient` dedicated multi-socket pooled HTTP/1.1 Keep-Alive
    transport (`MaxIdleConnsPerHost: 64`) with explicit `206 Partial Content`
    EOF draining so all `32` concurrent workers maintain independent warm TLS
    connections and TCP congestion windows instead of multiplexing multi-GB
    transfers over a single HTTP/2 socket.
  - Replaced the fixed `10s` whole-chunk wall-clock deadline with a per-read
    inactivity watchdog (`ChunkStallTimeout = 20s`) so actively transferring
    streams never time out with `context deadline exceeded` when per-stream
    bandwidth dips on large files.
  - Implemented byte-exact sub-chunk `Range` resume (`curStart += attemptWritten`)
    so mid-chunk stalls or early connection drops preserve all already-written
    bytes and fetch only the remaining byte tail on failover.
  - Added shared live `mirrorPool` health scoring and `localFails`-aware mirror
    selection so any CDN edge (e.g. `upos-hz-mirrorakam.akamaized.net`) that
    throttles mid-transfer is immediately demoted across all 32 workers in favor
    of healthy backup mirrors, plus automatic in-flight `HTTP 403/410` signed-URL
    refresh for multi-hour transfers and `O(1)` atomic chunk scheduling.

## [0.3.2] - 2026-12-08

### Fixed

- **Bilibili API & Transport Resilience (`internal/downloader`, `bilidl`)**:
  - Replaced single-IP DNS pinning and blocking `AAAA` lookups with fast
    non-blocking IPv4-first + IPv6 multi-IP connect failover (`3.5s` per-IP
    budget + working-IP cache promotion) to eliminate `api.bilibili.com`
    `context deadline exceeded` errors on broken `AAAA` routers or blackholed
    Anycast nodes.
  - Added 3-tier progressive API retries in `biliAPIGet` (`HTTP/2` →
    `DNS cache flush + HTTP/1.1 TLS ALPN fallback` → `compact core auth cookies`)
    to recover transparently from middlebox/TUN HTTP/2 stalls and transient drops.
  - Unified `bilidl` SDK proxy precedence (`Options.ForceDirect > Options.Proxy >
    config.toml > HTTPS_PROXY/HTTP_PROXY/ALL_PROXY > direct`) with automatic
    direct-connection rescue when an implicit environment proxy is unreachable
    on Bilibili.
  - Added automatic working-directory `./cookie.txt` freshness pickup in
    `bilidl.EnsureCookie("")` / `bilidl.Download` when `CookieDir` is unset.

## [0.3.1] - 2026-12-08

### Added

- **Public Go SDK Package (`github.com/f64393403-create/bili-dl-go/bilidl`)**:
  - Exported `bilidl.Download`, `bilidl.BatchDownload`, `bilidl.EnsureCookie`,
    `bilidl.ImportCookieFile`, `bilidl.ImportCookieText`, `bilidl.EnsureFFmpeg`,
    `bilidl.FormatProgressLine`, and `bilidl.Version` so external Go modules can
    `go get` and call the native engine directly without hitting Go's `internal/`
    package visibility boundary.
- Go module build-info / `-ldflags` version stamping (`config.EffectiveVersion()`),
  `cmd/*` `pkg.go.dev` command GoDocs, pure SPDX MIT `LICENSE`, `CONTRIBUTING.md`,
  `SECURITY.md`, and multi-arch GitHub Release artifacts (`SHA256SUMS.txt` +
  consoleless Windows `bili-dl-gui-windows-*.exe`).

## [0.3.0] - 2026-12-08

### Added

- **Pure Native Go Download Engine (`internal/downloader`)**:
  - Direct Bilibili WBI MD5 signing, `BV`/`av`/`?p=N`/`b23.tv` and Bangumi PGC
    (`ep`/`ss`) stream resolution in Go standard library (~0.25s startup, zero
    external downloader dependencies).
  - Two-tier bounded-concurrency multi-cloud UPOS CDN mirror racer with cached
    DNS resolution to bypass throttled PCDN/MCDN nodes.
  - 32-stream HTTP/2 Range downloader (2 MiB chunks) with direct `os.File.WriteAt`
    disk I/O, per-chunk automatic backup mirror failover, and pure-stdlib
    `http(s)://` + RFC 1928/1929 `socks5://` proxy transport.
  - 4-stage visual progress telemetry (`resolve` → `cdn` → `download` → `mux`)
    with live single-line TTY terminal bars, 10% non-TTY milestone bars, and a
    4-step pipeline stepper in the Desktop Web UI.
- **Native Windows Folder Picker Dialog (`internal/webui`)**:
  - Pure-Go (`CGO_ENABLED=0`) Win32 COM `IFileOpenDialog` (`FOS_PICKFOLDERS`)
    dialog with `SHBrowseForFolderW` fallback (`picker_windows.go`) and
    macOS/Linux native dialog support (`picker_other.go`).
  - One-click **「选择保存目录...」** output directory selector on the main
    Download Studio card (persisting immediately to `config.toml`) plus
    **「浏览...」** buttons for `video_dir`, `audio_dir`, and `cookie_dir` inside
    the Settings modal (`POST /api/pick-dir`).
- **Dual-Format Cookie Ingestion (`internal/cookiesource`, `internal/cookiestore`)**:
  - Supports both 7-column Netscape cookie exports and raw semicolon-delimited
    HTTP `Cookie` header strings (`key=value; ...`, e.g. `cookie.txt`),
    converting automatically to Netscape format with Bilibili-scoped privacy
    filtering and 5-minute `(mtime, size)` validation caching.
- **Desktop Web UI & Windows Packaging (`internal/webui`, `cmd/bili-dl-gui`)**:
  - Embedded zero-dependency Desktop Web UI bound to `127.0.0.1:0` with session
    token, `Host` header, and `X-Bili-CSRF` protection, chromeless Edge/Chrome
    `--app` launcher, SSE live progress, drag-and-drop Cookie import, bounded
    parallel batch queue (`-j 1..4`), and consoleless Windows `bili-dl-gui.exe`
    (`-H=windowsgui` + `CREATE_NO_WINDOW`).
- **Auto-Managed Static `ffmpeg` (`internal/toolchain`)**:
  - Automatic first-run download, streaming gzip decompression, and pinned
    SHA-256 verification of standalone static `ffmpeg` into `paths.BinDir()`,
    refreshable via `--update-deps` (with optional `BILI_DL_FFMPEG_MIRROR`).

## [0.2.9] - 2026-12-02 (Go Edition)

### Added

- Initial Go port of `bili-dl` with **zero external Go module dependencies**
  (pure Go standard library).
- Layered `internal/` package architecture preserving strict separation between
  pure domain logic (`config`, `paths`, `settings`, `cookiesource`,
  `cookiestore`, `ffmpeg`, `downloader`) and presentation controllers
  (`cli` -> `ui`).
- Built-in TOML configuration parser (`internal/settings`) preserving
  `proxy = ""` to block environment proxy fallback and expanding `~/` user paths.
- Domain-column-scoped Netscape cookie filter (`cookiesource.IsBiliLine`) with
  `#HttpOnly_` normalization and timestamped `.bak_YYYYMMDD_HHMMSS` backups.
- Online Bilibili `/x/web-interface/nav` login probe (`cookiestore`) degrading
  gracefully to local `SESSDATA` validation on network/WAF errors.
- Zero-loss `ffmpeg` audio remuxing (`-c:a copy -movflags +faststart`) across
  both `-a` and `--all` modes with temporary files and size-ratio guards.
- Full clig.dev compliance: `stderr` diagnostics, `NO_COLOR`/`TERM=dumb`/`--no-color`,
  Windows `ENABLE_VIRTUAL_TERMINAL_PROCESSING`, non-TTY `stdin` guard, batch
  downloads, and GNU/argparse-compatible CLI flag parsing.
