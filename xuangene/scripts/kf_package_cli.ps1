#!/usr/bin/env pwsh
# KF CLI packaging — strict, release-ready builds for the xuangene fork.
#
# Unlike scripts/package-cli.ps1 (official):
#   - -Version is MANDATORY and must match ^v\d+\.\d+\.\d+(\.\d+)?$ — no
#     `git describe` fallback, so a degraded version like "cad41839-dirty"
#     (hash from a tag-less repo + dirty tree) can never ship again.
#   - -ReleaseBase is MANDATORY. It is baked into the binary via ldflags so the
#     daemon / xuangene CLI can self-update from the KF self-hosted channel
#     without per-machine env configuration. It is also used to generate the
#     latest.json manifest (browser_download_url) for the server endpoints.
#     Publishing from a public non-https base is refused: v1.1.5 shipped
#     http://113.249.120.24:8981/... and every client downloaded its own binary
#     over plaintext http. Private/loopback http stays allowed for integration.
#   - Archive names drop the leading "v" and match the daemon updater's asset
#     template (xuangene-cli-<ver>-<os>-<arch>.zip for windows,
#     .tar.gz for linux/darwin, see releaseAssetCandidates + releaseArchiveExtension
#     in xuangene/internal/cli/update.go), so the self-hosted update channel can
#     consume these archives without daemon-side changes.
#   - Emits a GoReleaser-format checksums.txt ("<sha256>  <file>", lowercase
#     hex) — the updater's SHA-256 verification is mandatory and fails closed
#     without it.
#   - Emits latest.json (GitHub-Release-shaped manifest) for the KF release
#     hosting endpoints (tmp/问题/202609/daemon-cli发布打包升级方案.md T2.1).
#   - Emits manifest.json (static artifact list, design §13.7): bare file names
#     + the sha256 already computed for checksums.txt, so a machine with no CLI
#     can install one. Consumed by the 犇马 workbench service and by
#     `xuangene update --manifest`.
#
# Usage:
#   .\xuangene\scripts\kf_package_cli.ps1 -Version v2.0.0 -ReleaseBase https://<server>/api/kf/cli/releases
#   .\xuangene\scripts\kf_package_cli.ps1 -Version v2.0.0 -ReleaseBase http://localhost:8080/api/kf/cli/releases
#   .\xuangene\scripts\kf_package_cli.ps1 -Version v2.0.0 -ReleaseBase <url> -ReleasesDir <dir> -Publish
#   (-ReleasesDir > KF_CLI_RELEASES_DIR env > <module>/.env; -Publish only)
#
# Output: xuangene\dist\kf-release\<version>\  (windows zip + linux/darwin tar.gz + checksums.txt + manifest.json + latest.json)
# Platforms: windows/amd64, windows/arm64, linux/amd64, linux/arm64, darwin/amd64, darwin/arm64
# Publish (-Publish): copies the whole <version>\ dir to KF_CLI_RELEASES_DIR and
# overwrites the root latest.json as the "latest" pointer. Version directories
# are immutable; the script refuses to overwrite an existing target directory.

param(
    [Parameter(Mandatory = $true, ParameterSetName = "Package")]
    [string]$Version,
    [Parameter(Mandatory = $true, ParameterSetName = "Package")]
    [string]$ReleaseBase,
    [Parameter(ParameterSetName = "Package")]
    [string]$ReleasesDir,
    [Parameter(ParameterSetName = "Package")]
    [string]$PrebuiltDir,
    [Parameter(ParameterSetName = "Package")]
    [switch]$Publish,
    [Parameter(Mandatory = $true, ParameterSetName = "Mirror")]
    [string]$MirrorFrom,
    [Parameter(Mandatory = $true, ParameterSetName = "Mirror")]
    [string]$MirrorDir,
    [Parameter(Mandatory = $true, ParameterSetName = "Mirror")]
    [string]$SiteBase
)

$IsMirrorMode = $PSBoundParameters.ContainsKey("MirrorFrom") -or
    $PSBoundParameters.ContainsKey("MirrorDir") -or $PSBoundParameters.ContainsKey("SiteBase")

$RcHubPlatforms = @("windows-amd64", "linux-amd64", "linux-arm64", "darwin-arm64")

function Get-KfPrebuiltFile {
    param([string]$Kind, [string]$TargetGOOS, [string]$TargetGOARCH, [string]$FileName)
    if ([string]::IsNullOrWhiteSpace($PrebuiltDir)) {
        throw "PrebuiltDir is required: pass -PrebuiltDir with hub-<os>-<arch> and bridge-<os>-<arch> artifact dirs."
    }
    $Dir = Join-Path $PrebuiltDir "$Kind-$TargetGOOS-$TargetGOARCH"
    $Path = Join-Path $Dir $FileName
    if (-not (Test-Path -LiteralPath $Path)) {
        throw "Missing prebuilt $Kind binary for $TargetGOOS/$TargetGOARCH (${Path})"
    }
    return (Resolve-Path -LiteralPath $Path).Path
}

