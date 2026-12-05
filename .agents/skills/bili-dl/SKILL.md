---
name: bili-dl
description: >-
  Download Bilibili (bilibili.com / BV...) videos and lossless foobar2000-ready
  M4A audio, run sequential batch downloads, import and verify Bilibili login
  cookies (both Netscape format and semicolon-delimited HTTP Cookie header
  strings such as cookie.txt), manage standalone yt-dlp/ffmpeg binaries, launch
  the desktop Web UI, or build/test/cross-compile the bili-dl-go codebase
  (including consoleless Windows bili-dl-gui.exe). Use whenever the user shares
  a Bilibili URL, asks to download Bilibili video/audio, configures Bilibili
  cookies, or works on bili-dl / bili-dl-gui.
---

# bili-dl Skill

Operate and build `bili-dl` — the zero-dependency Go Bilibili video/audio
downloader and embedded desktop Web UI around auto-managed `yt-dlp` and `ffmpeg`.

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

Bilibili requires an authenticated `SESSDATA` cookie for 1080p streams and login
verification. `bili-dl` natively supports **two input formats** and normalizes
both into 7-column Netscape `cookies_bilibili.txt` (`0600`) for `yt-dlp`:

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

### Single URL Download

```bash
# Default (--all): best MP4 video + extracted lossless faststart M4A audio
<path/to/this/skill>/scripts/bili-dl-run.sh "https://www.bilibili.com/video/BV1xx411c7mD"

# Audio only (-a / --audio): direct M4A remuxed with -c:a copy -movflags +faststart (foobar2000-ready)
<path/to/this/skill>/scripts/bili-dl-run.sh -a "https://www.bilibili.com/video/BV1xx411c7mD"

# Video only (-v / --video): merged MP4 only
<path/to/this/skill>/scripts/bili-dl-run.sh -v "https://www.bilibili.com/video/BV1xx411c7mD"

# Custom output directories and proxy
<path/to/this/skill>/scripts/bili-dl-run.sh -a \
  --audio-dir "~/Music/bili" \
  --proxy "http://127.0.0.1:7890" \
  "https://www.bilibili.com/video/BV1xx411c7mD"
```

### Batch Download & Parallel Acceleration

Create a UTF-8 `.txt` list (one URL per line, `#` for comments) and run:

```bash
# Sequential batch download (default: -j 1)
<path/to/this/skill>/scripts/bili-dl-run.sh --batch-file urls.txt

# Parallel batch download (1-4 workers; -j 2 or -j 3 recommended for playlists)
<path/to/this/skill>/scripts/bili-dl-run.sh -j 2 --batch-file urls.txt
```

### Transfer Speed & Optional `aria2c` Multi-Connection Acceleration

- **Built-in acceleration (always active):** `bili-dl` runs `yt-dlp` in a
  **single pass** (`--print-to-file`), fetches up to **4 concurrent fragments**,
  and uses **64 KiB buffers + 10 MiB ranged HTTP chunks** (`--http-chunk-size 10M`)
  to defeat Bilibili CDN mid-stream per-GET throttling.
- **Optional `aria2c` turbo mode:** If `aria2c` is installed on `PATH` (and the
  active proxy is not `socks5://`), `bili-dl` automatically enables
  `--downloader aria2c` (`-x 8 -s 8 -k 1M --file-allocation=none`) to split
  each DASH `.m4s` stream across **8 parallel HTTP Range connections**. To
  maximize download speed on slow CDN routes, install `aria2` (`apt install aria2`
  / `brew install aria2` / `winget install aria2.aria2`) and `bili-dl` will pick
  it up automatically.

### Managed `yt-dlp` & `ffmpeg` Dependencies

`bili-dl` reuses `yt-dlp`/`ffmpeg` from its managed user bin directory or `PATH`,
and automatically downloads + SHA-256-verifies standalone binaries on first run.
To explicitly install or update them:

```bash
<path/to/this/skill>/scripts/bili-dl-run.sh --update-deps
```

Optional mirror overrides when GitHub Releases is slow or blocked:
`BILI_DL_YTDLP_MIRROR` and `BILI_DL_FFMPEG_MIRROR`.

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
- **Single-part (`--no-playlist`) by design:** Multi-P videos (`?p=1`, `?p=2`),
  collections, and favorites download only the addressed part. Enumerate each
  part URL in a `--batch-file` when the user wants multiple parts.
- **Explicit direct connection (`proxy = ""`):** Precedence is
  `CLI flags > config.toml > HTTPS_PROXY/HTTP_PROXY > defaults`. Setting
  `proxy = ""` in `config.toml` (or `--proxy ""`) intentionally blocks fallback
  to environment proxy variables. Note that `socks5://` proxies automatically
  bypass `aria2c` (which lacks SOCKS5 support) and use `yt-dlp`'s native ranged
  downloader.
- **Bounded concurrency (`-j 1..4` / `jobs = 1..4`):** Values above `4` are
  automatically clamped to `4` with staggered worker startup to avoid triggering
  Bilibili HTTP `412` anti-bot rate limits.
- **Artifact-over-exit-code success:** `bili-dl` treats output file existence on
  disk as ground truth and downgrades non-zero `yt-dlp` exit codes to warnings.

## 5. Desktop GUI & Cross-Compiling Windows Executables

- **Launch Desktop Web UI locally:**
  ```bash
  <path/to/this/skill>/scripts/bili-dl-run.sh --gui
  ```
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
