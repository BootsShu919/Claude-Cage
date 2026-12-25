#requires -Version 7.4
[CmdletBinding()]
param(
    [ValidateRange(0, 1440)][int]$Minutes = 480,
    [string]$Lab = (Join-Path $PSScriptRoot '..\..\.p0')
)
$ErrorActionPreference = 'Stop'
$labRoot = (Resolve-Path -LiteralPath $Lab).Path
$run = Join-Path $labRoot ('soak-' + (Get-Date -Format 'yyyyMMdd-HHmmss'))
New-Item -ItemType Directory -Path $run | Out-Null
$exe = Join-Path $run 'cage.exe'
Copy-Item -LiteralPath "$labRoot\build\cage.exe" -Destination $exe
$log = Join-Path $run 'events.log'
$begin = Get-Date
$peak = 0L
$count = 0
$passed = $false
try {
    $job = Start-ThreadJob -ArgumentList $PSScriptRoot,$labRoot,$Minutes,$exe,$log -ScriptBlock {
        param($scripts,$labRoot,$minutes,$exe,$log)
        $ErrorActionPreference = 'Stop'
        & "$scripts\p0-windows.ps1" -Lab $labRoot -Action Soak -SoakMinutes $minutes -SoakExecutable $exe *> $log
        if ($LASTEXITCODE) { throw "Soak exit $LASTEXITCODE" }
    }
    do {
        $owned = @(Get-Process -Name cage -ErrorAction SilentlyContinue | Where-Object Path -eq $exe)
        $rss = [long]($owned | Measure-Object WorkingSet64 -Sum).Sum
        $peak = [math]::Max($peak,$rss)
        $count = [math]::Max($count,$owned.Count)
        [pscustomobject]@{time=Get-Date -Format o; owned=$owned.Count; working_set_bytes=$rss; free_disk_bytes=(Get-Item $run).PSDrive.Free} |
            Export-Csv -LiteralPath "$run\samples.csv" -Append
        $null = Wait-Job -Job $job -Timeout $(if ($Minutes -lt 5) { 2 } else { 30 })
    } while ($job.State -in 'NotStarted','Running')
    Receive-Job -Job $job -ErrorAction Stop
    $passed = $job.State -eq 'Completed' -and (Select-String -LiteralPath $log -Pattern '^PASS$' -Quiet)
} finally {
    Start-Sleep -Seconds 2
    $left = @(Get-Process -Name cage -ErrorAction SilentlyContinue | Where-Object Path -eq $exe).Count
    $summary = [ordered]@{
        scope='gateway and controllers only, no VM'; started=$begin.ToString('o'); ended=(Get-Date -Format o)
        target_minutes=$Minutes; passed=($passed -and $left -eq 0)
        peak_working_set_bytes=$peak; peak_processes=$count; remaining_processes=$left
        detail=(Select-String -LiteralPath $log -Pattern 'controller start A=' -ErrorAction SilentlyContinue).Line
    }
    $summary | ConvertTo-Json | Set-Content -LiteralPath "$run\summary.json" -Encoding utf8
    $summary
}
if (!$summary.passed) { throw "See $log" }