$ErrorActionPreference = "Stop"

# --- publish directory helper ---------------------------------------------------
function Resolve-KfReleasesDir {
    $Value = $null
    if (-not [string]::IsNullOrWhiteSpace($ReleasesDir)) {
        $Value = $ReleasesDir
    } elseif (-not [string]::IsNullOrWhiteSpace($env:KF_CLI_RELEASES_DIR)) {
        $Value = $env:KF_CLI_RELEASES_DIR
    } else {
        $EnvPath = Join-Path $ModuleRoot ".env"
        if (Test-Path -LiteralPath $EnvPath) {
            foreach ($Line in (Get-Content -LiteralPath $EnvPath)) {
                if ($Line -match '^\s*KF_CLI_RELEASES_DIR=(.+?)\s*$') {
                    $Value = $matches[1].Trim().Trim('"''')
                    break
                }
            }
        }
    }
    if ([string]::IsNullOrWhiteSpace($Value)) {
        throw @"
KF_CLI_RELEASES_DIR is not configured. Pass -ReleasesDir, set KF_CLI_RELEASES_DIR, or add it to $ModuleRoot\.env:
  Copy-Item -Recurse dist\kf-release\<version>\ <releases-dir>\<version>\
  Copy-Item dist\kf-release\<version>\latest.json <releases-dir>\latest.json
"@
    }
    # Resolve relative paths from the xuangene module root.
    if (-not [System.IO.Path]::IsPathRooted($Value)) {
        $Value = Join-Path $ModuleRoot $Value
    }
    if (-not (Test-Path -LiteralPath $Value)) {
        throw "KF_CLI_RELEASES_DIR does not exist: $Value"
    }
    return (Resolve-Path -LiteralPath $Value).Path
}

# --- version gate ------------------------------------------------------------
# Case-sensitive: official tags are lowercase-v. Four segments = KF build on an
# official baseline (v0.4.37.1); three segments pass too for parity with
# official releases.
if (-not $IsMirrorMode -and $Version -cnotmatch '^v\d+\.\d+\.\d+(\.\d+)?$') {
    throw @"
Invalid -Version '$Version'. Must match ^v\d+\.\d+\.\d+(\.\d+)?$
Examples: v0.4.37.1 (official 0.4.37 baseline + KF build 1), v0.1.0 (plain semver).
Lowercase 'v' is required. There is no git-describe fallback by design.
"@
}

# --- monotonic version guard ---------------------------------------------------
# Rejects re-releasing or rolling back a tag already present under
# dist\kf-release\. Immutable publishing: a tag always maps to one set of
# bytes + one checksum; a bad build is fixed by cutting a higher version, never
# by overwriting. This is the SOFT check (same machine, same dist tree); the
# server-side release registry (plan T2.3) is the authoritative one.
# Note: numeric compare, not string compare — "v0.0.10" must beat "v0.0.9".
function Convert-VersionToArray {
    param([string]$Ver)
    return ($Ver.TrimStart("v") -split '\.' | ForEach-Object { [int]$_ })
}

function Compare-KfVersion {
    # Returns 1 if $A > $B, -1 if $A < $B, 0 if equal.
    param([string]$A, [string]$B)
    $Va = @(Convert-VersionToArray $A)
    $Vb = @(Convert-VersionToArray $B)
    $Len = [Math]::Max($Va.Count, $Vb.Count)
    for ($i = 0; $i -lt $Len; $i++) {
        $xa = if ($i -lt $Va.Count) { $Va[$i] } else { 0 }
        $xb = if ($i -lt $Vb.Count) { $Vb[$i] } else { 0 }
        if ($xa -gt $xb) { return 1 }
        if ($xa -lt $xb) { return -1 }
    }
    return 0
}

function Get-KfMirrorVersion {
    param([string]$Tag)
    $Value = $Tag.Trim()
    if ($Value -notmatch '^(?:agentsbb-v|v)(\d+\.\d+\.\d+(?:\.\d+)?)$') {
        throw "Invalid mirror version tag '$Tag'. Expected agentsbb-vX.Y.Z or vX.Y.Z."
    }
    return $Matches[1]
}

