# Local release packaging for agentsbb CLI + rc-hub (+ optional xuangene CLI).
#
# Local only: no git tag/push, no GitHub API. The official release train stays
# the tag-triggered workflow `.github/workflows/agentsbb-release.yml` (since
# v2.0.0 a single GitHub Release with 30 assets: agentsbb 10 + legacy aliases
# 10 + SHA256SUMS + xuangene 9 from the called xuangene-release.yml).
# The sidecar bridge SEA cannot be cross-built, so agentsbb/bridge/rc-hub are
# produced for the host platform only; xuangene 6-platform archives are delegated
# to xuangene/scripts/kf_package_cli.ps1 and need -PrebuiltDir + -ReleaseBase.
# Transitional clawmessenger-* legacy aliases are CI-only, not produced here.
# The site mirror of a release (v2.0.0 transitional, not CI) is done directly
# with kf_package_cli.ps1 -MirrorFrom <flat-9-assets> -MirrorDir D:\multica-releases\cli
# -SiteBase https://www.xuangene.com/api/kf/cli/releases.
#
# Examples:
#   powershell -File script\release.ps1 -SkipXuangene
#   powershell -File script\release.ps1 -Version 2.0.0 -SkipXuangene
#   powershell -File script\release.ps1 -Version 2.0.0 -ReleaseBase https://api.github.com/repos/clawmessenger/agentsbb-cli/releases -PrebuiltDir <dir>
#   powershell -File script\release.ps1 -Version 2.0.0 -ReleaseBase https://www.xuangene.com/api/kf/cli/releases -PrebuiltDir <dir> -ReleasesDir <dir> -Publish
param(
    [string]$Version,
    [string]$Platform,
    [string]$OutDir,
    [string]$ReleaseBase,
    [string]$PrebuiltDir,
    [string]$ReleasesDir,
    [switch]$Publish,
    [switch]$SkipXuangene
)

$RepoRoot = Split-Path -Parent $PSScriptRoot

$Targets = @{
    "windows-x64"  = @{ GOOS = "windows"; GOARCH = "amd64"; Artifact = "agentsbb-windows-x64.exe" }
    "linux-x64"    = @{ GOOS = "linux";   GOARCH = "amd64"; Artifact = "agentsbb-linux-x64" }
    "linux-arm64"  = @{ GOOS = "linux";   GOARCH = "arm64"; Artifact = "agentsbb-linux-arm64" }
    "darwin-arm64" = @{ GOOS = "darwin";  GOARCH = "arm64"; Artifact = "agentsbb-darwin-arm64" }
}

function Get-HostPlatform {
    $arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
    if ($env:OS -eq "Windows_NT") {
        if ($arch -eq "arm64") { return "windows-arm64" }
        return "windows-x64"
    }
    if ($IsMacOS) { return "darwin-arm64" }
    if ($arch -eq "arm64") { return "linux-arm64" }
    return "linux-x64"
}

function Invoke-Native {
    param([string]$File, [string[]]$Arguments, [string]$WorkDir)
    $oldEap = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    Push-Location $WorkDir
    try {
        & $File @Arguments
        $code = $LASTEXITCODE
    } finally {
        Pop-Location
        $ErrorActionPreference = $oldEap
    }
    if ($code -ne 0) { throw "command failed (exit $code): $File $($Arguments -join ' ')" }
}

function Invoke-Capture {
    param([string]$File, [string[]]$Arguments)
    $out = [IO.Path]::GetTempFileName()
    $err = [IO.Path]::GetTempFileName()
    $oldEap = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    try {
        & $File @Arguments > $out 2> $err
        $code = $LASTEXITCODE
        $stdout = [IO.File]::ReadAllText($out)
    } finally {
        $ErrorActionPreference = $oldEap
        Remove-Item -LiteralPath $out, $err -Force -ErrorAction SilentlyContinue
    }
    return @{ ExitCode = $code; StdOut = $stdout }
}

# --- inputs ------------------------------------------------------------------
if ([string]::IsNullOrWhiteSpace($Version)) {
    $oldEap = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    $tag = (& git -C $RepoRoot describe --tags --abbrev=0 2>$null | Select-Object -First 1)
    $ErrorActionPreference = $oldEap
    if ([string]::IsNullOrWhiteSpace($tag) -or $tag -notmatch '^agentsbb-v(\d+\.\d+\.\d+)$') {
        throw "cannot derive X.Y.Z from latest tag '$tag'; pass -Version X.Y.Z"
    }
    $Version = $Matches[1]
}
$Version = $Version.TrimStart("v")
if ($Version -notmatch '^\d+\.\d+\.\d+$') { throw "invalid -Version '$Version' (want X.Y.Z)" }

