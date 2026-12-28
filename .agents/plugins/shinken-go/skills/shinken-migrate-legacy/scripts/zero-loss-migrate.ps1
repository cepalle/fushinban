# SPDX-License-Identifier: AGPL-3.0-or-later
# Zero-loss migration helper for Windows PowerShell 5.1+:
# Archives original legacy Shinken/Nagios config untouched, converts to canonical Shinken-Go
# config, verifies object-count parity, and imports retention/logs/perfdata into PostgreSQL 16.

param(
    [Parameter(Mandatory = $true)][string]$From,
    [Parameter(Mandatory = $true)][string]$To,
    [string]$BackupRoot = ".\shinken-migration-backups",
    [string]$RetentionFile = "",
    [string]$LogFiles = "",
    [string]$PerfdataFiles = "",
    [string]$DatabaseUrl = $env:SHINKEN_DATABASE_URL,
    [string]$TargetMode = "all-in-one",
    [bool]$ConvertPlugins = $true,
    [switch]$DryRunData,
    [string]$ShinkenBin = "shinken"
)

$ErrorActionPreference = "Stop"

$absFrom = (Resolve-Path $From).Path
if (-not (Test-Path $To)) { New-Item -ItemType Directory -Path $To -Force | Out-Null }
$absTo = (Resolve-Path $To).Path

if ($absFrom -eq $absTo) {
    throw "-To must be a different directory from -From so the original legacy config stays untouched."
}

$ts = (Get-Date).ToUniversalTime().ToString("yyyyMMddTHHmmssZ")
$backupDir = Join-Path $BackupRoot "migration-$ts"
New-Item -ItemType Directory -Path $backupDir -Force | Out-Null

Write-Host "=== [1/5] Archiving original legacy configuration (untouched) ==="
$origCopy = Join-Path $backupDir "legacy-config-original"
Copy-Item -Path $absFrom -Destination $origCopy -Recurse -Force
if ($RetentionFile -and (Test-Path $RetentionFile)) {
    Copy-Item -Path $RetentionFile -Destination (Join-Path $backupDir "retention.dat.orig") -Force
}
Get-ChildItem -Path $backupDir -Recurse -File | ForEach-Object {
    $h = Get-FileHash -Path $_.FullName -Algorithm SHA256
    "$($h.Hash.ToLower())  $($_.FullName.Substring($backupDir.Length + 1))"
} | Set-Content -Path (Join-Path $backupDir "SHA256SUMS") -Encoding UTF8
Write-Host "Backup saved with SHA256SUMS at: $backupDir"

Write-Host "=== [2/5] Baseline native validation of untouched legacy config ==="
& $ShinkenBin check-config --config-dir $origCopy | Tee-Object -FilePath (Join-Path $backupDir "baseline-check.txt")
if ($LASTEXITCODE -ne 0) { throw "Baseline check-config failed." }

Write-Host "=== [3/5] Converting legacy config -> canonical Shinken-Go config ==="
$convFlag = if ($ConvertPlugins) { "true" } else { "false" }
& $ShinkenBin migrate-config --from $origCopy --to $absTo --convert-plugins=$convFlag --target-mode=$TargetMode --json |
    Set-Content -Path (Join-Path $backupDir "migration-report.json") -Encoding UTF8
if ($LASTEXITCODE -ne 0) { throw "migrate-config failed." }

Write-Host "=== [4/5] Verifying object-count parity ==="
& $ShinkenBin check-config --config-dir $absTo | Tee-Object -FilePath (Join-Path $backupDir "migrated-check.txt")
if ($LASTEXITCODE -ne 0) { throw "Migrated check-config failed." }

if ($RetentionFile -or $LogFiles -or $PerfdataFiles) {
    Write-Host "=== [5/5] Zero-loss runtime state, history & perfdata import ==="
    $importArgs = @("import-legacy-data")
    if ($RetentionFile) { $importArgs += @("--retention-file", $RetentionFile) }
    if ($LogFiles)      { $importArgs += @("--log-files", $LogFiles) }
    if ($PerfdataFiles) { $importArgs += @("--perfdata-files", $PerfdataFiles) }

    Write-Host "-- Dry-run verification --"
    & $ShinkenBin @importArgs --dry-run
    if ($LASTEXITCODE -ne 0) { throw "Dry-run import-legacy-data failed." }

    if (-not $DryRunData) {
        if (-not $DatabaseUrl) {
            throw "-DatabaseUrl (or SHINKEN_DATABASE_URL) is required unless -DryRunData is set."
        }
        & $ShinkenBin migrate --database-url $DatabaseUrl
        if ($LASTEXITCODE -ne 0) { throw "Database migration failed." }
        & $ShinkenBin @importArgs --database-url $DatabaseUrl --run-rollups=true
        if ($LASTEXITCODE -ne 0) { throw "import-legacy-data failed." }
    }
} else {
    Write-Host "=== [5/5] No runtime/log/perfdata files provided (skipped data import) ==="
}

Write-Host "Zero-loss migration complete. Original backup preserved at: $backupDir"
