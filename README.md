# bili-dl (Go Edition)

> Cross-platform Bilibili downloader — native Go WBI + multi-cloud CDN racing + 32-stream HTTP/2 Range engine with auto-managed `ffmpeg`.

[![Go 1.22+](https://img.shields.io/badge/go-1.22+-00ADD8.svg)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/license-MIT-green.svg)](LICENSE)

Download Bilibili videos and audio at the highest unlocked quality. Cross-platform,
**zero external Go module dependencies**, single static binary, native Windows
folder picker dialog, and foobar2000-friendly audio output.

## Features

- **Native Go Multi-Stream Engine** — resolves Bilibili WBI + PGC (`BV`, `av`,
  `?p=N`, `b23.tv`, `ep`, `ss`) streams directly in Go (~0.25s startup), races
  Bilibili CDN mirrors to bypass throttled PCDN/MCDN nodes, and downloads DASH
  video + audio simultaneously over **32 multiplexed HTTP/2 Range streams (2 MiB
  chunks)** with direct `WriteAt` I/O and built-in `http(s)://` + `socks5://`
  proxy support.
- **Desktop GUI & Native Windows Folder Picker** — includes a zero-dependency
  embedded desktop Web UI (`bili-dl-gui.exe` on Windows with zero console popup,
  or `bili-dl --gui` on any OS) featuring a native Windows 10/11 Explorer folder
  picker dialog (`IFileOpenDialog` COM + `SHBrowseForFolderW` fallback) to choose
  your video/audio output directory in one click, live 4-stage SSE progress,
  drag-and-drop Cookie `.txt` import, batch URL queuing, and visual `config.toml`
  settings.
- **Cookie-safe** — drop any `.txt` cookie export (either Netscape format or raw
  `key=value; ...` HTTP `Cookie` header string) in the config directory, and only
  Bilibili entries are extracted. Other-site cookies are never stored or sent
  anywhere.
- **Cookie-verified** — probes Bilibili's `nav` API with a browser User-Agent to
  confirm your session is logged in before downloading, degrading gracefully to
  local validation on network/WAF errors.
- **foobar2000-friendly audio** — every produced M4A (both `-a` direct audio and
  `--all` extracted audio) goes through a zero-loss `ffmpeg -c:a copy -movflags +faststart`
  remux (`moov`-first + ISOM container). No re-encode, no quality loss, instant
  playback in picky players.
- **Zero manual setup** — if `ffmpeg` is not already on your `PATH`, `bili-dl`
  automatically downloads a standalone static `ffmpeg` binary on first run,
  verifies its SHA-256 checksum, and caches it per-user. Refresh anytime with
  `bili-dl --update-deps`.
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

**No external downloader runtime required:** stream extraction, WBI signing,
multi-CDN racing, and multi-stream HTTP/2 downloading run 100% natively in Go.
For lossless MP4 stream merging and M4A `+faststart` remuxing, if `ffmpeg` is
missing from `PATH`, `bili-dl` automatically downloads and SHA-256-verifies a
standalone static `ffmpeg` binary into your user data directory
(`%LOCALAPPDATA%\bili-dl\bin` on Windows, `~/Library/Application Support/bili-dl/bin`
on macOS, `~/.local/share/bili-dl/bin` on Linux), honoring `--proxy` /
`config.toml` / `HTTPS_PROXY` (and optional `BILI_DL_FFMPEG_MIRROR`).

## Quick start

### Cookies (one-time)

Bilibili requires a login cookie for 1080p+ streams. Both **Netscape format**
(Cookie-Editor, Get cookies.txt, etc.) and raw **HTTP `Cookie` header strings**
(`key=value; ...` copied from browser DevTools Network headers, e.g. `cookie.txt`)
are supported:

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
bili-dl-gui.exe                                  # Windows desktop UI (double-click, native folder picker, no console window)
bili-dl --gui                                    # launch desktop UI from CLI on any OS
bili-dl                                          # interactive terminal REPL
bili-dl https://www.bilibili.com/video/BV...     # one-shot (video + audio)
bili-dl -a https://www.bilibili.com/video/BV...  # audio only
bili-dl -v https://www.bilibili.com/video/BV...  # video only
bili-dl --batch-file urls.txt                    # batch: download all URLs in file
bili-dl -j 2 --batch-file urls.txt               # parallel batch (up to 4 workers)
```

| OS | Default Videos | Default Audio |
|---|---|---|
| Windows | `~/Videos/bilibili_videos` | `~/Music/bilibili_audio` |
| macOS | `~/Movies/bilibili_videos` | `~/Music/bilibili_audio` |
| Linux | `~/Downloads/bilibili_videos` | `~/Downloads/bilibili_audio` |

In `bili-dl-gui.exe` / `bili-dl --gui`, click **「选择保存目录...」** on the main
Download Studio card (or **「浏览...」** inside Settings) to choose any output
folder via the native OS folder picker dialog, or override on the CLI with
`--output-dir` / `--audio-dir`.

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
| `--proxy URL` | HTTP/HTTPS/SOCKS5 proxy URL (env: `HTTPS_PROXY`/`HTTP_PROXY`) |
| `--no-color` | disable colored output (also: `NO_COLOR` env var) |
| `--gui` | launch desktop Web UI window |
| `--update-deps` | download or update managed static `ffmpeg` binary |
| `--config FILE` | override config file path |
| `--batch-file FILE` | download URLs listed in a text file |
| `--cookie-dir DIR` | override cookie directory |
| `--output-dir DIR` | override video output directory |
| `--audio-dir DIR` | override audio output directory |
| `-V`, `--version` | show version |
| `-h`, `--help` | show help |

## Privacy

- Only Bilibili cookie entries are kept; all others are discarded in memory —
  never written to disk or sent anywhere.
- Network requests go only to `api.bilibili.com` / Bilibili CDN mirrors (stream
  resolution and media download), and GitHub Releases if `ffmpeg` needs to be
  bootstrapped on first run (or via `--update-deps`). No telemetry, no analytics.
- `cookies_bilibili.txt` is backed up with a timestamp before any overwrite.

## Limitations

- **Single part per URL** — multi-P videos (`?p=1`, `?p=2`), collections, and
  favourites download the addressed part rather than the whole playlist. List
  multiple part URLs in a `--batch-file` when needed.
- **Bounded batch concurrency** — `--jobs` is capped at `4` with staggered worker
  starts to avoid triggering Bilibili rate-limit (`HTTP 412`) blocks.
- **Re-downloading overwrites** — running the same URL twice re-downloads and
  replaces the file.

## License

[MIT](LICENSE). Optional container muxing uses [`ffmpeg`](https://ffmpeg.org)
(LGPL/GPL), which is either reused from `PATH` or downloaded separately onto
your machine on first run.
