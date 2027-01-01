# SPDX-License-Identifier: AGPL-3.0-or-later
# Zero-loss migration helper for Windows PowerShell 5.1+:
# Archives original legacy Shinken/Nagios config, retention, logs & perfdata untouched,
# converts to canonical Fushinban config, enforces strict object-count parity, and
# imports retention/logs/perfdata into the SQL database via FUSHINBAN_DATABASE_URL.

param(
    [Parameter(Mandatory = $true)][string]$From,
    [Parameter(Mandatory = $true)][string]$To,
    [string]$BackupRoot = ".\fushinban-migration-backups",
    [string]$RetentionFile = "",
    [string]$LogFiles = "",
    [string]$PerfdataFiles = "",
    [string]$DatabaseUrl = $env:FUSHINBAN_DATABASE_URL,
    [string]$TargetMode = "all-in-one",
    [bool]$ConvertPlugins = $true,
    [switch]$DryRunData,
    [string]$FushinbanBin = "fushinban"
)

$ErrorActionPreference = "Stop"

function Backup-CsvPaths {
    param(
        [string]$Csv,
        [string]$DestDir,
        [string]$Label
    )
    New-Item -ItemType Directory -Path $DestDir -Force | Out-Null
    $idx = 0
    foreach ($raw in ($Csv -split ",")) {
        $item = $raw.Trim()
        if ([string]::IsNullOrWhiteSpace($item)) { continue }
        if (-not (Test-Path -LiteralPath $item)) {
            throw "$Label path does not exist: $item"
        }
        $idx++
        $resolved = (Resolve-Path -LiteralPath $item).Path
        $leaf = Split-Path -Path $resolved -Leaf
        $dest = Join-Path $DestDir ("{0}-{1}" -f $idx, $leaf)
        Copy-Item -LiteralPath $resolved -Destination $dest -Recurse -Force
    }
}

function Get-CheckConfigObjectCount {
    param(
        [string]$FilePath,
        [string]$Key
    )
    $objLine = Select-String -LiteralPath $FilePath -Pattern '^Objects:' | Select-Object -First 1
    if (-not $objLine) { return $null }
    $m = [regex]::Match($objLine.Line, "(?:^|\s)$([regex]::Escape($Key))=(\d+)(?:\s|$)")
    if ($m.Success) { return [int]$m.Groups[1].Value }
    return $null
}

function Get-TimeperiodBlockCount {
    param([string]$DirPath)
    $total = 0
    $files = Get-ChildItem -LiteralPath $DirPath -Recurse -File -Filter "*.cfg" | Sort-Object FullName
    foreach ($f in $files) {
        $inTp = $false
        $isTemplate = $false
        foreach ($rawLine in (Get-Content -LiteralPath $f.FullName)) {
            $line = $rawLine -replace '[;#].*$', ''
            if (-not $inTp -and $line -match '^\s*define\s+timeperiod(?:\s|\{|$)') {
                $inTp = $true
                $isTemplate = $false
            }
            if ($inTp) {
                if ($line -match '^\s*register\s+0(?:\s|$)') {
                    $isTemplate = $true
                }
                if ($line.Contains('}')) {
                    if (-not $isTemplate) { $total++ }
                    $inTp = $false
                    $isTemplate = $false
                }
            }
        }
    }
    return $total
}

if (-not (Test-Path -LiteralPath $From -PathType Container)) {
    throw "-From directory does not exist: $From"
}

$absFrom = (Resolve-Path -LiteralPath $From).Path
if (-not (Test-Path -LiteralPath $To)) { New-Item -ItemType Directory -Path $To -Force | Out-Null }
$absTo = (Resolve-Path -LiteralPath $To).Path

if ($absFrom -eq $absTo) {
    throw "-To must be a different directory from -From so the original legacy config stays untouched."
}

$ts = (Get-Date).ToUniversalTime().ToString("yyyyMMddTHHmmssZ")
$backupDir = Join-Path $BackupRoot "migration-$ts"
if (Test-Path -LiteralPath $backupDir) {
    $backupDir = Join-Path $BackupRoot ("migration-{0}-{1}-{2}" -f $ts, $PID, (Get-Random -Maximum 9999))
}
New-Item -ItemType Directory -Path $backupDir -Force | Out-Null

Write-Host "=== [1/5] Archiving original legacy config, retention, logs & perfdata (untouched) ==="
$origCopy = Join-Path $backupDir "legacy-config-original"
Copy-Item -LiteralPath $absFrom -Destination $origCopy -Recurse -Force

if ($RetentionFile) {
    if (-not (Test-Path -LiteralPath $RetentionFile -PathType Leaf)) {
        throw "-RetentionFile does not exist: $RetentionFile"
    }
    Copy-Item -LiteralPath $RetentionFile -Destination (Join-Path $backupDir "retention.dat.orig") -Force
}

if ($LogFiles) {
    Backup-CsvPaths -Csv $LogFiles -DestDir (Join-Path $backupDir "legacy-logs-original") -Label "-LogFiles"
}

if ($PerfdataFiles) {
    Backup-CsvPaths -Csv $PerfdataFiles -DestDir (Join-Path $backupDir "legacy-perfdata-original") -Label "-PerfdataFiles"
}

