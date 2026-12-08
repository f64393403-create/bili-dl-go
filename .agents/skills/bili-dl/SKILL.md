---
name: bili-dl
description: >-
  Download Bilibili (bilibili.com / BV... / av... / ep... / ss... / b23.tv)
  videos and lossless foobar2000-ready M4A audio via the pure-Go multi-CDN
  32-stream HTTP/2 engine, run sequential or parallel batch downloads, import
  and verify Bilibili login cookies (both Netscape format and
  semicolon-delimited HTTP Cookie header strings such as cookie.txt), manage
  standalone static ffmpeg binaries, launch the desktop Web UI (with native
  Windows folder picker dialog), or build/test/cross-compile the bili-dl-go
  codebase (including consoleless Windows bili-dl-gui.exe). Use whenever the
  user shares a Bilibili URL, asks to download Bilibili video/audio, configures
  Bilibili cookies, or works on bili-dl / bili-dl-gui.
---

# bili-dl Skill

Operate and build `bili-dl` — the zero-dependency native Go Bilibili video/audio
downloader (WBI + PGC stream resolution, 2-tier UPOS CDN mirror racing, 32-stream
HTTP/2 Range engine, auto-managed static `ffmpeg`, and embedded desktop Web UI
with native Windows folder picker).

> [!CAUTION]
> **Cookie secrecy:** Never print raw `SESSDATA`, `bili_jct`, or full cookie file
> contents into terminal output or chat responses, and never commit live cookie
> files (`cookie.txt`, `cookies.txt`, `cookies_bilibili.txt`) to version control.

## 1. Running `bili-dl`

Always invoke `bili-dl` through this skill's launcher script rather than assuming
a prebuilt binary is on `PATH`. When run inside the repository, the launcher
automatically builds (or rebuilds whenever `cmd/` or `internal/` sources are
newer) and forwards all flags:

```bash
# Linux / macOS
<path/to/this/skill>/scripts/bili-dl-run.sh -V
```

```powershell
# Windows (PowerShell)
& "<path\to\this\skill>\scripts\bili-dl-run.ps1" -V
```

> [!NOTE]
> Always pass a URL, `--batch-file`, `--update-deps`, `--gui`, `-V`, or `-h` when
> running from an agent shell. Running `bili-dl` with no positional arguments in
> a non-TTY shell exits with code `1` by design (interactive REPL requires a TTY).

## 2. Cookie Setup & Verification (`cookie.txt` & Netscape)

Bilibili requires an authenticated `SESSDATA` cookie for 1080p+ streams and login
verification. `bili-dl` natively supports **two input formats** and normalizes
both into 7-column Netscape `cookies_bilibili.txt` (`0600`):

1. **HTTP `Cookie` header string (`cookie.txt` / DevTools copy):**
   - Single-line or multi-line `key=value; key2=value2` text (optional `Cookie:`
     or `Set-Cookie:` prefix, UTF-8 BOM, outer quotes, Base64 `=`/`==`, and JSON
     values like `bmg_af_sc={...}` are all handled).
   - Verified by Bilibili signature cookie keys (`SESSDATA`, `bili_jct`,
     `DedeUserID`, `bili_ticket`, `buvid3`, etc.); non-Bilibili cookie strings
     and URLs are rejected.
2. **Netscape HTTP Cookie File (`# Netscape HTTP Cookie File`):**
   - Browser extension exports (Cookie-Editor, Get cookies.txt Locally, etc.).
   - Only rows whose domain column matches `bilibili` are retained; all
     other-site cookies are discarded in memory.

### Importing or Replacing a Cookie File

Use [import-cookie.sh](./scripts/import-cookie.sh) to stage, filter, convert,
and online-verify a user's cookie file (e.g. `~/cookie.txt`) in an isolated temp
directory before installing it into the active cookie directory (with automatic
timestamped `.bak_` backup of any prior `cookies_bilibili.txt`):

