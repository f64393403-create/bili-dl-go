# Security Policy

## Supported Versions

| Version | Supported |
|---|---|
| `0.3.x` | Yes |
| `< 0.3.0` | No |

## Security Model & Guarantees

`bili-dl` handles user Bilibili session cookies and runs an optional local
Desktop Web UI, so security boundaries are enforced by design:

1. **Zero Supply-Chain Go Dependencies:** Built with `CGO_ENABLED=0` and zero
   third-party Go modules in `go.mod`.
2. **Cookie Domain Isolation:** Imported cookie files or clipboard headers retain
   only Bilibili cookie entries in memory; non-Bilibili cookies are discarded
   immediately. `cookies_bilibili.txt` and timestamped backups are written with
   `0600` permissions.
3. **Pinned SHA-256 Binary Verification:** Auto-bootstrapped static `ffmpeg`
   archives are verified against immutable SHA-256 digests compiled into
   `internal/toolchain` before atomic installation; mismatched files are deleted.
4. **Loopback Desktop Web UI Protection:** `bili-dl --gui` / `bili-dl-gui` binds
   exclusively to `127.0.0.1:0`, rejects non-loopback `Host` headers (preventing
   DNS rebinding), authenticates clients with a 128-bit CSPRNG token exchanged
   into an `HttpOnly; SameSite=Strict` cookie, and requires `X-Bili-CSRF: 1` on
   all `POST /api/*` requests.

## Reporting a Vulnerability

Please **do not** open a public GitHub issue for suspected security
vulnerabilities (such as localhost CSRF/DNS-rebinding bypasses, cookie leakage,
path traversal, or checksum verification flaws).

Instead, report vulnerabilities privately via
[GitHub Private Vulnerability Reporting](https://github.com/f64393403-create/bili-dl-go/security/advisories/new).
Include reproduction steps, affected OS/version, and impact details. We aim to
acknowledge reports within 72 hours and coordinate a fix and release advisory.
