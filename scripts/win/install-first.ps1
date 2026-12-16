# First install of the Windows package layout on a fresh edge node.
#
# The NSIS installer (scripts/windows-installer/mindfs.nsi) still owns the
# GUI install: copy files, registry keys, the \mindfs S4U task and the
# pairing page. This script only lays down the package root the resident
# updater drives after that:
#
#   <PackageRoot>\mindfs-updater.ps1     (resident updater, version-agnostic)
#   <PackageRoot>\manifest\current.json  (what "current" means on this node)
#   <PackageRoot>\packages\<version>\    (exe + web.tgz, pushed by the Linux side)
#
# It never guesses the install prefix: InstallDir comes from
# HKCU\Software\MindFS, the key the installer writes, and a missing key is a
# hard error (run the NSIS installer first) rather than a silent fallback to
# a path this machine may not use. After seeding, it runs the updater in
# -VerifyOnly mode so a fresh node proves the layout end to end before it is
# trusted with a real update.
#
# This file must stay pure ASCII. Windows PowerShell reads .ps1 with the ANSI
# code page; one non-ASCII byte in a comment can merge the next line into it.
# web/tests/win-package-updater.test.mjs pins this.
param(
    [Parameter(Mandatory = $true)][string]$UpdaterSource,
    [Parameter(Mandatory = $true)][string]$ManifestSource,
    [string]$PackageRoot = $(if ($env:MINDFS_PACKAGE_ROOT) { $env:MINDFS_PACKAGE_ROOT } else { (Join-Path $env:LOCALAPPDATA (Join-Path 'mindfs' 'packages')) })
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

function Write-Step([string]$Message) {
    Write-Host ("[install-first] {0}" -f $Message)
}

if (-not (Test-Path -LiteralPath $UpdaterSource -PathType Leaf)) {
    throw "updater source missing: $UpdaterSource"
}
if (-not (Test-Path -LiteralPath $ManifestSource -PathType Leaf)) {
    throw "manifest source missing: $ManifestSource"
}

$install = ''
try {
    $install = (Get-ItemProperty -Path 'HKCU:\Software\MindFS' -Name InstallDir -ErrorAction Stop).InstallDir
} catch {
    $install = ''
}
if (-not $install) {
    throw 'HKCU\Software\MindFS InstallDir not found - run the NSIS installer first (see docs/windows-package-update.md)'
}
$liveExe = Join-Path $install 'bin\mindfs.exe'
if (-not (Test-Path -LiteralPath $liveExe -PathType Leaf)) {
    throw "registered exe not found: $liveExe - NSIS install is incomplete"
}
Write-Step "install prefix from registry: $install"

$manifestDir = Join-Path $PackageRoot 'manifest'
$packagesDir = Join-Path $PackageRoot 'packages'
$backupDir = Join-Path $PackageRoot 'backups'
$logDir = Join-Path $PackageRoot 'logs'
foreach ($dir in @($PackageRoot, $manifestDir, $packagesDir, $backupDir, $logDir)) {
    New-Item -ItemType Directory -Force -Path $dir | Out-Null
}
Write-Step "package root ready: $PackageRoot"

$updaterDest = Join-Path $PackageRoot 'mindfs-updater.ps1'
Copy-Item -LiteralPath $UpdaterSource -Destination $updaterDest -Force
Write-Step "updater installed: $updaterDest"

$manifestDest = Join-Path $manifestDir 'current.json'
if (Test-Path -LiteralPath $manifestDest -PathType Leaf) {
    Write-Step "manifest already present, keeping it: $manifestDest"
} else {
    Copy-Item -LiteralPath $ManifestSource -Destination $manifestDest -Force
    Write-Step "manifest seeded: $manifestDest"
    Write-Step 'NOTE: the seeded manifest has placeholder hashes. Push the real'
    Write-Step 'package with scripts/windows-package-build.sh before updating.'
}

Write-Step 'running updater self-check (-VerifyOnly)...'
& powershell.exe -NoProfile -ExecutionPolicy Bypass -File $updaterDest -PackageRoot $PackageRoot -VerifyOnly
if ($LASTEXITCODE -ne 0) {
    Write-Step 'self-check reported drift (expected on a fresh seed with placeholder hashes).'
    Write-Step 'Push a real package, then re-run: mindfs-updater.ps1 -PackageRoot ' + $PackageRoot + ' -VerifyOnly'
    exit 1
}
Write-Step 'self-check passed: package layout is consistent.'
exit 0
