# bili-dl-go Architecture, Invariants & Build Reference

## 1. Hard Constraints & Dependency Direction

- **Go 1.22+** with **zero third-party Go modules** (`go.mod` must never add
  external `require` directives; TOML, CLI parsing, ANSI/VT, and Web UI are all
  standard-library only).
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
   - Both `-a` (direct audio) and `--all` (extracted audio) pass through
     `ffmpeg.RepairAudioContainer` (`-c:a copy -movflags +faststart`, UUID temp
     file, `>= 0.5` size-ratio sanity check).
3. **Windows CJK Filename Compatibility (`internal/downloader`):**
   - Decodes non-UTF-8 `CP_ACP` subprocess bytes via Win32 `MultiByteToWideChar`
     on Windows so predicted filenames match UTF-16 filesystem entries.
4. **Loopback Desktop Web UI Security (`internal/webui`):**
   - Binds `127.0.0.1:0` only, enforces loopback `Host` header check, exchanges
     launch token into an `HttpOnly; SameSite=Strict` session cookie, requires
     `X-Bili-CSRF: 1` on `POST /api/*`, sets `CREATE_NO_WINDOW` on Windows child
     processes, and auto-exits after all SSE windows close and jobs finish.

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