function Invoke-KfMirror {
    if (-not (Test-Path -LiteralPath $MirrorFrom -PathType Container)) {
        throw "MirrorFrom directory does not exist: $MirrorFrom"
    }
    if (-not (Test-Path -LiteralPath $MirrorDir -PathType Container)) {
        New-Item -ItemType Directory -Force -Path $MirrorDir | Out-Null
    }
    $SiteBaseClean = $SiteBase.Trim().TrimEnd("/")
    if ([string]::IsNullOrWhiteSpace($SiteBaseClean)) {
        throw "-SiteBase is required for mirror mode"
    }
    $SiteURI = $null
    if (-not ([uri]::TryCreate($SiteBaseClean, [UriKind]::Absolute, [ref]$SiteURI)) -or
        ($SiteURI.Scheme -notin @("http", "https"))) {
        throw "-SiteBase must be an absolute http(s) url: $SiteBase"
    }

    $FromDir = (Resolve-Path -LiteralPath $MirrorFrom).Path
    $ManifestSrc = Join-Path $FromDir "manifest.json"
    $LatestSrc = Join-Path $FromDir "latest.json"
    if (-not (Test-Path -LiteralPath $ManifestSrc -PathType Leaf)) {
        throw "MirrorFrom is missing manifest.json: $FromDir"
    }
    if (-not (Test-Path -LiteralPath $LatestSrc -PathType Leaf)) {
        throw "MirrorFrom is missing latest.json: $FromDir"
    }
    try {
        $SourceManifest = Get-Content -LiteralPath $ManifestSrc -Raw | ConvertFrom-Json
    } catch {
        throw "Cannot parse manifest.json: $($_.Exception.Message)"
    }
    try {
        $SourceLatest = Get-Content -LiteralPath $LatestSrc -Raw | ConvertFrom-Json
    } catch {
        throw "Cannot parse latest.json: $($_.Exception.Message)"
    }
    $VersionNum = ""
    if ($null -ne $SourceManifest -and $SourceManifest.PSObject.Properties['version'] -and -not [string]::IsNullOrWhiteSpace([string]$SourceManifest.version)) {
        $VersionNum = ([string]$SourceManifest.version).Trim().TrimStart("v")
    }
    $LatestTag = ""
    if ($null -ne $SourceLatest -and $SourceLatest.PSObject.Properties['tag_name']) {
        $LatestTag = [string]$SourceLatest.tag_name
    }
    if ([string]::IsNullOrWhiteSpace($VersionNum)) {
        if (-not [string]::IsNullOrWhiteSpace($LatestTag)) {
            $VersionNum = Get-KfMirrorVersion $LatestTag
        } else {
            throw "MirrorFrom manifest.json has no version and latest.json has no tag_name"
        }
    } elseif ($VersionNum -notmatch '^\d+\.\d+\.\d+(\.\d+)?$') {
        throw "Invalid manifest.json version '$VersionNum' in $ManifestSrc"
    }
    if (-not [string]::IsNullOrWhiteSpace($LatestTag)) {
        $LatestVersion = Get-KfMirrorVersion $LatestTag
        if ($LatestVersion -ne $VersionNum) {
            throw "manifest.json version '$VersionNum' does not match latest.json tag_name '$LatestTag'"
        }
    }
    $VersionTag = "v$VersionNum"

    $ArchiveNames = @(
        "xuangene-cli-$VersionNum-windows-amd64.zip",
        "xuangene-cli-$VersionNum-windows-arm64.zip",
        "xuangene-cli-$VersionNum-linux-amd64.tar.gz",
        "xuangene-cli-$VersionNum-linux-arm64.tar.gz",
        "xuangene-cli-$VersionNum-darwin-amd64.tar.gz",
        "xuangene-cli-$VersionNum-darwin-arm64.tar.gz"
    )
    $RequiredNames = $ArchiveNames + @("checksums.txt", "manifest.json", "latest.json")
    foreach ($Name in $RequiredNames) {
        $Path = Join-Path $FromDir $Name
        if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) {
            throw "MirrorFrom is missing required flat release file: $Name"
        }
    }
    $ChecksumsPath = Join-Path $FromDir "checksums.txt"
    $ChecksumLines = @(Get-Content -LiteralPath $ChecksumsPath | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
    if ($ChecksumLines.Count -ne 6) {
        throw "checksums.txt must contain exactly 6 artifact lines, got $($ChecksumLines.Count)"
    }
    $Seen = @{}
    foreach ($Line in $ChecksumLines) {
        if ($Line -notmatch '^([0-9a-fA-F]{64})\s+(.+?)\s*$') {
            throw "Invalid checksums.txt line: $Line"
        }
        $ExpectedHash = $Matches[1].ToLowerInvariant()
        $FileName = $Matches[2]
        if ($Seen.ContainsKey($FileName)) {
            throw "Duplicate checksums.txt entry: $FileName"
        }
        if ($ArchiveNames -notcontains $FileName) {
            throw "Unexpected artifact in checksums.txt: $FileName"
        }
        $Seen[$FileName] = $true
        $ActualHash = (Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $FromDir $FileName)).Hash.ToLowerInvariant()
        if ($ActualHash -ne $ExpectedHash) {
            throw "SHA-256 mismatch for $FileName (checksums.txt=$ExpectedHash, actual=$ActualHash)"
        }
    }
    foreach ($Name in $ArchiveNames) {
        if (-not $Seen.ContainsKey($Name)) {
            throw "checksums.txt is missing artifact: $Name"
        }
    }
    $ManifestFiles = @{}
    if ($null -eq $SourceManifest -or -not $SourceManifest.PSObject.Properties['artifacts']) {
        throw "manifest.json is missing artifacts: $ManifestSrc"
    }
    foreach ($Artifact in @($SourceManifest.artifacts)) {
        if ($null -eq $Artifact -or -not $Artifact.PSObject.Properties['file'] -or [string]::IsNullOrWhiteSpace([string]$Artifact.file)) {
            throw "manifest.json artifact is missing file: $ManifestSrc"
        }
        $FileName = [string]$Artifact.file
        if ($ArchiveNames -notcontains $FileName) {
            throw "Unexpected manifest.json artifact: $FileName"
        }
        if ($ManifestFiles.ContainsKey($FileName)) {
            throw "Duplicate manifest.json artifact: $FileName"
        }
        $ManifestFiles[$FileName] = $true
    }
    foreach ($Name in $ArchiveNames) {
        if (-not $ManifestFiles.ContainsKey($Name)) {
            throw "manifest.json is missing artifact: $Name"
        }
    }

    $TargetDir = Join-Path $MirrorDir $VersionTag
    if (Test-Path -LiteralPath $TargetDir) {
        throw "Target already exists: $TargetDir. Immutable mirroring: a version directory is never overwritten."
    }
    $MirrorLatest = Join-Path $MirrorDir "latest.json"
    if (Test-Path -LiteralPath $MirrorLatest) {
        try {
            $ExistingLatest = Get-Content -LiteralPath $MirrorLatest -Raw | ConvertFrom-Json
            $ExistingTag = [string]$ExistingLatest.tag_name
            $ExistingVersion = Get-KfMirrorVersion $ExistingTag
        } catch {
            throw "Cannot parse published latest.json at $MirrorLatest`: $($_.Exception.Message)"
        }
        $Cmp = Compare-KfVersion $VersionTag ("v$ExistingVersion")
        if ($Cmp -le 0) {
            throw "Version '$VersionTag' must be strictly greater than published latest tag '$ExistingTag' ($MirrorLatest)"
        }
    }

    New-Item -ItemType Directory -Force -Path $TargetDir | Out-Null
    foreach ($Name in ($ArchiveNames + @("checksums.txt", "manifest.json"))) {
        Copy-Item -LiteralPath (Join-Path $FromDir $Name) -Destination (Join-Path $TargetDir $Name)
    }

    $PublishedAt = ""
    if ($null -ne $SourceLatest -and $SourceLatest.PSObject.Properties['published_at'] -and $null -ne $SourceLatest.published_at) {
        $PublishedAt = [string]$SourceLatest.published_at
    }
    $Assets = @($ArchiveNames | Sort-Object | ForEach-Object {
        [ordered]@{
            name = $_
            browser_download_url = "$SiteBaseClean/$VersionTag/$_"
        }
    })
    $Assets += [ordered]@{
        name = "checksums.txt"
        browser_download_url = "$SiteBaseClean/$VersionTag/checksums.txt"
    }
    $SiteLatest = [ordered]@{
        tag_name = $VersionTag
        html_url = ""
        published_at = $PublishedAt
        assets = $Assets
    }
    $SiteLatestJSON = $SiteLatest | ConvertTo-Json -Depth 5
    $TargetLatest = Join-Path $TargetDir "latest.json"
    [IO.File]::WriteAllText($TargetLatest, $SiteLatestJSON, [Text.Encoding]::ASCII)
    [IO.File]::WriteAllText($MirrorLatest, $SiteLatestJSON, [Text.Encoding]::ASCII)
    Write-Host "Mirrored $VersionTag -> $TargetDir (byte-identical archives/checksums/manifest)"
    Write-Host "Pointer:  $MirrorLatest -> $VersionTag"
}

