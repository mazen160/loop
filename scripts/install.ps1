#!/usr/bin/env pwsh
# Install the latest Loop Windows release and verify its SHA-256 checksum.
param(
    [string]$Version = $env:LOOP_VERSION,
    [string]$InstallDir = $env:LOOP_INSTALL_DIR
)

$ErrorActionPreference = 'Stop'
if ($PSVersionTable.PSVersion.Major -lt 6) {
    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
}
$repo = 'mazen160/loop'
$api = if ($env:LOOP_API_URL) { $env:LOOP_API_URL } else { "https://api.github.com/repos/$repo/releases/latest" }
$base = if ($env:LOOP_RELEASES_URL) { $env:LOOP_RELEASES_URL } else { "https://github.com/$repo/releases/download" }
$headers = @{ 'User-Agent' = 'loop-installer' }

if (-not $Version) {
    $release = Invoke-RestMethod -Uri $api -Headers $headers
    $Version = $release.tag_name
}
if (-not $Version) {
    throw 'Could not determine the latest Loop release. Set LOOP_VERSION and retry.'
}
$tag = if ($Version.StartsWith('v')) { $Version } else { "v$Version" }
$ver = $tag.Substring(1)

$arch = switch -Regex ($env:PROCESSOR_ARCHITECTURE) {
    '^(AMD64|x86_64)$' { 'amd64' }
    '^ARM64$' { 'arm64' }
    default { throw "Unsupported architecture: $env:PROCESSOR_ARCHITECTURE" }
}
$archive = "loop_${ver}_windows_${arch}.zip"
if (-not $InstallDir) {
    $InstallDir = Join-Path $env:LOCALAPPDATA 'Programs\loop'
}

$tmp = Join-Path ([IO.Path]::GetTempPath()) ("loop-install-" + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    Invoke-WebRequest -Uri "$base/$tag/SHA256SUMS" -OutFile (Join-Path $tmp 'SHA256SUMS') -Headers $headers
    Invoke-WebRequest -Uri "$base/$tag/$archive" -OutFile (Join-Path $tmp $archive) -Headers $headers

    $line = Get-Content (Join-Path $tmp 'SHA256SUMS') |
        Where-Object { ($_ -split '\s+', 2)[1].TrimStart('*') -eq $archive } |
        Select-Object -First 1
    if (-not $line) {
        throw "SHA256SUMS has no entry for $archive"
    }
    $expected = (($line -split '\s+', 2)[0]).ToLowerInvariant()
    $actual = (Get-FileHash (Join-Path $tmp $archive) -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actual -ne $expected) {
        throw "Checksum mismatch for $archive"
    }

    Expand-Archive -Path (Join-Path $tmp $archive) -DestinationPath (Join-Path $tmp 'extract') -Force
    $source = Join-Path (Join-Path $tmp 'extract') 'loop.exe'
    if (-not (Test-Path $source)) {
        throw "Archive does not contain loop.exe"
    }
    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $target = Join-Path $InstallDir 'loop.exe'
    Copy-Item -Path $source -Destination $target -Force
    Write-Host "Installed loop $tag to $target"

    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (-not $userPath) { $userPath = '' }
    if (($userPath -split ';') -notcontains $InstallDir) {
        $updated = if ($userPath) { "$userPath;$InstallDir" } else { $InstallDir }
        [Environment]::SetEnvironmentVariable('Path', $updated, 'User')
        Write-Host "Added $InstallDir to the user PATH; open a new terminal to use loop."
    }
} finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
