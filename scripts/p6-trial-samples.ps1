#requires -Version 7.4
# Read-only resource sampling of an already running P6 trial. Never launch or
# stop an application, follow another installation, or serialize control records.
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Trial,
    [Parameter(Mandatory)][string]$OutputDirectory,
    [ValidateRange(0, 1440)][int]$Minutes = 480
)
$ErrorActionPreference = 'Stop'
if (!$IsWindows) { throw 'Requires the Windows P6 trial.' }
$app = (Resolve-Path -LiteralPath $Trial).Path
$lab = (Resolve-Path -LiteralPath "$PSScriptRoot\..\..\.p0").Path
if ((Split-Path $app) -ne $lab -or (Split-Path $app -Leaf) -notmatch '^p6-[a-f0-9]{8}$' -or
    (Get-Item -LiteralPath $app).LinkType) { throw 'Use a standalone P6 build in the lab.' }
$root = Join-Path $env:USERPROFILE '.cg6-try'
$profiles = @(Get-ChildItem -LiteralPath "$root\p" -Directory)
if ($profiles.Count -ne 2 -or (Get-Item -LiteralPath $root).LinkType -or
    (Get-Item -LiteralPath "$root\p").LinkType -or @($profiles | Where-Object LinkType).Count) {
    throw 'Expected the two dedicated P6 profiles.'
}
$records = @("$root\desktop-entry\control.json") + @($profiles | ForEach-Object { Join-Path $_.FullName 'control.json' })
$csv = Join-Path $OutputDirectory 'resources.csv'
if (Test-Path -LiteralPath $csv) { throw 'Choose a fresh output directory.' }
$clock = [Diagnostics.Stopwatch]::StartNew()
$last = 0
$first = $null
do {
    $owned = @(Get-Process -Name cage,mihomo,qemu-system-x86_64 -ErrorAction SilentlyContinue |
        Where-Object { $_.Path -and $_.Path.StartsWith("$app\", [StringComparison]::OrdinalIgnoreCase) })
    $controllers = @($owned | Where-Object Path -eq "$app\resources\cage.exe")
    $vms = @($owned | Where-Object ProcessName -eq 'qemu-system-x86_64')
    $proxies = @($owned | Where-Object ProcessName -eq 'mihomo')
    $ports = foreach ($record in $records) {
        $r = Get-Content -LiteralPath $record -Raw | ConvertFrom-Json
        if ($r.pid -notin $controllers.Id -or $r.port -lt 1 -or $r.port -gt 65535) { throw 'Trial controller missing.' }
        $r.port
    }
    $disks = @(foreach ($profile in $profiles) {
        Get-ChildItem -Path "$($profile.FullName)\state\lima\*\*" -File | Where-Object Name -eq 'disk'
    })
    $identity = ($owned | Sort-Object Id | ForEach-Object { "$($_.Id)/$($_.StartTime.Ticks)" }) -join ','
    if ($null -eq $first) { $first = $identity }
    $now = $clock.Elapsed.TotalSeconds
    [pscustomobject]@{
        time = Get-Date -Format o
        elapsed_s = [math]::Round($now, 2)
        gap_s = [math]::Round($now - $last, 2)
        processes = $owned.Count
        same_processes = $identity -eq $first
        vms = $vms.Count
        proxies = $proxies.Count
        distinct_control_ports = @($ports | Sort-Object -Unique).Count
        working_set_bytes = ($owned | Measure-Object WorkingSet64 -Sum).Sum
        vm_working_set_bytes = ($vms | Measure-Object WorkingSet64 -Sum).Sum
        disk_images = $disks.Count
        image_file_bytes = ($disks | Measure-Object Length -Sum).Sum
        lab_free_bytes = (Get-Item -LiteralPath $lab).PSDrive.Free
    } | Export-Csv -LiteralPath $csv -Append
    $last = $now
    if ($now -ge $Minutes * 60) { break }
    Start-Sleep -Seconds 30
} while ($true)