if ($IsMirrorMode) {
    Invoke-KfMirror
    exit 0
}

$ModuleRoot = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)

# Join-Path with 3+ segments requires PS 6.2+ (-AdditionalChildPath); nest for 5.1.
$KfReleaseRoot = Join-Path (Join-Path $ModuleRoot "dist") "kf-release"
if (Test-Path -LiteralPath $KfReleaseRoot) {
    $History = @(Get-ChildItem -Path $KfReleaseRoot -Directory |
        Where-Object { $_.Name -cmatch '^v\d+\.\d+\.\d+(\.\d+)?$' } |
        ForEach-Object { $_.Name })
    foreach ($Tag in $History) {
        $Cmp = Compare-KfVersion $Version $Tag
        if ($Cmp -le 0) {
            throw @"
Version '$Version' must be strictly greater than every released tag.
Released history: $($History -join ', ')
Offending tag:    $Tag $(if ($Cmp -eq 0) { "(re-release of the same tag is forbidden — cut a higher version instead)" } else { "(rollback is forbidden)" })
"@
        }
    }
}

# --- publish directory guard ----------------------------------------------------
# Resolve the target and enforce cross-machine monotonicity before building:
# CI checkouts have an empty dist/, so the dist soft check alone cannot see what
# was already published. latest.json is absent on a first publish (allowed).
$PublishTarget = $null
if ($Publish) {
    $ReleasesDir = Resolve-KfReleasesDir
    $LatestPointer = Join-Path $ReleasesDir "latest.json"
    if (Test-Path -LiteralPath $LatestPointer) {
        $LatestRaw = Get-Content -LiteralPath $LatestPointer -Raw
        $LatestDoc = $null
        try {
            $LatestDoc = $LatestRaw | ConvertFrom-Json
        } catch {
            throw "Cannot parse published latest.json at $LatestPointer`: $($_.Exception.Message)"
        }
        $LatestTag = ""
        if ($null -ne $LatestDoc) {
            $LatestProp = $LatestDoc.PSObject.Properties['tag_name']
            if ($null -ne $LatestProp) { $LatestTag = [string]$LatestProp.Value }
        }
        if ($LatestTag -cnotmatch '^v\d+\.\d+\.\d+(\.\d+)?$') {
            throw "Published latest.json has invalid or missing tag_name '$LatestTag': $LatestPointer"
        }
        $Cmp = Compare-KfVersion $Version $LatestTag
        if ($Cmp -le 0) {
            throw @"
Version '$Version' must be strictly greater than the published latest tag.
Published latest: $LatestTag ($LatestPointer)
Offending tag:    $Version $(if ($Cmp -eq 0) { "(re-release of the same tag is forbidden — cut a higher version instead)" } else { "(rollback is forbidden)" })
"@
        }
    }
    $PublishTarget = Join-Path $ReleasesDir $Version
    if (Test-Path -LiteralPath $PublishTarget) {
        throw @"
Target already exists: $PublishTarget
Immutable publishing: a version directory is never overwritten.
Cut a higher version instead, or remove the directory by hand if this is a local test.
"@
    }
}