```bash
# Default OS cookie dir (~/.config/bili-dl on Linux, ~/Library/Application Support/bili-dl on macOS, %APPDATA%\bili-dl on Windows)
<path/to/this/skill>/scripts/import-cookie.sh /path/to/cookie.txt

# Custom cookie directory + proxy
<path/to/this/skill>/scripts/import-cookie.sh /path/to/cookie.txt /custom/cookie-dir --proxy http://127.0.0.1:7890
```

**Verification:** Look for `[摄取] 已提取 N 条 B 站 Cookie -> cookies_bilibili.txt`
followed by `[OK] Cookie 有效 | 已登录: <uname>` (or `[OK] 本地格式校验通过` when
offline/WAF-limited).

## 3. Download Workflows

### Single URL Download & Visual Progress Bar

Every download visualizes a **4-stage pipeline** (`[1/4 解析视频]` → `[2/4 优选节点]` →
`[3/4 高速下载]` → `[4/4 无损封装]`):
- **Interactive TTY:** live single-line `[████████████░░░░░░░░] 60.1% | 1142.0 MiB / 1901.6 MiB | 25.29 MiB/s | ETA 00:30` bar on `stderr`.
- **Non-TTY / Agent Skill runs:** append `2>&1 | cat` when invoking from a PTY-backed agent shell to receive clean 10% milestone visual bars (`0%`, `10%`, ..., `100%`) instead of 8 Hz `\r` refreshes.

```bash
# Default (--all): best MP4 video + extracted lossless faststart M4A audio
<path/to/this/skill>/scripts/bili-dl-run.sh "https://www.bilibili.com/video/BV1xx411c7mD" 2>&1 | cat

# Audio only (-a / --audio): direct M4A remuxed with -c:a copy -movflags +faststart (foobar2000-ready)
<path/to/this/skill>/scripts/bili-dl-run.sh -a "https://www.bilibili.com/video/BV1xx411c7mD" 2>&1 | cat

# Video only (-v / --video): merged MP4 only
<path/to/this/skill>/scripts/bili-dl-run.sh -v "https://www.bilibili.com/video/BV1xx411c7mD" 2>&1 | cat

# Custom output directories and HTTP or SOCKS5 proxy
<path/to/this/skill>/scripts/bili-dl-run.sh -a \
  --audio-dir "~/Music/bili" \
  --proxy "socks5://127.0.0.1:1080" \
  "https://www.bilibili.com/video/BV1xx411c7mD" 2>&1 | cat
```

### Batch Download & Parallel Acceleration

Create a UTF-8 `.txt` list (one URL per line, `#` for comments) and run:

```bash
# Sequential batch download (default: -j 1)
<path/to/this/skill>/scripts/bili-dl-run.sh --batch-file urls.txt

# Parallel batch download (1-4 workers; -j 2 or -j 3 recommended for playlists)
<path/to/this/skill>/scripts/bili-dl-run.sh -j 2 --batch-file urls.txt
```

### Native Go Multi-Stream Engine

All supported Bilibili URLs (`BV...`, `av...`, `?p=N`, `b23.tv/...`, and Bangumi
`ep...` / `ss...`) execute through the 100% native Go standard-library engine
(no Python or third-party downloader process needed):
1. **Parallel WBI / PGC `playurl` resolution (~0.2–0.3s):** resolves highest unlocked DASH video/audio streams directly in Go.
2. **2-Tier CDN Mirror Sprint:** probes GeoDNS primary + `backup_url` nodes first (~200ms fast path if >= 6 MiB/s), and automatically sweeps 12 official Bilibili UPOS CDN clusters (with bounded concurrency and cached DNS) if the assigned node is throttled or on slow PCDN/MCDN.
3. **32-Stream HTTP/2 × 2 MiB Range Engine:** multiplexes 2 MiB Range chunks across up to 32 concurrent streams, writing directly to pre-sized file offsets via `os.File.WriteAt` with automatic per-chunk backup-mirror failover and built-in `http(s)://` + `socks5://` proxy support.
4. **Parallel Lossless Muxing:** in `--all` mode, MP4 stream copy and M4A `+faststart` remuxing run concurrently directly from the downloaded DASH tracks.

