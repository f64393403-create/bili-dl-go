# PowerShell launcher for the bili-dl skill on Windows.
# Runs an up-to-date bili-dl.exe from the repository (rebuilding if sources are
# newer) or falls back to bili-dl.exe on PATH.
$ErrorActionPreference = "Stop"

if ($env:BILI_DL_BIN -and (Test-Path $env:BILI_DL_BIN)) {
    & $env:BILI_DL_BIN @args
    exit $LASTEXITCODE
}

$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Definition
$RepoRoot = $env:BILI_DL_REPO
if (-not $RepoRoot) {
    $Candidate = Join-Path $ScriptDir "..\..\..\.."
    if (Test-Path (Join-Path $Candidate "go.mod")) {
        $RepoRoot = (Resolve-Path $Candidate).Path
    }
}

if ($RepoRoot -and (Test-Path (Join-Path $RepoRoot "go.mod"))) {
    $Bin = Join-Path $RepoRoot "bili-dl.exe"
    $GoCmd = Get-Command go -ErrorAction SilentlyContinue
    if ($GoCmd) {
        $NeedsBuild = -not (Test-Path $Bin)
        if (-not $NeedsBuild) {
            $BinTime = (Get-Item $Bin).LastWriteTimeUtc
            $Newer = Get-ChildItem -Path (Join-Path $RepoRoot "cmd"), (Join-Path $RepoRoot "internal") -Recurse -File |
                Where-Object { $_.LastWriteTimeUtc -gt $BinTime } |
                Select-Object -First 1
            if ($Newer) { $NeedsBuild = $true }
        }
        if ($NeedsBuild) {
            Push-Location $RepoRoot
            try {
                & go build -trimpath -ldflags="-s -w" -o $Bin .\cmd\bili-dl
                if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            } finally {
                Pop-Location
            }
        }
    }
    if (Test-Path $Bin) {
        & $Bin @args
        exit $LASTEXITCODE
    }
}

$PathBin = Get-Command bili-dl -ErrorAction SilentlyContinue
if ($PathBin) {
    & $PathBin.Source @args
    exit $LASTEXITCODE
}

Write-Error "bili-dl.exe not found and Go toolchain unavailable to build from source."
exit 1