$ServerDir = $ModuleRoot
# Windows bsdtar writes 0666 for every member (no unix mode concept), which
# leaves the extracted binary non-executable for manual tar.gz installs.
# scripts/kf_tar.go writes the header mode explicitly.
$KfTarScript = Join-Path (Join-Path $ModuleRoot "scripts") "kf_tar.go"
$VersionNum = $Version.TrimStart("v") # zip asset names carry no leading 'v'
$ReleaseDir = Join-Path $KfReleaseRoot $Version

# --- release base check -------------------------------------------------------
# -ReleaseBase is Mandatory, which only stops "forgot to pass it", not "passed
# the wrong value": the public http base that shipped in v1.1.5 got past the
# mandatory check and sent `xuangene update` to fetch its own binary over
# plaintext http. So publishing from a public non-https base is now a hard
# failure; a non-publish build only warns, because local integration runs on
# private http and blocking it would make verification impossible.
# A value that does not even parse as an absolute URL (a missing scheme, e.g.
# "host/api/...") is the same failure wearing a disguise: it bakes cleanly and
# every download 404s, with nothing in the packing log to show it. -Publish
# refuses it too; a local build only warns.
# Private/loopback hosts are exempt from the scheme rule. This is still not the
# runtime gate (service/CLI use ALLOW_INSECURE_CHANNEL + private net + origin),
# so the two conditions can drift -- a miss here costs one prompt, not a bad
# channel.
$Base = $ReleaseBase.TrimEnd("/")
$IsGitHubBase = $Base -match '^https://api\.github\.com/repos/([^/]+)/([^/]+)/releases$'
$GitHubOwner = ""
$GitHubRepo = ""
if ($IsGitHubBase) {
    $GitHubOwner = $Matches[1]
    $GitHubRepo = $Matches[2]
}
$CloudConfigBaseDefault = if ($IsGitHubBase) { "https://www.xuangene.com/api/kf/cli/releases" } else { $Base }
$isPublicNonHTTPS = $false
$BaseURI = $null
if (-not ([uri]::TryCreate($Base, [UriKind]::Absolute, [ref]$BaseURI))) {
    if ($Publish) {
        throw "refusing to publish with a release base that is not an absolute url: $Base (expected e.g. https://host/api/kf/cli/releases)"
    }
    Write-Warning "Release base is not an absolute url ($Base). It will still be baked into the binary, but nothing will download from it."
}