$absBackupDir = (Resolve-Path -LiteralPath $backupDir).Path
$manifestPath = Join-Path $absBackupDir "SHA256SUMS"
Get-ChildItem -LiteralPath $absBackupDir -Recurse -File |
    Where-Object { $_.FullName -ne $manifestPath } |
    Sort-Object FullName |
    ForEach-Object {
        $h = Get-FileHash -LiteralPath $_.FullName -Algorithm SHA256
        $rel = $_.FullName.Substring($absBackupDir.Length + 1).Replace('\', '/')
        "$($h.Hash.ToLower())  ./$rel"
    } | Set-Content -LiteralPath $manifestPath -Encoding UTF8
Write-Host "Backup saved with SHA256SUMS at: $absBackupDir"

Write-Host "=== [2/5] Baseline native validation of untouched legacy config ==="
$baselinePath = Join-Path $absBackupDir "baseline-check.txt"
& $FushinbanBin check-config --config-dir $origCopy | Tee-Object -FilePath $baselinePath
if ($LASTEXITCODE -ne 0) { throw "Baseline check-config failed." }

Write-Host "=== [3/5] Converting legacy config -> canonical Fushinban config ==="
$convFlag = if ($ConvertPlugins) { "true" } else { "false" }
& $FushinbanBin migrate-config --from $origCopy --to $absTo --convert-plugins=$convFlag --target-mode=$TargetMode --json |
    Set-Content -LiteralPath (Join-Path $absBackupDir "migration-report.json") -Encoding UTF8
if ($LASTEXITCODE -ne 0) { throw "migrate-config failed." }

Write-Host "=== [4/5] Verifying object-count parity (hosts, services, contacts, commands, timeperiods) ==="
$migratedPath = Join-Path $absBackupDir "migrated-check.txt"
& $FushinbanBin check-config --config-dir $absTo | Tee-Object -FilePath $migratedPath
if ($LASTEXITCODE -ne 0) { throw "Migrated check-config failed." }

$parityFailed = $false
foreach ($obj in @("hosts", "services", "contacts", "commands")) {
    $baseCnt = Get-CheckConfigObjectCount -FilePath $baselinePath -Key $obj
    $migCnt = Get-CheckConfigObjectCount -FilePath $migratedPath -Key $obj
    Write-Host ("  {0}: baseline={1} migrated={2}" -f $obj, $(if ($null -eq $baseCnt) { "MISSING" } else { $baseCnt }), $(if ($null -eq $migCnt) { "MISSING" } else { $migCnt }))
    if ($null -eq $baseCnt -or $null -eq $migCnt -or $baseCnt -ne $migCnt) {
        [Console]::Error.WriteLine("ERROR: Parity mismatch for ${obj}: baseline=${baseCnt}, migrated=${migCnt}")
        $parityFailed = $true
    }
}

$baseTp = Get-CheckConfigObjectCount -FilePath $baselinePath -Key "timeperiods"
$migTp = Get-CheckConfigObjectCount -FilePath $migratedPath -Key "timeperiods"
if ($null -eq $baseTp -or $null -eq $migTp) {
    $baseTp = Get-CheckConfigObjectCount -FilePath $baselinePath -Key "time_periods"
    $migTp = Get-CheckConfigObjectCount -FilePath $migratedPath -Key "time_periods"
}
if ($null -eq $baseTp -or $null -eq $migTp) {
    Write-Warning "fushinban check-config omitted timeperiods=; falling back to scanning *.cfg files (unreferenced files may skew counts)."
    $baseTp = Get-TimeperiodBlockCount -DirPath $origCopy
    $migTp = Get-TimeperiodBlockCount -DirPath $absTo
}
Write-Host ("  timeperiods: baseline={0} migrated={1}" -f $baseTp, $migTp)
if ($null -eq $baseTp -or $null -eq $migTp -or $baseTp -ne $migTp) {
    [Console]::Error.WriteLine("ERROR: Parity mismatch for timeperiods: baseline=${baseTp}, migrated=${migTp}")
    $parityFailed = $true
}

if ($parityFailed) {
    [Console]::Error.WriteLine("ERROR: Object-count parity check FAILED. Aborting before cutover/import.")
    exit 1
}
Write-Host "Object-count parity verified: 100% match across hosts, services, contacts, commands, and timeperiods."

if ($RetentionFile -or $LogFiles -or $PerfdataFiles) {
    Write-Host "=== [5/5] Zero-loss runtime state, history & perfdata import ==="
    $importArgs = @("import-legacy-data")
    if ($RetentionFile) { $importArgs += @("--retention-file", $RetentionFile) }
    if ($LogFiles)      { $importArgs += @("--log-files", $LogFiles) }
    if ($PerfdataFiles) { $importArgs += @("--perfdata-files", $PerfdataFiles) }

    Write-Host "-- Dry-run verification --"
    & $FushinbanBin @importArgs --dry-run
    if ($LASTEXITCODE -ne 0) { throw "Dry-run import-legacy-data failed." }

    if (-not $DryRunData) {
        if (-not $DatabaseUrl) {
            throw "FUSHINBAN_DATABASE_URL (or -DatabaseUrl) is required unless -DryRunData is set."
        }
        # Pass database DSN strictly via environment variable (never CLI argv).
        $hadPrevDbEnv = Test-Path Env:FUSHINBAN_DATABASE_URL
        $prevDbEnv = $env:FUSHINBAN_DATABASE_URL
        try {
            $env:FUSHINBAN_DATABASE_URL = $DatabaseUrl
            & $FushinbanBin migrate
            if ($LASTEXITCODE -ne 0) { throw "Database migration failed." }
            & $FushinbanBin @importArgs --run-rollups=true
            if ($LASTEXITCODE -ne 0) { throw "import-legacy-data failed." }
        } finally {
            if ($hadPrevDbEnv) {
                $env:FUSHINBAN_DATABASE_URL = $prevDbEnv
            } else {
                Remove-Item Env:FUSHINBAN_DATABASE_URL -ErrorAction SilentlyContinue
            }
        }
    }
} else {
    Write-Host "=== [5/5] No runtime/log/perfdata files provided (skipped data import) ==="
}

Write-Host "Zero-loss migration complete. Original backup preserved at: $absBackupDir"
