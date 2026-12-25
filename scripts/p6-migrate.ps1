#requires -Version 7.4
[CmdletBinding()]
param(
    [ValidateSet('Move','Return','Recover')][string]$Action = 'Move',
    [string]$ID
)
$ErrorActionPreference = 'Stop'
$exe = Join-Path $PSScriptRoot 'resources\cage.exe'
if (!(Test-Path -LiteralPath $exe)) { throw '请从解压后的 P6 试用包执行向导。' }
function Invoke-TrialMigration([string[]]$Arguments) {
    $result = & $exe project-migrate @Arguments
    if ($LASTEXITCODE -ne 0) { throw '无法继续。请核对项目已停止、目录授权和空间。如果上次操作中断，请用 -Action Recover 检查。' }
    $result | ConvertFrom-Json
}
$original = $env:CLAUDE_CAGE_CONFIG
$mode = $env:CAGE_P6_TRIAL
try {
    $env:CAGE_P6_TRIAL = 'trial'
    $env:CLAUDE_CAGE_CONFIG = Join-Path $env:USERPROFILE '.cg6-try\config.json'
    Write-Host "只处理 P6 独立试用数据。请先停止项目并退出试用窗口。"
    if ($Action -eq 'Move') {
        $dir = Read-Host '试用版原共享环境中已登记的项目文件夹绝对路径'
        $name = Read-Host '新隔离项目名称'
        $plan = Invoke-TrialMigration @('preview',$dir,$name)
        $plan | Select-Object id,source,workspace,name,files,phase | Format-List | Out-Host
        Write-Host '只转移此目录的共享授权。源文件不移动，代理、账号和浏览器资料不会复制。请保存上面的 id 以便撤销。'
        if ((Read-Host '输入 MOVE 确认，其他输入退出') -ceq 'MOVE') {
            Invoke-TrialMigration @('apply',$dir,$name,$plan.confirmation)
        }
    } else {
        if ($Action -eq 'Recover') { $plan = Invoke-TrialMigration @('pending') }
        else {
            if (!$ID) { $ID = Read-Host '迁移 id' }
            $plan = Invoke-TrialMigration @('changes',$ID)
        }
        $plan | Select-Object id,source,workspace,name,files,phase | Format-List | Out-Host
        if ($plan.phase -eq 'returned') { return }
        foreach ($change in $plan.changes) { Write-Host $change }
        Write-Host '新项目将封存，不能再次启动。将恢复旧共享授权，保留当前目录所有变化。'
        if ((Read-Host '输入 RETURN 确认，其他输入退出') -ceq 'RETURN') {
            Invoke-TrialMigration @('undo',$plan.id,$plan.confirmation)
        }
    }
} finally {
    $env:CLAUDE_CAGE_CONFIG = $original
    $env:CAGE_P6_TRIAL = $mode
}