if ($BaseURI) {
    $BaseHost = $BaseURI.Host.Trim('[', ']')
    $isPrivateHost = $BaseHost -eq "localhost"
    $BaseIP = $null
    if ([System.Net.IPAddress]::TryParse($BaseHost, [ref]$BaseIP)) {
        if ([System.Net.IPAddress]::IsLoopback($BaseIP)) {
            $isPrivateHost = $true
        }
        elseif ($BaseIP.AddressFamily -eq [System.Net.Sockets.AddressFamily]::InterNetwork) {
            $b = $BaseIP.GetAddressBytes()
            $isPrivateHost = ($b[0] -eq 10) -or
                ($b[0] -eq 172 -and $b[1] -ge 16 -and $b[1] -le 31) -or
                ($b[0] -eq 192 -and $b[1] -eq 168)
        }
    }
    $isPublicNonHTTPS = ($BaseURI.Scheme -ne "https") -and -not $isPrivateHost
}
if ($isPublicNonHTTPS) {
    if ($Publish) {
        throw "refusing to publish with a public non-https release base: $Base"
    }
    Write-Warning "Release base is public non-https ($Base). Packages built now will be rejected as insecure-source by the update gate; every user would lose the upgrade path."
}

$ShortCommit = git rev-parse --short HEAD 2>$null
if (-not $ShortCommit) { $ShortCommit = "unknown" }
$Date = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")

# Warn (not block) on dirty build inputs: -X main.commit then names HEAD, not
# the exact bytes being shipped. Only files under the xuangene module (which
# includes scripts/) affect the binary; unrelated files elsewhere (docs,
# screenshots, tmp/) must not turn this into background noise that hides a real
# dirty build.
# PS 5.1: any git stderr aborts here (ErrorActionPreference=Stop). Do not silence
# it with 2>&1 | Out-Null — that reintroduces the silent pass this guard exists to stop.
$Dirty = @(git -C $ModuleRoot status --porcelain -- . 2>$null)
if ($LASTEXITCODE -ne 0) {
    Write-Warning "Dirty-tree check did not run (git status exit $LASTEXITCODE); main.commit=$ShortCommit cannot be trusted."
}
if ($Dirty.Count -gt 0) {
    Write-Warning "Build inputs are dirty; main.commit=$ShortCommit may not describe the exact build. Commit before releasing:"
    $Dirty | ForEach-Object { Write-Warning "  $_" }
}

# --- build --------------------------------------------------------------------
function Build-Package {
    param([string]$TargetGOOS, [string]$TargetGOARCH)

    $PackageSuffix = "$TargetGOOS-$TargetGOARCH"
    $BinaryName = if ($TargetGOOS -eq "windows") { "xuangene.exe" } else { "xuangene" }
    $ArchiveExt = if ($TargetGOOS -eq "windows") { "zip" } else { "tar.gz" }
    $OutArchive = Join-Path $ReleaseDir "xuangene-cli-$VersionNum-$PackageSuffix.$ArchiveExt"
    # Scratch dir outside the release dir keeps the publishable folder clean
    # (archives + checksums + manifest only).
    $BuildDir = Join-Path $env:TEMP "kf-cli-build-$Version-$PackageSuffix"
    New-Item -ItemType Directory -Force -Path $BuildDir | Out-Null
    $OutputPath = Join-Path $BuildDir $BinaryName

    $Env:GOOS = $TargetGOOS
    $Env:GOARCH = $TargetGOARCH
    $Env:CGO_ENABLED = "0"

    $Ldflags = "-s -w -X main.version=$Version -X main.commit=$ShortCommit -X main.date=$Date -X main.buildKind=release"
    $Base = $ReleaseBase.TrimEnd("/")
    $Ldflags += " -X github.com/xuangene/xuangene/server/internal/cli.kfReleaseBaseDefault=$Base"
    $Ldflags += " -X github.com/xuangene/xuangene/server/internal/cli.kfCloudConfigBaseDefault=$CloudConfigBaseDefault"
    # Build provenance, not a gate: how many dirty entries under xuangene/ at
    # packing time. 0 = clean, N = dirty; the key is absent when someone
    # bypasses this script (plain go build / goreleaser), which is itself a fact.
    $Ldflags += " -X github.com/xuangene/xuangene/server/internal/cli.kfBuildDirtyInputs=$($Dirty.Count)"

    Write-Host "Building xuangene.exe for $TargetGOOS/$TargetGOARCH ($Version) ..."
    & go build -ldflags $Ldflags -o $OutputPath ./cmd/xuangene
    if ($LASTEXITCODE -ne 0) { throw "go build failed for $TargetGOOS/$TargetGOARCH" }

    if ($RcHubPlatforms -contains $PackageSuffix) {
        $HubName = if ($TargetGOOS -eq "windows") { "agentsbb-rc-hub.exe" } else { "agentsbb-rc-hub" }
        $BridgeName = if ($TargetGOOS -eq "windows") { "agentsbb-rongcloud-bridge.exe" } else { "agentsbb-rongcloud-bridge" }
        $HubSrc = Get-KfPrebuiltFile "hub" $TargetGOOS $TargetGOARCH $HubName
        $BridgeSrc = Get-KfPrebuiltFile "bridge" $TargetGOOS $TargetGOARCH $BridgeName
        Copy-Item -LiteralPath $HubSrc -Destination (Join-Path $BuildDir $HubName) -Force
        Copy-Item -LiteralPath $BridgeSrc -Destination (Join-Path $BuildDir $BridgeName) -Force
        $ArchiveFiles = @(
            $OutputPath,
            (Join-Path $BuildDir $HubName),
            (Join-Path $BuildDir $BridgeName)
        )
    } else {
        $ArchiveFiles = @($OutputPath)
    }

    if ($ArchiveExt -eq "zip") {
        Compress-Archive -Path $ArchiveFiles -DestinationPath $OutArchive -Force
    } else {
        # Prebuilt host-side helper (scripts/kf_tar.go): bsdtar writes 0666.
        # Entries land at the archive root with explicit 0755 modes, matching
        # the updater's filepath.Base whitelist.
        & $KfTarExe $OutArchive @ArchiveFiles
        if ($LASTEXITCODE -ne 0) { throw "tar failed for $TargetGOOS/$TargetGOARCH" }
    }
    Remove-Item -LiteralPath $BuildDir -Recurse -Force
    Write-Host "  -> $OutArchive"
}

