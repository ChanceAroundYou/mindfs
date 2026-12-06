# Add the MindFS bin directory to the current user's PATH (idempotent).
# Keep this file pure ASCII: Windows PowerShell reads .ps1 with the ANSI code page,
# and non-ASCII bytes corrupt line endings. scripts/deploy-win.sh pushes it over ssh
# and runs it with -File (stdin -Command - is silently ignored on PowerShell 5.1).
param(
    # The bin directory actually in use on this node. Callers that know the install
    # prefix pass it explicitly: pc installed into ...\Programs\MindFS while the
    # default below spells ...\Programs\mindfs, and PATH entries must match the
    # directory the task actually runs from.
    [string]$BinDir = ""
)
$ErrorActionPreference = "Stop"
if (-not $BinDir) { $BinDir = Join-Path $env:LOCALAPPDATA "Programs\mindfs\bin" }
$current = [Environment]::GetEnvironmentVariable("Path", "User")
if ($null -eq $current) { $current = "" }
$segments = @($current -split ';' | Where-Object { $_ -and $_.Trim() -ne "" })
$target = $BinDir.TrimEnd('\')
$present = $segments | Where-Object { $_.TrimEnd('\') -ieq $target }
if ($present) {
    Write-Output "already present: $BinDir"
    exit 0
}
$next = (@($segments) + $BinDir) -join ';'
[Environment]::SetEnvironmentVariable("Path", $next, "User")
Write-Output "added to user PATH: $BinDir"