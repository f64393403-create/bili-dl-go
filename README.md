# bili-dl (Go Edition)

> Cross-platform Bilibili downloader — a fast, single-binary Go wrapper around `yt-dlp` + `ffmpeg`.

[![Go 1.22+](https://img.shields.io/badge/go-1.22+-00ADD8.svg)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/license-MIT-green.svg)](LICENSE)

Download Bilibili videos and audio at the best available quality (up to
1080p for non-premium accounts). Cross-platform, **zero external Go module
dependencies**, single static binary, foobar2000-friendly audio output.

## Features

- **Cookie-safe** — drop any `.txt` cookie export in the config directory, and
  only Bilibili-domain entries are extracted. Other-site cookies are never
  parsed, stored, or sent anywhere.
- **Cookie-verified** — probes Bilibili's `nav` API with a browser User-Agent
  to confirm your session is actually logged in before downloading, degrading
  gracefully to local validation on network/WAF errors.
- **foobar2000-friendly audio** — every produced M4A (both `-a` direct audio
  and `--all` extracted audio) goes through a zero-loss `ffmpeg -c:a copy`
  remux (`moov`-first + ISOM container). No re-encode, no quality loss,
  instant playback in picky players.
- **Zero manual setup** — if `yt-dlp` or `ffmpeg` is not already on your `PATH`,
  `bili-dl` automatically downloads standalone binaries on first run, verifies
  their SHA-256 checksums, and caches them per-user (no Python runtime needed).
  Refresh anytime with `bili-dl --update-deps`.
- **Zero Go dependencies** — Go standard library only (`go.mod` has zero third-party
  modules). Compiles into a standalone native binary.
- **Configurable** — set defaults in a TOML config file (`mode`, `proxy`,
  `insecure`, output dirs, etc.); CLI flags override per-invocation.
- **Desktop GUI & CLI** — includes a zero-dependency embedded desktop Web UI
  (`bili-dl-gui.exe` on Windows with zero console popup, or `bili-dl --gui` on
  any OS) featuring live SSE download progress, drag-and-drop Cookie `.txt`
  import, batch URL queuing, and visual `config.toml` settings.
- **Native Go Turbo Engine** — resolves Bilibili WBI + `playurl` streams directly
  in Go (~0.25s startup), races Bilibili CDN mirrors to bypass throttled PCDN/MCDN
  nodes, and downloads DASH video + audio simultaneously over **32 multiplexed
  HTTP/2 Range streams (2 MiB chunks)** with direct `WriteAt` I/O, built-in
  `http(s)://` + `socks5://` proxy support, and automatic `yt-dlp` fallback.
- **4-Stage Visual Progress Bar** — visualizes `[1/4 解析视频]` → `[2/4 优选节点]` →
  `[3/4 高速下载]` → `[4/4 无损封装]` with a live terminal progress bar, clean 10%
  milestone snapshots in non-TTY/CI logs, and a 4-step pipeline stepper in the
  desktop Web UI.
- **Batch download** — configurable batch parallelism (`-j 1..4` / `jobs` in
  `config.toml` or GUI) with staggered worker startup.

## Install

Build or install `bili-dl` with Go 1.22+:

```bash
go install github.com/f64393403-create/bili-dl-go/cmd/bili-dl@latest
# or from source:
go build -trimpath -ldflags="-s -w" -o bili-dl ./cmd/bili-dl
./bili-dl -V

# Cross-compile Windows x64 CLI (bili-dl.exe) + windowed GUI (bili-dl-gui.exe):
make build-windows
```

**No separate `yt-dlp` or `ffmpeg` setup required:** on first run, if either
tool is missing from `PATH`, `bili-dl` automatically downloads and SHA-256-verifies
standalone binaries into your user data directory (`%LOCALAPPDATA%\bili-dl\bin`
on Windows, `~/Library/Application Support/bili-dl/bin` on macOS,
`~/.local/share/bili-dl/bin` on Linux), honoring `--proxy` / `config.toml` /
`HTTPS_PROXY` (and optional `BILI_DL_YTDLP_MIRROR` / `BILI_DL_FFMPEG_MIRROR`
mirror base URLs). Existing `PATH` installations are reused automatically; run
`bili-dl --update-deps` anytime to fetch or update managed binaries.

## Quick start

### Cookies (one-time)

Bilibili requires a login cookie. Both **Netscape format** (Cookie-Editor,
Get cookies.txt, etc.) and raw **HTTP `Cookie` header strings** (`key=value; ...`
copied from browser DevTools Network headers, e.g. `cookie.txt`) are supported:

1. Log in to [bilibili.com](https://www.bilibili.com)
2. Export or copy cookies in either format:

   ```text
   # Option A — HTTP Cookie header string (e.g. cookie.txt from DevTools):
   buvid3=...; SESSDATA=<session>; bili_jct=<csrf>; DedeUserID=<uid>

   # Option B — Netscape HTTP Cookie File:
   # Netscape HTTP Cookie File
   .bilibili.com	TRUE	/	FALSE	0	SESSDATA	<session>
   .bilibili.com	TRUE	/	FALSE	0	bili_jct	<csrf>
   ```

3. Save the `.txt` file in the cookie directory (any filename works, or import/paste via the GUI):

| OS | Cookie directory |
|---|---|
| Windows | `%APPDATA%\bili-dl` |
| macOS | `~/Library/Application Support/bili-dl` |
| Linux | `~/.config/bili-dl` (`$XDG_CONFIG_HOME/bili-dl`) |

Run `bili-dl` once — it auto-detects any `.txt` file containing Bilibili
entries, extracts only those into `cookies_bilibili.txt`, and reuses them
thereafter. Override with `--cookie-dir`.

### Download

```bash
bili-dl-gui.exe                                  # Windows desktop UI (double-click, no console window)
bili-dl --gui                                    # launch desktop UI from CLI on any OS
bili-dl                                          # interactive terminal REPL
bili-dl https://www.bilibili.com/video/BV...     # one-shot (video + audio)
bili-dl -a https://www.bilibili.com/video/BV...  # audio only
bili-dl -v https://www.bilibili.com/video/BV...  # video only
bili-dl --batch-file urls.txt                    # batch: download all URLs in file
bili-dl -j 2 --batch-file urls.txt               # parallel batch (up to 4 workers)
```

| OS | Videos | Audio |
|---|---|---|
| Windows | `~/Videos/bilibili_videos` | `~/Music/bilibili_audio` |
| macOS | `~/Movies/bilibili_videos` | `~/Music/bilibili_audio` |
| Linux | `~/Downloads/bilibili_videos` | `~/Downloads/bilibili_audio` |

Override with `--output-dir` / `--audio-dir`.

### Config file

Save defaults in `config.toml` (in the cookie directory shown above) so you
don't repeat CLI flags every time:

```toml
mode = "a"                      # "all" | "v" | "a"
jobs = 2                        # parallel batch workers (1-4, default: 1)
proxy = "http://127.0.0.1:7890" # set proxy = "" to explicitly ignore env proxies
insecure = false
video_dir = "~/Videos/bilibili_videos"
audio_dir = "~/Music/bilibili_audio"
cookie_dir = "~/.config/bili-dl"
```

All fields are optional — set only what you need. CLI flags always override
config file values (`CLI > config.toml > env vars > defaults`). Override the
config path with `--config FILE`.

### Batch download

Create a text file with one URL per line (`#` for comments):

```text
# my playlist
https://www.bilibili.com/video/BV1xx...
https://www.bilibili.com/video/BV2xx...
```

```bash
bili-dl --batch-file urls.txt
```

### CLI reference

| Flag | Description |
|---|---|
| `--all` | video + audio, merged MP4 + extracted M4A (default) |
| `-v`, `--video` | video only (MP4) |
| `-a`, `--audio` | audio only (M4A, faststart ISOM) |
| `-k`, `--insecure` | skip TLS certificate verification |
| `-j`, `--jobs N` | parallel batch download workers, `1-4` (default: `1`) |
| `--proxy URL` | proxy for yt-dlp (env: `HTTPS_PROXY`/`HTTP_PROXY`) |
| `--no-color` | disable colored output (also: `NO_COLOR` env var) |
| `--gui` | launch desktop Web UI window |
| `--update-deps` | download or update managed `yt-dlp` and `ffmpeg` binaries |
| `--config FILE` | override config file path |
| `--batch-file FILE` | download URLs listed in a text file |
| `--cookie-dir DIR` | override cookie directory |
| `--output-dir DIR` | override video output directory |
| `--audio-dir DIR` | override audio output directory |
| `-V`, `--version` | show version |
| `-h`, `--help` | show help |

## Privacy

- Only Bilibili-domain cookie lines are kept; all others are discarded in
  memory — never written to disk or sent anywhere.
- Network requests go only to `api.bilibili.com` (login probe), the URLs you
  provide (via `yt-dlp`), and GitHub Releases if `yt-dlp`/`ffmpeg` need to be
  bootstrapped on first run (or via `--update-deps`). No telemetry, no analytics.
- `cookies_bilibili.txt` is backed up with a timestamp before any overwrite.

## Limitations

- **Single video only** — `--no-playlist` is always passed, so multi-P
  videos, collections, and favourites are not downloaded as a batch. Give
  each part's URL separately (or list them in a `--batch-file`).
- **Bounded batch concurrency** — `--jobs` is capped at `4` with staggered worker
  starts to avoid triggering Bilibili rate-limit (`HTTP 412`) blocks.
- **Re-downloading overwrites** — running the same URL twice re-downloads and
  replaces the file.

## License

[MIT](LICENSE). `bili-dl` is a wrapper around
[`yt-dlp`](https://github.com/yt-dlp/yt-dlp) (Unlicense) and
[`ffmpeg`](https://ffmpeg.org) (LGPL/GPL), which are either reused from `PATH`
or downloaded separately onto your machine on first run.