$SavedEnv = @{
    GOOS = $Env:GOOS
    GOARCH = $Env:GOARCH
    CGO_ENABLED = $Env:CGO_ENABLED
}

# Build the tar helper once, for the host. The loop below sets GOOS/GOARCH to
# each cross target before packing; a `go run` there would try to execute a
# darwin/linux binary on Windows. Build it outside the module with the host go:
# the helper only needs the standard library, and staying out of go.mod avoids
# a toolchain auto-switch just to compile scripts/kf_tar.go.
$KfTarExe = Join-Path $env:TEMP "kf-tar-tool-$PID"
if ($env:OS -eq "Windows_NT") { $KfTarExe += ".exe" }
Push-Location $env:TEMP
try {
    Remove-Item Env:\GOOS -ErrorAction SilentlyContinue
    Remove-Item Env:\GOARCH -ErrorAction SilentlyContinue
    & go build -o $KfTarExe $KfTarScript
    if ($LASTEXITCODE -ne 0) { throw "go build scripts/kf_tar.go failed" }
}
finally {
    $Env:GOOS = $SavedEnv.GOOS
    $Env:GOARCH = $SavedEnv.GOARCH
    Pop-Location
}

Push-Location $ServerDir
try {
    New-Item -ItemType Directory -Force -Path $ReleaseDir | Out-Null

    Build-Package -TargetGOOS "windows" -TargetGOARCH "amd64"
    Build-Package -TargetGOOS "windows" -TargetGOARCH "arm64"
    Build-Package -TargetGOOS "linux"   -TargetGOARCH "amd64"
    Build-Package -TargetGOOS "linux"   -TargetGOARCH "arm64"
    Build-Package -TargetGOOS "darwin"  -TargetGOARCH "amd64"
    Build-Package -TargetGOOS "darwin"  -TargetGOARCH "arm64"
}
finally {
    Pop-Location
    $Env:GOOS = $SavedEnv.GOOS
    $Env:GOARCH = $SavedEnv.GOARCH
    $Env:CGO_ENABLED = $SavedEnv.CGO_ENABLED
    Remove-Item -LiteralPath $KfTarExe -Force -ErrorAction SilentlyContinue
}

# --- verify the exec bit we just wrote ----------------------------------------
# Read the header back instead of trusting kf_tar.go: the shipped v1.1.6
# archives were 0666 while the packer looked right, and only a service-side
# chmod hid it. Warn for local builds; refuse to publish. A missing tar or an
# empty listing must warn too -- an unrun check is not a pass.
if (-not (Get-Command tar -ErrorAction SilentlyContinue)) {
    Write-Warning "Cannot verify archive exec bit: tar is not in PATH."
} else {
    foreach ($TarArchive in @(Get-ChildItem -Path $ReleaseDir -Filter "*-*.tar.gz")) {
        $Listing = @(& tar -tvf $TarArchive.FullName 2>$null)
        if ($Listing.Count -eq 0) {
            Write-Warning "Cannot verify archive exec bit: tar produced no listing for $($TarArchive.Name)."
            continue
        }
        foreach ($Header in $Listing) {
            if ($Header -notmatch '^-rwx') {
                Write-Warning "Archive exec bit missing: $($TarArchive.Name) -> $Header"
                if ($Publish) { throw "refusing to publish archives without the exec bit" }
            }
        }
    }
}

# --- checksums.txt (GoReleaser format) ----------------------------------------
Write-Host "Generating checksums.txt ..."
$Lines = @()
Get-ChildItem -Path $ReleaseDir -File | Where-Object {
    $_.Name -like "*.zip" -or $_.Name -like "*.tar.gz"
} | Sort-Object Name | ForEach-Object {
    $Hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $_.FullName).Hash.ToLowerInvariant()
    $Lines += "$Hash  $($_.Name)"
}
# ascii = no BOM: the daemon reads this with strings.Fields via a plain byte
# scanner; a UTF-8 BOM would corrupt the first line's hash.
# LF line endings so POSIX sha256sum/shasum can verify the file unchanged.
[IO.File]::WriteAllText(
    (Join-Path $ReleaseDir "checksums.txt"),
    ($Lines -join "`n") + "`n",
    [Text.Encoding]::ASCII
)

