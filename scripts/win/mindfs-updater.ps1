# MindFS resident updater for Windows edge nodes (pc / hasee / future nodes alike).
#
# One copy lives in the package root next to manifest\current.json and drives
# every update from then on. It knows no version, no hash and no node name:
# the manifest is the single source of truth, so a new release is just a new
# packages\<version>\ pair plus a rewritten current.json.
#
# Modes:
#   (none)       Update: verify package hashes -> timestamped backup -> stop
#                the \mindfs task -> replace exe + web -> verify the live exe
#                hash -> start the task -> health check. Any failure rolls
#                back to the backup automatically.
#   -VerifyOnly Read-only report: package exe/web hashes and the live exe hash
#                against the manifest. Exit 0 = all match, 1 = drift.
#   -Rollback    Restore the newest timestamped backup (exe + web), restart.
#
# Invariants (each one is a lesson from a real incident, see
# docs/windows-package-update.md):
#   - Stop only through schtasks /end. A limited token cannot kill a Session 0
#     process across sessions; the Task Scheduler service can.
#   - Delete the target before moving, then prove the result is a file
#     (Test-Path -Leaf). Move-Item -Force on an occupied file fails silently.
#   - Judge "installed correctly" by bytes (SHA256), never by the stdout of
#     `mindfs.exe --version`: the Windows build is a GUI-subsystem binary and
#     its stdout goes to the console buffer, which ssh cannot capture.
#   - Listening ports are read from the live process, never hardcoded.
#   - The package exe is copied, never moved: packages\ stays canonical so
#     -VerifyOnly and -Rollback always have a pristine reference.
#
# This file must stay pure ASCII. Windows PowerShell reads .ps1 with the ANSI
# code page; one non-ASCII byte in a comment can merge the next line into it.
# web/tests/win-package-updater.test.mjs pins this.
param(
    # Package root: per-user location, same prefix family as the NSIS install.
    # No drive letter is assumed (hasee has only C:), so the default is derived
    # from LOCALAPPDATA rather than written out as a fixed path.
    [string]$PackageRoot = $(if ($env:MINDFS_PACKAGE_ROOT) { $env:MINDFS_PACKAGE_ROOT } else { (Join-Path $env:LOCALAPPDATA (Join-Path 'mindfs' 'packages')) }),
    [string]$TaskName = 'mindfs',
    [switch]$CliOnly,
    [switch]$VerifyOnly,
    [switch]$Rollback
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$ManifestDir = Join-Path $PackageRoot 'manifest'
$ManifestPath = Join-Path $ManifestDir 'current.json'
$BackupRoot = Join-Path $PackageRoot 'backups'
$LogDir = Join-Path $PackageRoot 'logs'
$LogFile = Join-Path $LogDir ("updater-{0}.log" -f (Get-Date -Format 'yyyyMMdd'))

function Write-Log([string]$Message) {
    $line = "[{0}] {1}" -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $Message
    Write-Host $line
    try {
        New-Item -ItemType Directory -Force -Path $LogDir | Out-Null
        Add-Content -LiteralPath $LogFile -Value $line -Encoding ASCII
    } catch {
        # Logging must never fail an update.
    }
}

function Get-Sha256Hex([string]$Path) {
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { return '' }
    return (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant()
}

function Test-Hex64([string]$Value) {
    return ($Value -match '^[0-9a-fA-F]{64}$')
}

# Manifest parsing MUST go through Get-Content -Raw: without -Raw the file
# arrives as string[], ConvertFrom-Json fails or, worse, parses line by line.
function Read-Manifest {
    if (-not (Test-Path -LiteralPath $ManifestPath -PathType Leaf)) {
        throw "manifest not found: $ManifestPath (first install: run install-first.ps1)"
    }
    $raw = Get-Content -LiteralPath $ManifestPath -Raw
    $m = $raw | ConvertFrom-Json
    foreach ($field in @('version', 'exe_file', 'web_file', 'exe_sha256', 'web_sha256')) {
        if (-not $m.$field) { throw "manifest field missing or empty: $field" }
    }
    if (-not (Test-Hex64 ([string]$m.exe_sha256))) { throw 'manifest exe_sha256 is not 64 hex chars' }
    if (-not (Test-Hex64 ([string]$m.web_sha256))) { throw 'manifest web_sha256 is not 64 hex chars' }
    if ($m.live_exe_sha256 -and -not (Test-Hex64 ([string]$m.live_exe_sha256))) {
        throw 'manifest live_exe_sha256 is not 64 hex chars'
    }
    return $m
}

# Package paths come from the manifest but must stay inside the package root:
# a "../" escape would let a typo'd manifest overwrite arbitrary files.
function Resolve-InPackage([string]$Relative) {
    $root = [System.IO.Path]::GetFullPath($PackageRoot).TrimEnd('\') + '\'
    $full = [System.IO.Path]::GetFullPath((Join-Path $PackageRoot $Relative))
    if (-not $full.StartsWith($root, [System.StringComparison]::OrdinalIgnoreCase)) {
        throw "manifest path escapes the package root: $Relative"
    }
    return $full
}

function Resolve-InstallLayout {
    # InstallDir is written by the NSIS installer into HKCU\Software\MindFS.
    # Each node keeps its own spelling (Programs\MindFS vs Programs\mindfs);
    # guessing a third spelling is how a deploy once landed nowhere.
    $install = ''
    try {
        $install = (Get-ItemProperty -Path 'HKCU:\Software\MindFS' -Name InstallDir -ErrorAction Stop).InstallDir
    } catch {
        $install = ''
    }
    if (-not $install) {
        $install = Join-Path $env:LOCALAPPDATA 'Programs\mindfs'
        Write-Log "InstallDir not in registry; falling back to $install"
    }
    $bin = Join-Path $install 'bin'
    return @{
        InstallDir = ([string]$install).TrimEnd('\')
        BinDir     = $bin
        Exe        = Join-Path $bin 'mindfs.exe'
        WebDir     = Join-Path $install 'share\mindfs\web'
    }
}

function Stop-ServiceTask([string]$ExePath) {
    $prev = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    & schtasks.exe /end /tn $TaskName 2>$null | Out-Null
    $ErrorActionPreference = $prev

    # A tray instance started from the login session (Session 1) is not ended
    # by /end and still locks the exe. Match by exact path, never by name
    # alone: killing every mindfs.exe could take down an unrelated install.
    $deadline = (Get-Date).AddSeconds(10)
    while ((Get-Date) -lt $deadline) {
        $holders = @(Get-Process -Name mindfs -ErrorAction SilentlyContinue |
                     Where-Object { $_.Path -eq $ExePath })
        if ($holders.Count -eq 0) { return }
        foreach ($p in $holders) {
            Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue
        }
        Start-Sleep -Milliseconds 500
    }
    $left = @(Get-Process -Name mindfs -ErrorAction SilentlyContinue |
              Where-Object { $_.Path -eq $ExePath })
    if ($left.Count -gt 0) {
        throw "mindfs.exe still holds $ExePath after stop ($($left.Count) process(es))"
    }
}

function Test-Health([string]$ExpectedPrefix) {
    $procs = @(Get-Process -Name mindfs -ErrorAction SilentlyContinue | Where-Object { $_.SessionId -eq 0 })
    if ($CliOnly) {
        # Decode UTF-8 JSON even when the profile path contains non-ASCII characters.
        [Console]::OutputEncoding = [System.Text.Encoding]::UTF8
        $exe = (Resolve-InstallLayout).Exe
        $procs = @($procs | Where-Object { $_.Path -eq $exe })
    }
    if ($procs.Count -eq 0) { return $false }
    $ports = @()
    foreach ($p in $procs) {
        $ports += @(Get-NetTCPConnection -State Listen -OwningProcess $p.Id -ErrorAction SilentlyContinue |
                    Select-Object -ExpandProperty LocalPort)
    }
    $ports = @($ports | Sort-Object -Unique)
    if ($ports.Count -eq 0) { return $false }

    $prefixes = @()
    if ($ExpectedPrefix) { $prefixes += ([string]$ExpectedPrefix).TrimEnd('/') }
    else { $prefixes += @('/mindfs', '') }

    foreach ($port in $ports) {
        foreach ($prefix in $prefixes) {
            try {
                if ($CliOnly) {
                    $previousAddr = $env:MINDFS_ADDR
                    try {
                        $env:MINDFS_ADDR = "http://127.0.0.1:$port$prefix"
                        $status = & $exe status --json 2>$null | Out-String | ConvertFrom-Json
                        if ($LASTEXITCODE -eq 0 -and $status.role -eq 'edge' -and $status.version) {
                            Write-Log "CLI health OK: role=edge port=$port version=$($status.version)"
                            return $true
                        }
                    } finally { $env:MINDFS_ADDR = $previousAddr }
                    continue
                }
                $resp = Invoke-WebRequest -UseBasicParsing -TimeoutSec 5 `
                    -Uri ("http://127.0.0.1:{0}{1}/health" -f $port, $prefix)
                if ($resp.StatusCode -eq 200) { return $true }
            } catch {
                # Not the health port (mindfs also listens on an internal
                # loopback port that never answers /health). Keep probing.
            }
        }
    }
    return $false
}

function Start-ServiceTask([string]$ExpectedPrefix) {
    $prev = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    & schtasks.exe /run /tn $TaskName 2>$null | Out-Null
    $ErrorActionPreference = $prev

    for ($i = 0; $i -lt 10; $i++) {
        if (Test-Health $ExpectedPrefix) {
            # Restore the interactive shell after update and rollback. A logged-out
            # user must not cause a healthy service to roll back.
            try {
                if (Get-Process explorer -ErrorAction SilentlyContinue) {
                    & schtasks.exe /run /tn mindfs-tray 2>$null | Out-Null
                    if ($LASTEXITCODE -ne 0) { Write-Log "tray start unconfirmed" }
                }
            } catch { Write-Log "tray start unconfirmed: $_" }
            return $true
        }
        Start-Sleep -Seconds 2
    }
    return $false
}

function Backup-Live([hashtable]$Layout, [string]$Version) {
    $stamp = Get-Date -Format 'yyyyMMdd-HHmmss'
    $dir = Join-Path $BackupRoot $stamp
    New-Item -ItemType Directory -Force -Path $dir | Out-Null
    if (Test-Path -LiteralPath $Layout.Exe -PathType Leaf) {
        Copy-Item -LiteralPath $Layout.Exe -Destination (Join-Path $dir 'mindfs.exe') -Force
    }
    if (Test-Path -LiteralPath $Layout.WebDir -PathType Container) {
        Copy-Item -LiteralPath $Layout.WebDir -Destination (Join-Path $dir 'web') -Recurse -Force
    }
    $meta = @{ version = $Version; stamp = $stamp; created = (Get-Date -Format 's') }
    ($meta | ConvertTo-Json -Compress) | Set-Content -LiteralPath (Join-Path $dir 'backup.json') -Encoding ASCII
    Write-Log "backed up live install to $dir"
    return $dir
}

function Get-LatestBackup {
    if (-not (Test-Path -LiteralPath $BackupRoot -PathType Container)) { return $null }
    $dirs = @(Get-ChildItem -LiteralPath $BackupRoot -Directory -ErrorAction SilentlyContinue |
              Sort-Object LastWriteTime -Descending)
    if ($dirs.Count -eq 0) { return $null }
    return $dirs[0].FullName
}

function Restore-Backup([string]$BackupDir, [hashtable]$Layout) {
    $exe = Join-Path $BackupDir 'mindfs.exe'
    if (-not (Test-Path -LiteralPath $exe -PathType Leaf)) {
        throw "backup has no mindfs.exe: $BackupDir"
    }
    Replace-ExeFile $exe $Layout.Exe
    $web = Join-Path $BackupDir 'web'
    if (Test-Path -LiteralPath $web -PathType Container) {
        Replace-WebDir $web $Layout.WebDir
    }
    Write-Log "restored backup $BackupDir"
}

# Delete-then-move, then prove the result is a file. Move-Item -Force on an
# occupied target fails silently, and on a directory target it moves the new
# exe INTO that directory - both have happened in production.
function Replace-ExeFile([string]$Source, [string]$Dest) {
    if (-not (Test-Path -LiteralPath $Source -PathType Leaf)) {
        throw "source exe missing: $Source"
    }
    if ((Get-Item -LiteralPath $Source).Length -le 0) {
        throw "source exe is empty: $Source"
    }
    if (Test-Path -LiteralPath $Dest -PathType Container) {
        Remove-Item -Recurse -Force -LiteralPath $Dest
    } elseif (Test-Path -LiteralPath $Dest -PathType Leaf) {
        Remove-Item -Force -LiteralPath $Dest
    }
    $staging = "$Dest.new"
    Copy-Item -LiteralPath $Source -Destination $staging -Force
    Move-Item -LiteralPath $staging -Destination $Dest -Force
    if (-not (Test-Path -LiteralPath $Dest -PathType Leaf)) {
        throw "install did not land as a file: $Dest"
    }
}

function Replace-WebDir([string]$SourceDir, [string]$DestDir) {
    if (-not (Test-Path -LiteralPath (Join-Path $SourceDir 'index.html') -PathType Leaf)) {
        throw "web source has no index.html: $SourceDir"
    }
    New-Item -ItemType Directory -Force -Path $DestDir | Out-Null
    Get-ChildItem -Force -LiteralPath $DestDir | Remove-Item -Recurse -Force -ErrorAction SilentlyContinue
    Copy-Item -Recurse -Force (Join-Path $SourceDir '*') $DestDir
}

function Expand-WebArchive([string]$Archive, [string]$DestDir) {
    $tmp = Join-Path $env:TEMP ("mindfs-web-" + (Get-Date -Format 'yyyyMMddHHmmss'))
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
    New-Item -ItemType Directory -Force $tmp | Out-Null
    & tar.exe -xzf $Archive -C $tmp
    if ($LASTEXITCODE -ne 0) {
        Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
        throw "web archive extract failed (tar exit $LASTEXITCODE): $Archive"
    }
    try {
        Replace-WebDir $tmp $DestDir
    } finally {
        Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
    }
}

function Invoke-VerifyOnly {
    $m = Read-Manifest
    $layout = Resolve-InstallLayout
    $exeSrc = Resolve-InPackage ([string]$m.exe_file)
    $webSrc = Resolve-InPackage ([string]$m.web_file)
    $ok = $true

    $checks = @(
        @{ Name = 'package exe'; Got = (Get-Sha256Hex $exeSrc); Want = ([string]$m.exe_sha256).ToLowerInvariant() },
        @{ Name = 'package web'; Got = (Get-Sha256Hex $webSrc); Want = ([string]$m.web_sha256).ToLowerInvariant() }
    )
    if ($m.live_exe_sha256) {
        $checks += @{ Name = 'live exe'; Got = (Get-Sha256Hex $layout.Exe); Want = ([string]$m.live_exe_sha256).ToLowerInvariant() }
    }

    foreach ($c in $checks) {
        $gotText = $c.Got
        if (-not $gotText) { $gotText = '<missing>' }
        if ($c.Got -eq $c.Want -and $c.Got -ne '') {
            Write-Log ("VERIFY PASS {0} sha256 {1}" -f $c.Name, $c.Got)
        } else {
            Write-Log ("VERIFY FAIL {0}: got {1} want {2}" -f $c.Name, $gotText, $c.Want)
            $ok = $false
        }
    }
    $result = 'FAIL'
    if ($ok) { $result = 'PASS' }
    Write-Log ("verify-only version={0} live={1} result={2}" -f $m.version, $layout.Exe, $result)
    return $ok
}

function Invoke-Update {
    $m = Read-Manifest
    $layout = Resolve-InstallLayout
    $exeSrc = Resolve-InPackage ([string]$m.exe_file)
    $webSrc = Resolve-InPackage ([string]$m.web_file)
    $prefix = $null
    if ($m.expected_prefix) { $prefix = [string]$m.expected_prefix }

    # Package integrity first: never stop the service for a tarball that
    # would fail its own hash check anyway.
    if ((Get-Sha256Hex $exeSrc) -ne ([string]$m.exe_sha256).ToLowerInvariant()) {
        throw "package exe hash mismatch: $exeSrc"
    }
    if ((Get-Sha256Hex $webSrc) -ne ([string]$m.web_sha256).ToLowerInvariant()) {
        throw "package web hash mismatch: $webSrc"
    }

    $liveWant = ''
    if ($m.live_exe_sha256) { $liveWant = ([string]$m.live_exe_sha256).ToLowerInvariant() }
    $liveGot = Get-Sha256Hex $layout.Exe
    if ($liveWant -ne '' -and $liveGot -eq $liveWant) {
        Write-Log "already at manifest version $($m.version) (live sha256 $liveGot); nothing to do"
        return $true
    }

    Write-Log "updating to version $($m.version): live=$liveGot want=$liveWant"
    $backupDir = Backup-Live $layout ([string]$m.version)
    try {
        Stop-ServiceTask $layout.Exe
        Replace-ExeFile $exeSrc $layout.Exe
        Expand-WebArchive $webSrc $layout.WebDir

        $landed = Get-Sha256Hex $layout.Exe
        if ($landed -ne ([string]$m.exe_sha256).ToLowerInvariant()) {
            throw "live exe hash after install is $landed, manifest says $($m.exe_sha256)"
        }
        if (-not (Start-ServiceTask $prefix)) {
            throw "service did not answer health after start (task $TaskName)"
        }
        Write-Log "update to $($m.version) OK (exe sha256 $landed, backup $backupDir)"
        return $true
    } catch {
        Write-Log "update failed: $($_.Exception.Message); rolling back to $backupDir"
        Stop-ServiceTask $layout.Exe
        Restore-Backup $backupDir $layout
        if (-not (Start-ServiceTask $prefix)) {
            Write-Log "ROLLBACK WARNING: restored backup $backupDir but health still failing"
            return $false
        }
        Write-Log "rollback OK; service healthy on backup $backupDir"
        return $false
    }
}

function Invoke-Rollback {
    $layout = Resolve-InstallLayout
    $backupDir = Get-LatestBackup
    if (-not $backupDir) {
        throw "no backup under $BackupRoot - nothing to roll back to"
    }
    Write-Log "rolling back to $backupDir"
    Stop-ServiceTask $layout.Exe
    Restore-Backup $backupDir $layout
    $prefix = $null
    try {
        $m = Read-Manifest
        if ($m.expected_prefix) { $prefix = [string]$m.expected_prefix }
    } catch {
        # Rollback must work even with a broken manifest.
    }
    if (-not (Start-ServiceTask $prefix)) {
        throw "rollback restored $backupDir but the service is not healthy"
    }
    Write-Log "rollback to $backupDir OK"
    return $true
}

# --- main -------------------------------------------------------------------
function Exit-With([bool]$Passed) {
    if ($Passed) { exit 0 } else { exit 1 }
}

try {
    if ($VerifyOnly) {
        Exit-With (Invoke-VerifyOnly)
    }
    if ($Rollback) {
        Exit-With (Invoke-Rollback)
    }
    Exit-With (Invoke-Update)
} catch {
    Write-Log "ERROR: $($_.Exception.Message)"
    exit 1
}