### Managed Static `ffmpeg` Dependency

`bili-dl` reuses `ffmpeg` from its managed user bin directory or `PATH`, and
automatically downloads + SHA-256-verifies a standalone static `ffmpeg` binary on
first run. To explicitly install or update it:

```bash
<path/to/this/skill>/scripts/bili-dl-run.sh --update-deps
```

Optional mirror override when GitHub Releases is slow or blocked:
`BILI_DL_FFMPEG_MIRROR`.

### Default Directories by OS

| OS | Cookie & `config.toml` Dir | Video Output (`--output-dir`) | Audio Output (`--audio-dir`) |
|---|---|---|---|
| Linux | `~/.config/bili-dl` (`$XDG_CONFIG_HOME/bili-dl`) | `~/Downloads/bilibili_videos` | `~/Downloads/bilibili_audio` |
| macOS | `~/Library/Application Support/bili-dl` | `~/Movies/bilibili_videos` | `~/Music/bilibili_audio` |
| Windows | `%APPDATA%\bili-dl` | `~/Videos/bilibili_videos` | `~/Music/bilibili_audio` |

## 4. Operational Nuances (Not Obvious from `--help`)

- **Cached `cookies_bilibili.txt` precedence:** On startup, `EnsureCookie` checks
  `cookies_bilibili.txt` *first*. If an existing `cookies_bilibili.txt` passes
  validation, other `.txt` files in `--cookie-dir` are not re-imported. Always
  use [import-cookie.sh](./scripts/import-cookie.sh) (or the GUI's **导入 Cookie**
  modal) when replacing an existing valid cookie with a newer `cookie.txt`.
- **Single-part per URL by design:** Multi-P videos (`?p=1`, `?p=2`), collections,
  and favorites download only the addressed part. Enumerate each part URL in a
  `--batch-file` when the user wants multiple parts.
- **Explicit direct connection (`proxy = ""`):** Precedence is
  `CLI flags > config.toml > HTTPS_PROXY/HTTP_PROXY > defaults`. Setting
  `proxy = ""` in `config.toml` (or `--proxy ""`) intentionally blocks fallback
  to environment proxy variables. Both `http(s)://` and `socks5://` proxies are
  supported natively in Go.
- **Bounded concurrency (`-j 1..4` / `jobs = 1..4`):** Values above `4` are
  automatically clamped to `4` with staggered worker startup to avoid triggering
  Bilibili HTTP `412` anti-bot rate limits.

## 5. Desktop GUI, Native Folder Picker & Cross-Compiling Windows Executables

- **Launch Desktop Web UI locally:**
  ```bash
  <path/to/this/skill>/scripts/bili-dl-run.sh --gui
  ```
- **Native Folder Picker (`POST /api/pick-dir`):** On Windows (`bili-dl-gui.exe`
  or `bili-dl.exe --gui`), clicking **「选择保存目录...」** on the main Download
  Studio card (or **「浏览...」** inside Settings) invokes the native Win32 COM
  `IFileOpenDialog` (`FOS_PICKFOLDERS`, with `SHBrowseForFolderW` fallback) to
  select and immediately persist the preferred output folder in `config.toml`.
- **Build Windows x64 CLI (`bili-dl.exe`) + Consoleless GUI (`bili-dl-gui.exe`):**
  ```bash
  make build-windows
  ```
  Verify `bili-dl-gui.exe` has the Windows GUI subsystem (`-H=windowsgui`) via
  `file bili-dl-gui.exe` (`PE32+ executable (GUI) x86-64`).

## 6. Modifying the Codebase

Before editing any Go or Web UI code in this repository, read
[architecture-and-dev.md](./references/architecture-and-dev.md) for package
dependency rules, zero-dependency constraints, engineering invariants, test
commands, and global skill registration instructions.
