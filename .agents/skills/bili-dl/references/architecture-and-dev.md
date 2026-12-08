# bili-dl-go Architecture, Invariants & Build Reference

## 1. Hard Constraints & Dependency Direction

- **Go 1.22+** with **zero third-party Go modules** (`go.mod` must never add
  external `require` directives; TOML, CLI parsing, WBI signing, HTTP/2 CDN
  downloading, SOCKS5, Win32 COM folder picker, ANSI/VT, and Web UI are all
  standard-library only with `CGO_ENABLED=0`).
- **Strict one-way package DAG:**
  - `internal/config` is a pure leaf package (constants + `config.Message`).
  - Domain packages (`paths`, `settings`, `cookiesource`, `cookiestore`,
    `toolchain`, `ffmpeg`, `downloader`) are pure logic: they **never** import
    `internal/ui` or `internal/webui` and return structured `*Result` values
    containing `[]config.Message`.
  - `internal/ui` is imported **only** by `internal/cli`.
  - `internal/cli` (`cmd/bili-dl`) and `internal/webui` (`cmd/bili-dl-gui` and
    `bili-dl --gui`) are sibling presentation/controller layers.

## 2. Core Engineering Invariants

1. **Dual-Format Cookie Privacy Invariant (`internal/cookiesource`, `internal/cookiestore`):**
   - Accepts both 7-column Netscape cookie files and HTTP `Cookie` / `Set-Cookie`
     header strings (`key=value; ...`, e.g. `cookie.txt`).
   - 7-column Netscape lines match `bilibili` strictly on column 0 (domain);
     header lines require at least one Bilibili signature cookie name (`SESSDATA`,
     `bili_jct`, `DedeUserID`, `DedeUserID__ckMd5`, `bili_ticket`, `buvid3`,
     `buvid4`, `buvid_fp`, `LIVE_BUVID`) so other-site cookies can never leak
     even if their values mention `bilibili` or `SESSDATA`.
   - Output is always written as 7-column Netscape `# Netscape HTTP Cookie File`
     to `cookies_bilibili.txt` (`0600`) after backing up any existing file to
     `cookies_bilibili.txt.bak_YYYYMMDD_HHMMSS`.
   - If `cookies_bilibili.txt` itself contains raw header cookies, `EnsureCookie`
     normalizes it in-place to Netscape format before validation.
2. **foobar2000 Audio Container Standardization (`internal/ffmpeg`):**
   - `-a` / `all` audio streams run `ffmpeg.RemuxAudioToM4A` (`-c:a copy -movflags +faststart`, atomic temp file); progressive MP4 fallbacks use `ExtractAudio` or `RepairAudioContainer`.
   - `MuxVideoAudio` merges DASH video + audio with `-c copy` via an atomic temp file (overlapping concurrently with `RemuxAudioToM4A` in `all` mode).
3. **Pure Native Go Multi-Stream Engine (`internal/downloader`):**
   - `wbi.go`: pure-stdlib Bilibili WBI MD5 signer (with 30-min key cache), `b23.tv` redirect + `?p=N` parser, Bangumi PGC (`ep`/`ss`) episode resolver, parallel `nav` + `view` + `playurl` resolution (~0.2–0.3s), and cross-platform filename sanitizer.
   - `turbo.go`: 2-tier bounded-concurrency CDN mirror racer (`BaseURL`/`BackupURL` fast path + 12 UPOS mirrors rescue path) and 32-stream HTTP/2 × 2 MiB Range downloader writing directly via `os.File.WriteAt` with per-chunk mirror failover.
   - `socks5.go`: pure-stdlib HTTP/2 transport builder with RFC 1928/1929 `socks5://` dialer and cached/retried DNS lookup to prevent resolver storms.
   - `progress.go`: 4-stage `ProgressEvent` telemetry (`resolve` → `cdn` → `download` → `mux`) and Unicode block bar formatter consumed by `cli.NewCLIProgressReporter` (live TTY `\r\x1b[K` bar vs. 10% non-TTY milestones) and `webui` SSE 4-step stepper.
   - `downloader.go`: top-level `Download` entrypoint delegating directly to `runNativeDownload`.
4. **Loopback Desktop Web UI, Native Folder Picker & Cookie Reuse (`internal/webui`, `internal/cookiestore`):**
   - Binds `127.0.0.1:0` only, enforces loopback `Host` header check, exchanges launch token into an `HttpOnly; SameSite=Strict` session cookie, requires `X-Bili-CSRF: 1` on `POST /api/*`, sets `CREATE_NO_WINDOW` on Windows child processes, and auto-exits after all SSE windows close and jobs finish.
   - `picker_windows.go` (`//go:build windows`): pure-stdlib `ole32.dll` / `shell32.dll` COM `IFileOpenDialog` (`FOS_PICKFOLDERS | FOS_FORCEFILESYSTEM | FOS_PATHMUSTEXIST | FOS_NOCHANGEDIR`) with `SHBrowseForFolderW` fallback, exposed via `webui.PickDirFn` and `POST /api/pick-dir` (supporting both immediate `persist: true` quick-save on the Download Studio card and `persist: false` browse inside Settings). `picker_other.go` supports macOS `osascript` and Linux `zenity`/`kdialog`.
   - `EnsureCookie` threads `Uname` directly in `EnsureResult` (single `nav` probe), and `Server` caches verified cookie state keyed by `(cookiePath, mtime, size)` for 5 minutes so starting downloads incurs zero redundant `api.bilibili.com` round-trips.
   - Batch worker count (`-j` / `--jobs`, `config.toml` `jobs`, Web UI Settings) is clamped to `[1, 4]` with staggered worker launches.

## 3. Verification & Build Checklist

Run all checks after any code modification:

```bash
gofmt -s -w cmd internal
make lint                          # go vet ./... && gofmt check
GOOS=windows GOARCH=amd64 go vet ./...
go test -race -cover ./...
make build                         # native ./bili-dl
make build-gui                     # native ./bili-dl-gui
make build-windows                 # Windows x64: ./bili-dl.exe + ./bili-dl-gui.exe (-H=windowsgui)
```

## 4. Using This Skill Globally Across All Workspaces

Inside this repository, Antigravity discovers `.agents/skills/bili-dl/SKILL.md`
automatically. To make `bili-dl` available in **every** workspace on this machine,
register the repository's `.agents/skills` directory in `~/.gemini/config/skills.json`:

```json
{
  "entries": [
    {
      "path": "/path/to/bili-dl-go/.agents/skills"
    }
  ]
}
```