$HostPlatform = Get-HostPlatform
if ([string]::IsNullOrWhiteSpace($Platform)) { $Platform = $HostPlatform }
if (-not $Targets.ContainsKey($Platform)) {
    throw "unsupported -Platform '$Platform'; supported: $($Targets.Keys -join ', ')"
}
if ($Platform -ne $HostPlatform) {
    throw "local packaging builds only the host platform ($HostPlatform); the sidecar bridge SEA cannot be cross-built. Use the release workflow (CI) for $Platform."
}
$Target = $Targets[$Platform]
$Ext = if ($Platform -like "windows-*") { ".exe" } else { "" }

if ($SkipXuangene -and ($Publish -or -not [string]::IsNullOrWhiteSpace($ReleasesDir))) {
    throw "-SkipXuangene cannot be combined with -Publish or -ReleasesDir (those are xuangene options)"
}

if ([string]::IsNullOrWhiteSpace($OutDir)) { $OutDir = Join-Path $RepoRoot (Join-Path "dist\release" $Version) }
New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
$OutDir = (Resolve-Path -LiteralPath $OutDir).Path

$ErrorActionPreference = "Stop"

# --- sidecar bridge + agentsbb CLI ------------------------------------------
Write-Host "Building sidecar bridge ($HostPlatform) ..."
Invoke-Native "pnpm" @("--filter", "@quukk/agentsbb-sidecar", "build:bridge") $RepoRoot
$BridgeName = "agentsbb-rongcloud-bridge$Ext"
$BridgePath = Join-Path $RepoRoot (Join-Path "packages\agentsbb-sidecar\dist" $BridgeName)
if (-not (Test-Path -LiteralPath $BridgePath)) { throw "bridge build produced no $BridgePath" }
Copy-Item -LiteralPath $BridgePath -Destination (Join-Path $OutDir $BridgeName) -Force

$BlobDir = Join-Path $RepoRoot "server\cmd\agentsbb\bridgeblobs"
New-Item -ItemType Directory -Force -Path $BlobDir | Out-Null
Copy-Item -LiteralPath $BridgePath -Destination (Join-Path $BlobDir "agentsbb-rongcloud-bridge.bin") -Force

$oldEap = $ErrorActionPreference
$ErrorActionPreference = "Continue"
$Commit = (& git -C $RepoRoot rev-parse HEAD | Select-Object -First 1).Trim()
$ErrorActionPreference = $oldEap
if ([string]::IsNullOrWhiteSpace($Commit)) { throw "git rev-parse HEAD failed; cannot stamp main.commit" }
$BuiltAt = [DateTime]::UtcNow.ToString("yyyy-MM-ddTHH:mm:ssZ")

Write-Host "Building agentsbb CLI $Version ($Platform) ..."
$Artifact = Join-Path $OutDir $Target.Artifact
$SavedEnv = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; CGO_ENABLED = $env:CGO_ENABLED }
try {
    $env:GOOS = $Target.GOOS
    $env:GOARCH = $Target.GOARCH
    $env:CGO_ENABLED = "0"
    $Ldflags = "-s -w -X main.version=$Version -X main.commit=$Commit -X main.date=$BuiltAt -X main.embeddedBridgeVersion=$Version"
    Invoke-Native "go" @("build", "-buildvcs=false", "-tags", "agentsbb_embed_bridge", "-ldflags=$Ldflags", "-o", $Artifact, "./cmd/agentsbb") (Join-Path $RepoRoot "server")
} finally {
    $env:GOOS = $SavedEnv.GOOS
    $env:GOARCH = $SavedEnv.GOARCH
    $env:CGO_ENABLED = $SavedEnv.CGO_ENABLED
}

# Same gates as agentsbb-release.yml: --version equals the tag, doctor keeps the sidecar check.
$verRes = Invoke-Capture -File $Artifact -Arguments @("--version")
$Actual = (($verRes.StdOut -split "`r?`n") | Where-Object { $_ -match '^\d+\.\d+\.\d+$' } | Select-Object -Last 1)
if ($verRes.ExitCode -ne 0 -or $Actual -ne $Version) {
    throw "--version gate failed: exit=$($verRes.ExitCode) actual='$Actual' expected='$Version'"
}
$GateCache = Join-Path $RepoRoot (Join-Path "tmp" ("release-gate-" + [guid]::NewGuid().ToString("N")))
$oldGateCache = $env:AGENTSBB_BRIDGE_CACHE_DIR
$docRes = $null
try {
    New-Item -ItemType Directory -Force -Path $GateCache | Out-Null
    # Isolated extraction cache: some local AV/EDR setups block a SEA bridge run
    # from %LOCALAPPDATA%; CI keeps the default cache.
    $env:AGENTSBB_BRIDGE_CACHE_DIR = $GateCache
    $docRes = Invoke-Capture -File $Artifact -Arguments @("doctor")
} finally {
    if ($null -eq $oldGateCache) { Remove-Item Env:\AGENTSBB_BRIDGE_CACHE_DIR -ErrorAction SilentlyContinue }
    else { $env:AGENTSBB_BRIDGE_CACHE_DIR = $oldGateCache }
    Remove-Item -LiteralPath $GateCache -Recurse -Force -ErrorAction SilentlyContinue
}
if ($docRes.ExitCode -ne 0 -or $docRes.StdOut -notmatch 'rongcloud bridge: ok') {
    throw "doctor gate failed: exit=$($docRes.ExitCode) (want 'rongcloud bridge: ok')"
}

