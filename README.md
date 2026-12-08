# bili-dl (Go Edition)

> Cross-platform Bilibili video & audio downloader — pure Go standard library WBI/PGC stream resolver, multi-cloud CDN racer, 32-stream HTTP/2 Range downloader, and embedded Desktop Web UI.

[![PkgGoDev](https://pkg.go.dev/badge/github.com/f64393403-create/bili-dl-go.svg)](https://pkg.go.dev/github.com/f64393403-create/bili-dl-go)
[![Go Report Card](https://goreportcard.com/badge/github.com/f64393403-create/bili-dl-go)](https://goreportcard.com/report/github.com/f64393403-create/bili-dl-go)
[![CI](https://github.com/f64393403-create/bili-dl-go/actions/workflows/ci.yml/badge.svg)](https://github.com/f64393403-create/bili-dl-go/actions/workflows/ci.yml)
[![Go 1.22+](https://img.shields.io/badge/go-1.22+-00ADD8.svg)](https://go.dev/)
[![Zero Dependencies](https://img.shields.io/badge/dependencies-zero-brightgreen.svg)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-green.svg)](LICENSE)

Download Bilibili videos (`BV`, `av`, `?p=N`, `b23.tv`, and Bangumi `ep`/`ss`) and
foobar2000-ready lossless M4A audio at the highest unlocked quality. Built on
**100% Go standard library** (`CGO_ENABLED=0`, zero external Go module
dependencies) as a single portable binary for Linux, macOS, and Windows.

## Highlights

- **Pure Go Multi-Stream Engine** — resolves Bilibili WBI + PGC streams directly
  in Go (~0.25s startup), races Bilibili CDN mirrors to bypass throttled
  PCDN/MCDN nodes, and downloads DASH video + audio simultaneously over **32
  multiplexed HTTP/2 Range streams (2 MiB chunks)** with direct `os.File.WriteAt`
  disk I/O, per-chunk backup-mirror failover, and built-in `http(s)://` +
  RFC 1928/1929 `socks5://` proxy transport.
- **Desktop GUI & Native Windows Folder Picker** — includes a zero-dependency
  embedded Desktop Web UI (`bili-dl-gui.exe` on Windows with zero console popup,
  or `bili-dl --gui` on any OS) featuring a native Windows 10/11 Explorer folder
  picker dialog (`IFileOpenDialog` COM + `SHBrowseForFolderW` fallback), live
  4-stage SSE progress, drag-and-drop Cookie `.txt` import, batch URL queuing,
  and visual `config.toml` settings.
- **Dual-Format Cookie Privacy & Verification** — drop any `.txt` cookie file
  (either 7-column Netscape format or raw `key=value; ...` HTTP `Cookie` header
  strings from browser DevTools) in the config directory. Only Bilibili entries
  are extracted (`0600` permissions, automatic `.bak_` backups) and verified
  against Bilibili's `nav` API before downloading.
- **foobar2000-Ready Lossless Audio** — every produced M4A (both `-a` direct
  audio and `--all` extracted audio) undergoes a zero-loss
  `ffmpeg -c:a copy -movflags +faststart` remux (`moov`-first ISOM container) —
  no re-encoding, zero quality loss, instant seek/playback.
- **Auto-Managed Static `ffmpeg`** — if `ffmpeg` is not already on `PATH`,
  `bili-dl` automatically downloads a standalone static `ffmpeg` binary on first
  run, verifies its pinned SHA-256 digest, and caches it per-user. Refresh
  anytime with `bili-dl --update-deps` (or degrades gracefully to progressive
  MP4 if offline).
- **4-Stage Visual Progress Bar** — visualizes `[1/4 解析视频]` → `[2/4 优选节点]` →
  `[3/4 高速下载]` → `[4/4 无损封装]` with a live terminal progress bar, clean 10%
  milestone snapshots in non-TTY/CI logs, and a 4-step pipeline stepper in the
  Desktop Web UI.
- **Bounded Parallel Batch Downloads** — configurable batch concurrency
  (`-j 1..4` / `jobs` in `config.toml` or GUI) with staggered worker startup.

## Installation

### Option 1: `go install` (Go 1.22+)

```bash
# CLI + embedded Web UI (--gui):
go install github.com/f64393403-create/bili-dl-go/cmd/bili-dl@latest

# Standalone desktop GUI launcher:
go install github.com/f64393403-create/bili-dl-go/cmd/bili-dl-gui@latest
```

### Option 2: Prebuilt Binaries (GitHub Releases)

Download the prebuilt binary for your OS/architecture (`linux/amd64`,
`linux/arm64`, `darwin/amd64`, `darwin/arm64`, `windows/amd64`, `windows/arm64`,
plus consoleless `bili-dl-gui-windows-*.exe`) from
[GitHub Releases](https://github.com/f64393403-create/bili-dl-go/releases) and
verify against `SHA256SUMS.txt`:

```bash
sha256sum -c SHA256SUMS.txt --ignore-missing
```

### Option 3: Build from Source

```bash
git clone https://github.com/f64393403-create/bili-dl-go.git
cd bili-dl-go
make build           # native ./bili-dl
make build-windows   # Windows x64: ./bili-dl.exe + consoleless ./bili-dl-gui.exe
```

### Option 4: Use as a Go Library (`package bilidl`)

Import the public [`bilidl`](https://pkg.go.dev/github.com/f64393403-create/bili-dl-go/bilidl) SDK in any Go 1.22+ module:

```bash
go get github.com/f64393403-create/bili-dl-go@latest
```

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/f64393403-create/bili-dl-go/bilidl"
)

func main() {
	res, err := bilidl.Download(context.Background(), "https://www.bilibili.com/video/BV1xx411c7mD", bilidl.Options{
		Mode:     bilidl.ModeAll, // ModeAll ("all"), ModeVideo ("v"), or ModeAudio ("a")
		VideoDir: "./videos",
		AudioDir: "./audio",
		// Optional: CookieFile: "./cookie.txt", CookieText: "SESSDATA=...; bili_jct=...",
		//           Proxy: "socks5://127.0.0.1:1080", ForceDirect: true (ignore env proxies)
		OnProgress: func(ev bilidl.ProgressEvent) {
			if ev.Done {
				fmt.Printf("[%d/%d %s] %s\n", ev.StageIndex, ev.StageTotal, ev.StageLabel, ev.Detail)
			}
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("Saved MP4:", res.OutputPath, "M4A:", res.AudioPath)
}
```

## Quick Start

### 1. Configure Cookies (One-Time)

Bilibili requires a login cookie for 1080p+ streams. Both **Netscape format**
(Cookie-Editor, Get cookies.txt, etc.) and raw **HTTP `Cookie` header strings**
(`key=value; ...` copied from browser DevTools Network headers, e.g. `cookie.txt`)
are supported:

1. Log in to [bilibili.com](https://www.bilibili.com).
2. Export or copy cookies in either format:

   ```text
   # Option A — HTTP Cookie header string (e.g. cookie.txt from DevTools):
   buvid3=...; SESSDATA=<session>; bili_jct=<csrf>; DedeUserID=<uid>

   # Option B — Netscape HTTP Cookie File:
   # Netscape HTTP Cookie File
   .bilibili.com	TRUE	/	FALSE	0	SESSDATA	<session>
   .bilibili.com	TRUE	/	FALSE	0	bili_jct	<csrf>
   ```

3. Save the `.txt` file in the cookie directory (any filename works, or drag-and-drop / paste via the GUI):

| OS | Default Cookie & Config Directory |
|---|---|
| Windows | `%APPDATA%\bili-dl` |
| macOS | `~/Library/Application Support/bili-dl` |
| Linux | `~/.config/bili-dl` (`$XDG_CONFIG_HOME/bili-dl`) |

Run `bili-dl` once — it auto-detects any `.txt` file containing Bilibili
entries, extracts only those into `cookies_bilibili.txt` (`0600`), and reuses
them thereafter. Override anytime with `--cookie-dir`.

### 2. Download Videos & Audio

```bash
bili-dl-gui.exe                                  # Windows desktop UI (double-click, native folder picker, no console window)
bili-dl --gui                                    # launch desktop UI from CLI on any OS
bili-dl                                          # interactive terminal REPL
bili-dl https://www.bilibili.com/video/BV...     # one-shot (merged MP4 + extracted lossless M4A)
bili-dl -a https://www.bilibili.com/video/BV...  # audio only (M4A +faststart)
bili-dl -v https://www.bilibili.com/video/BV...  # video only (MP4)
bili-dl --batch-file urls.txt                    # sequential batch download
bili-dl -j 2 --batch-file urls.txt               # parallel batch (up to 4 workers)
```

| OS | Default Video Output | Default Audio Output |
|---|---|---|
| Windows | `~/Videos/bilibili_videos` | `~/Music/bilibili_audio` |
| macOS | `~/Movies/bilibili_videos` | `~/Music/bilibili_audio` |
| Linux | `~/Downloads/bilibili_videos` | `~/Downloads/bilibili_audio` |

In `bili-dl-gui.exe` / `bili-dl --gui`, click **「选择保存目录...」** on the main
Download Studio card (or **「浏览...」** inside Settings) to choose any output
folder via the native OS folder picker dialog, or override on the CLI with
`--output-dir` / `--audio-dir`.

## Configuration (`config.toml`)

Save persistent defaults in `config.toml` inside the config directory:

```toml
mode = "all"                    # "all" | "v" | "a"
jobs = 2                        # parallel batch workers (1-4, default: 1)
proxy = "http://127.0.0.1:7890" # http(s):// or socks5://; set proxy = "" to force direct & ignore env proxies
insecure = false
video_dir = "~/Videos/bilibili_videos"
audio_dir = "~/Music/bilibili_audio"
cookie_dir = "~/.config/bili-dl"
```

All fields are optional. Precedence:
`CLI flags > config.toml > environment variables (HTTPS_PROXY / HTTP_PROXY) > built-in defaults`.

### CLI Reference

| Flag | Description |
|---|---|
| `--all` | video + audio, merged MP4 + extracted M4A (default) |
| `-v`, `--video` | video only (MP4) |
| `-a`, `--audio` | audio only (M4A, `+faststart` ISOM) |
| `-k`, `--insecure` | skip TLS certificate verification |
| `-j`, `--jobs N` | parallel batch download workers, `1-4` (default: `1`) |
| `--proxy URL` | HTTP/HTTPS/SOCKS5 proxy URL (env: `HTTPS_PROXY`/`HTTP_PROXY`) |
| `--no-color` | disable colored output (also respects `NO_COLOR` and `TERM=dumb`) |
| `--gui` | launch embedded Desktop Web UI window |
| `--update-deps` | download or update managed static `ffmpeg` binary |
| `--config FILE` | override `config.toml` file path |
| `--batch-file FILE` | download URLs listed in a UTF-8 text file (`#` for comments) |
| `--cookie-dir DIR` | override cookie directory |
| `--output-dir DIR` | override video output directory |
| `--audio-dir DIR` | override audio output directory |
| `-V`, `--version` | print version and exit |
| `-h`, `--help` | print help and exit |

## Architecture

```text
bilidl/             # Public Go SDK: Download, BatchDownload, EnsureCookie, ImportCookie*
cmd/
├── bili-dl/        # CLI + interactive REPL + --gui entry point
└── bili-dl-gui/    # Standalone desktop GUI entry point (-H=windowsgui on Windows)
internal/
├── config/         # Leaf package: constants, EffectiveVersion(), and Message value type
├── paths/          # Cross-platform XDG / macOS / Windows path resolution
├── settings/       # Zero-dependency TOML parser, loader, and atomic writer
├── cookiesource/   # Netscape & HTTP Cookie header auto-discovery and Bilibili-only filtering
├── cookiestore/    # Online /x/web-interface/nav probe & EnsureCookie orchestration
├── toolchain/      # Auto-managed static ffmpeg discovery, download, and SHA-256 verification
├── ffmpeg/         # Zero-loss MP4 stream muxing & +faststart M4A container standardization
├── downloader/     # Native Go WBI/PGC resolver, 2-tier UPOS CDN racer & 32-stream HTTP/2 engine
├── ui/             # stderr ANSI/Windows VT terminal presenter (imported solely by cli)
├── webui/          # Loopback Desktop Web UI, SSE progress, and Win32 COM folder picker
└── cli/            # CLI flag parser, config merger, batch worker pool, and REPL
```

## Privacy & Security

- Only Bilibili cookie entries are retained; all non-Bilibili cookies are
  discarded in memory and never written to disk or transmitted.
- Network requests are sent exclusively to Bilibili API/CDN endpoints (and
  GitHub Releases when bootstrapping static `ffmpeg`, overridable via
  `BILI_DL_FFMPEG_MIRROR`). Zero telemetry or analytics.
- The local Desktop Web UI binds strictly to `127.0.0.1:0` and enforces
  loopback `Host` validation, per-launch `HttpOnly; SameSite=Strict` session
  tokens, and `X-Bili-CSRF: 1` headers on all state-mutating endpoints.
- See [SECURITY.md](SECURITY.md) for vulnerability reporting instructions.

## Contributing

Contributions are welcome! Please read [CONTRIBUTING.md](CONTRIBUTING.md) for
architecture invariants and cross-platform verification commands before opening
a pull request.

## License

Released under the [MIT License](LICENSE).

Optional lossless container muxing invokes a separate standalone
[`ffmpeg`](https://ffmpeg.org) executable (LGPL/GPL), which is either reused
from your system `PATH` or downloaded separately onto your machine on first run.