# --- manifest.json (static artifact list, design §13.7) -----------------------
# The zero-install entry point: a machine with no CLI reads this file directly,
# so it must be published next to checksums.txt. `file` is a bare name on
# purpose — the consumer joins its own base, so moving the channel never
# requires repackaging. sha256 is reused from the lines computed above; hashing
# again here would eventually disagree with checksums.txt.
Write-Host "Generating manifest.json ..."
$ArtifactEntries = @()
foreach ($Line in $Lines) {
    $Parts = $Line -split '\s+', 2
    $Hash = $Parts[0]
    $FileName = $Parts[1]
    if (-not $FileName.StartsWith("xuangene-cli-$VersionNum-")) { continue }
    if ($FileName -notmatch '^xuangene-cli-.+-(windows|darwin|linux)-(amd64|arm64)\.(zip|tar\.gz)$') {
        throw "Unrecognized artifact name: $FileName"
    }
    $EntryOS = $Matches[1]
    if ($EntryOS -eq "darwin") { $EntryOS = "macos" }
    $EntryKey = "$($Matches[1])-$($Matches[2])"
    $EntryFormat = if ($Matches[3] -eq "zip") { "zip" } else { "tar.gz" }
    $EntryRcHub = if ($RcHubPlatforms -contains $EntryKey) { "available" } else { "unavailable" }
    $ArtifactEntries += [ordered]@{
        os     = $EntryOS
        arch   = $Matches[2]
        format = $EntryFormat
        file   = $FileName
        sha256 = $Hash
        rc_hub = $EntryRcHub
    }
}
$ArtifactManifest = [ordered]@{
    version   = $VersionNum
    artifacts = $ArtifactEntries
}
$ArtifactManifestPath = Join-Path $ReleaseDir "manifest.json"
ConvertTo-Json -InputObject $ArtifactManifest -Depth 5 | Set-Content -LiteralPath $ArtifactManifestPath -Encoding ascii
Write-Host "  -> $ArtifactManifestPath ($($ArtifactEntries.Count) artifacts)"

# --- latest.json (GitHub-Release-shaped manifest) -----------------------------
# Shape mirrors the GitHub Release API subset the daemon already parses
# (GitHubRelease in xuangene/internal/cli/update.go): tag_name + assets[].name +
# assets[].browser_download_url (must be absolute — the updater GETs it raw).
# checksums.txt is listed as an asset too: findChecksumManifestAsset refuses to
# install when it is absent from the assets list.
if ($IsGitHubBase) {
    $LatestTag = "agentsbb-v$VersionNum"
    $LatestHtmlUrl = "https://github.com/$GitHubOwner/$GitHubRepo/releases/tag/$LatestTag"
    $DownloadURLPrefix = "https://github.com/$GitHubOwner/$GitHubRepo/releases/download/$LatestTag"
} else {
    $LatestTag = $Version
    $LatestHtmlUrl = ""
    $DownloadURLPrefix = "$Base/$Version"
}
$Assets = @(Get-ChildItem -Path $ReleaseDir -File | Where-Object {
    $_.Name -like "*.zip" -or $_.Name -like "*.tar.gz"
} | Sort-Object Name | ForEach-Object {
    [ordered]@{
        name = $_.Name
        browser_download_url = "$DownloadURLPrefix/$($_.Name)"
    }
})
$Assets += [ordered]@{
    name = "checksums.txt"
    browser_download_url = "$DownloadURLPrefix/checksums.txt"
}
$Manifest = [ordered]@{
    tag_name = $LatestTag
    html_url = $LatestHtmlUrl
    published_at = $Date
    assets = $Assets
}
$ManifestPath = Join-Path $ReleaseDir "latest.json"
# -InputObject keeps single-element nested arrays as arrays (piping would
# unwrap them). ascii for the same no-BOM reason as checksums.txt.
ConvertTo-Json -InputObject $Manifest -Depth 5 | Set-Content -LiteralPath $ManifestPath -Encoding ascii
Write-Host "  -> $ManifestPath (base: $Base)"

Write-Host ""
Write-Host "KF release ready: $ReleaseDir"

# --- publish to server release directory ---------------------------------------
if ($Publish) {
    $Target = $PublishTarget
    Copy-Item -Path $ReleaseDir -Destination $Target -Recurse
    Copy-Item -Path (Join-Path $ReleaseDir "latest.json") -Destination (Join-Path $ReleasesDir "latest.json") -Force
    Write-Host "Published: $Target"
    Write-Host "Pointer:   $(Join-Path $ReleasesDir 'latest.json') -> $Version"
    Write-Host "Verify:    $Base/latest   (expect tag_name: $Version)"
}