# --- rc-hub ------------------------------------------------------------------
Write-Host "Building agentsbb-rc-hub $Version ($Platform) ..."
$HubPath = Join-Path $OutDir "agentsbb-rc-hub$Ext"
$SavedEnv = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; CGO_ENABLED = $env:CGO_ENABLED }
try {
    $env:GOOS = $Target.GOOS
    $env:GOARCH = $Target.GOARCH
    $env:CGO_ENABLED = "0"
    Invoke-Native "go" @("build", "-buildvcs=false", "-trimpath", "-ldflags=-s -w -X main.version=$Version", "-o", $HubPath, "./cmd/agentsbb-rc-hub") (Join-Path $RepoRoot "server")
} finally {
    $env:GOOS = $SavedEnv.GOOS
    $env:GOARCH = $SavedEnv.GOARCH
    $env:CGO_ENABLED = $SavedEnv.CGO_ENABLED
}

# --- daemon script bundles (same names/content as the release workflow) ----
$WinScripts = @("agentsbb-daemon.ps1", "agentsbb-daemon.cmd", "clawmessenger-daemon.ps1", "clawmessenger-daemon.cmd") |
    ForEach-Object { Join-Path $RepoRoot (Join-Path "packages\agentsbb-sidecar\scripts\win" $_) }
foreach ($f in $WinScripts) { if (-not (Test-Path -LiteralPath $f)) { throw "missing daemon script $f" } }
Compress-Archive -Path $WinScripts -DestinationPath (Join-Path $OutDir "agentsbb-windows-x64-daemon-scripts.zip") -Force

$LinuxDir = Join-Path $RepoRoot "packages\agentsbb-sidecar\scripts\linux"
$LinuxTar = Join-Path $OutDir "agentsbb-linux-daemon-scripts.tar.gz"
Invoke-Native "tar" @("-czf", $LinuxTar, "-C", $LinuxDir, "agentsbb-daemon.sh", "clawmessenger-daemon.sh") $RepoRoot

# --- SHA256SUMS (sha256sum format, LF, ASCII no BOM) ------------------------
$Lines = @()
Get-ChildItem -LiteralPath $OutDir -File | Where-Object { $_.Name -ne "SHA256SUMS" } | Sort-Object Name | ForEach-Object {
    $Hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $_.FullName).Hash.ToLowerInvariant()
    $Lines += "$Hash  $($_.Name)"
}
[IO.File]::WriteAllText((Join-Path $OutDir "SHA256SUMS"), (($Lines -join "`n") + "`n"), [Text.Encoding]::ASCII)

Write-Host "agentsbb artifacts: $OutDir"

# --- xuangene CLI archives (delegated to xuangene/scripts/kf_package_cli.ps1) -
if (-not $SkipXuangene) {
    $Base = if (-not [string]::IsNullOrWhiteSpace($ReleaseBase)) { $ReleaseBase } else { $env:XUANGENE_RELEASE_BASE }
    if ([string]::IsNullOrWhiteSpace($Base)) {
        throw "xuangene packaging needs -ReleaseBase (or XUANGENE_RELEASE_BASE); pass -SkipXuangene to build agentsbb/rc-hub only"
    }
    if ([string]::IsNullOrWhiteSpace($PrebuiltDir)) {
        throw "xuangene packaging needs -PrebuiltDir with hub-<os>-<arch> and bridge-<os>-<arch> dirs for 4 rc-hub platforms (bridges cannot be cross-built locally); pass -SkipXuangene to build agentsbb/rc-hub only"
    }
    $PkgArgs = @{
        Version     = "v$Version"
        ReleaseBase = $Base
        PrebuiltDir = $PrebuiltDir
    }
    if (-not [string]::IsNullOrWhiteSpace($ReleasesDir)) { $PkgArgs.ReleasesDir = $ReleasesDir }
    if ($Publish) { $PkgArgs.Publish = $true }
    $Pkg = Join-Path $RepoRoot "xuangene\scripts\kf_package_cli.ps1"
    $oldEap = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    try {
        & $Pkg @PkgArgs
        $pkgCode = $?
    } finally {
        $ErrorActionPreference = $oldEap
    }
    if (-not $pkgCode) { throw "xuangene packaging failed (xuangene/scripts/kf_package_cli.ps1)" }
    Write-Host "xuangene archives: $(Join-Path $RepoRoot (Join-Path 'xuangene\dist\kf-release' ('v' + $Version)))"
}
