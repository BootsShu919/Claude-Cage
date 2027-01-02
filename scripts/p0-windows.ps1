#requires -Version 7.4
# Use a private toolchain for P0. No installer, system PATH change or user profile launch.
[CmdletBinding()]
param(
    [ValidateSet('Check', 'Build', 'Test', 'Controllers', 'Projects', 'Gateway', 'Egress', 'Identity', 'Tree', 'Bridge', 'Trial', 'Extended', 'Soak', 'OfflineVM')]
    [string]$Action = 'Check',
    [string]$SoakExecutable,
    [switch]$TrialInstaller,
    [ValidateRange(0, 1440)][int]$SoakMinutes = 0,
    [string]$Lab = (Join-Path $PSScriptRoot '..\..\.p0')
)
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $true
if (!$IsWindows) { throw 'P0 requires Windows.' }
$labRoot = (Resolve-Path -LiteralPath $Lab).Path
$repo = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
$settings = @{
    PATH = "$labRoot\go\bin;$labRoot\dotnet;$labRoot\7z;$labRoot\pylib\bin;$labRoot\venv\Scripts;$env:ProgramFiles\Git\bin;$env:PATH"
    DOTNET_ROOT = "$labRoot\dotnet"
    DOTNET_CLI_HOME = "$labRoot\dotnetHome"
    DOTNET_CLI_TELEMETRY_OPTOUT = '1'
    NUGET_PACKAGES = "$labRoot\nuget"
    UV_CACHE_DIR = "$labRoot\uv"
    UV_PYTHON_DOWNLOADS = 'never'
    GOPATH = "$labRoot\gp"
    GOCACHE = "$labRoot\gc"
    CGO_ENABLED = '0'
    GOMAXPROCS = '4'
    CLAUDE_CAGE_CONFIG = "$labRoot\guard\config.json"
    npm_config_cache = "$labRoot\npm"
    TMP = "$labRoot\t"
    TEMP = "$labRoot\t"
    PYTHONPATH = "$labRoot\cdlib"
    PYTHONUTF8 = '1'
}
$previous = @{}
Push-Location $repo
try {
    foreach ($key in $settings.Keys) {
        $previous[$key] = [Environment]::GetEnvironmentVariable($key)
        [Environment]::SetEnvironmentVariable($key, $settings[$key], 'Process')
    }
    New-Item -ItemType Directory -Force $env:TMP | Out-Null
    foreach ($file in 'go\bin\go.exe','dotnet\dotnet.exe','venv\Scripts\python3.exe','pylib\bin\uv.exe') {
        if (!(Test-Path -LiteralPath (Join-Path $labRoot $file))) { throw "Missing P0 dependency: $file" }
    }
    go version
    dotnet --version
    python3 --version
    uv --version
    node --version
    npm.cmd --version
    if ($Action -eq 'Tree') {
        # Disposable browser context and synthetic gateway. No installed Cage profile or VM.
        $module = Join-Path $labRoot 'p5-ui\node_modules\playwright-core'
        $edge = Join-Path ${env:ProgramFiles(x86)} 'Microsoft\Edge\Application\msedge.exe'
        foreach ($key in 'CAGE_PLAYWRIGHT_MODULE','CAGE_TEST_BROWSER','CAGE_TEST_BROWSER_PATH','CAGE_P5_SCREENSHOT') {
            $previous[$key] = [Environment]::GetEnvironmentVariable($key)
        }
        $env:CAGE_PLAYWRIGHT_MODULE = $env:CAGE_PLAYWRIGHT_MODULE ?? $module
        $env:CAGE_TEST_BROWSER_PATH = $env:CAGE_TEST_BROWSER_PATH ?? $edge
        $env:CAGE_TEST_BROWSER = 'chromium'
        $env:CAGE_P5_SCREENSHOT = Join-Path $labRoot 'p5-ui.png'
        if (!(Test-Path -LiteralPath $env:CAGE_PLAYWRIGHT_MODULE) -or !(Test-Path -LiteralPath $env:CAGE_TEST_BROWSER_PATH)) {
            throw 'Install the private browser test dependencies described in docs/p5-project-tree.md.'
        }
        node --test ui/src/project-tree-state.test.mjs
        go test -count=1 -run '^TestProjectTree' ./internal/workbench
        dotnet build desktop/windows/Cage.Windows.csproj -p:RestoreLockedMode=true -p:NuGetAudit=false -o "$labRoot\p5-win"
        Push-Location ui
        try { node scripts/project-tree-smoke.mjs }
        finally { Pop-Location }
    }
    if ($Action -eq 'Bridge') {
        $out = Join-Path $labRoot 'p6-bridge'
        dotnet build desktop/windows/Cage.Windows.csproj -c Release -p:CageBridgeTests=true -p:RestoreLockedMode=true -p:NuGetAudit=false -o $out
        & (Join-Path $out 'Cage.BridgeTests.exe')
    }
    if ($Action -eq 'Extended') {
        # CLI fixtures create their own homes and require the generic VM driver.
        # Never fall back to the logged-in user's default config.
        $previous['USERPROFILE'] = $env:USERPROFILE
        $previous['HOME'] = $env:HOME
        $env:USERPROFILE = Join-Path $labRoot 'guard'
        $env:HOME = $env:USERPROFILE
        $env:CLAUDE_CAGE_CONFIG = $null
        $env:PATH = "$labRoot\bin\runtime\qemu;$env:PATH"
        go test -p 2 -count=1 -timeout 6m ./internal/agentcli/... ./internal/appupdate/... ./internal/cli/... ./internal/cliconversation ./internal/clipboardfiles ./internal/containerenv ./internal/controlapi ./internal/desktop ./internal/mobilelink/... ./internal/remotehost
    }
    if ($Action -eq 'Soak') {
        $previous['CAGE_P2_TEST_EXE'] = $env:CAGE_P2_TEST_EXE
        $previous['CAGE_P6_SOAK'] = $env:CAGE_P6_SOAK
        $env:CAGE_P2_TEST_EXE = if ($SoakExecutable) { (Resolve-Path -LiteralPath $SoakExecutable).Path } else { Join-Path $labRoot 'build/cage.exe' }
        $env:CAGE_P6_SOAK = "${SoakMinutes}m"
        go test -count=1 -timeout "$($SoakMinutes + 6)m" -v -run '^TestProjectGatewayExecutable$' ./internal/workbench
    }
    if ($Action -eq 'Gateway') {
        $exe = Join-Path $labRoot 'build/cage.exe'
        if (!(Test-Path -LiteralPath $exe)) { throw 'Run -Action Build first.' }
        $previous['CAGE_P2_TEST_EXE'] = $env:CAGE_P2_TEST_EXE
        $env:CAGE_P2_TEST_EXE = $exe
        go test -count=1 -v -run '^TestProjectGateway' ./internal/workbench
    }
    if ($Action -eq 'Identity') {
        node --test ui/src/project-account-state.test.mjs
        go test -p 2 -count=5 -v -run '^TestProjectIdentity' ./internal/workbench
    }
    if ($Action -eq 'Egress') {
        go test -p 2 -count=5 -v -run '^Test(ProjectExit|ProjectWatchdog|PersistentExit|PublicIPv4)' ./internal/projectenv ./internal/projectexit ./internal/cage ./internal/workbench
    }
    if ($Action -eq 'Projects') {
        go test -count=1 -v ./internal/projectenv
        go test -count=1 -v -run '^(TestManagedProjectDualController|TestManagedProjectRejectsSecondGrantBeforeSSH|TestManagedInvocationRequiresController)$' ./internal/workbench ./cmd/cage
    }
    if ($Action -eq 'Controllers') {
        go test -count=1 -v -run '^(TestProjectEnvironmentDualController|TestAppCloneIndependentFirstRun)$' ./internal/workbench
    }
    if ($Action -eq 'OfflineVM') {
        $sum = Get-Content "$labRoot\debian.sum" | Where-Object { $_ -match '  debian-13-genericcloud-amd64\.qcow2$' }
        if (!$sum) { throw 'Debian SHA512 entry missing' }
        python3 scripts/p0-dual-vm.py --qemu "$labRoot\bin\runtime\qemu\qemu-system-x86_64.exe" --image "$labRoot\debian.qcow2" --sha512 ($sum -split ' ')[0] --output "$labRoot\runs"
    }
    if ($Action -eq 'Test') {
        npm.cmd --prefix ui run lint
        npm.cmd --prefix ui test
        dotnet run --project desktop/windows.tests/Cage.Windows.Tests.csproj
        go test -p 2 -count=1 -timeout 9m ./internal/desktopclient ./internal/workbench ./internal/storagepath ./internal/managedproxy ./internal/exitpolicy ./internal/cage ./internal/projectenv ./internal/projectexit ./cmd/cage
    }
    if ($Action -in 'Build','Trial') {
        . ./scripts/windows-common.ps1
        npm.cmd --prefix ui run build
        $ver = (Get-Content internal/limaembed/lima-version -Raw).Trim()
        $assets = 'internal\limaembed\assets'
        New-Item -ItemType Directory -Force "$repo\$assets" | Out-Null
        $guest = "$labRoot\lima-guestagent"
        $osBefore = $env:GOOS
        $archBefore = $env:GOARCH
        try {
            $env:GOOS = 'linux'
            $env:GOARCH = 'amd64'
            go build -trimpath -ldflags "-s -w -X github.com/lima-vm/lima/v2/pkg/version.Version=$ver" -o $guest github.com/lima-vm/lima/v2/cmd/lima-guestagent
            $inputFile = [IO.File]::OpenRead($guest)
            try {
                $out = [IO.File]::Create("$repo\$assets\lima-guestagent.Linux-x86_64.gz")
                try {
                    $gzip = [IO.Compression.GZipStream]::new($out, [IO.Compression.CompressionLevel]::Fastest)
                    try { $inputFile.CopyTo($gzip) } finally { $gzip.Dispose() }
                } finally { $out.Dispose() }
            } finally { $inputFile.Dispose() }
        } finally {
            $env:GOOS = $osBefore
            $env:GOARCH = $archBefore
        }
        # Materialize tracked template aliases only in the ignored embed directory.
        # Windows can check out Git symlinks as plain files containing a relative path.
        $templates = "$repo\third_party\lima\templates"
        $aliases = @{}
        foreach ($line in (git ls-files -s third_party/lima/templates)) {
            if ($line -match '^120000\s+([0-9a-f]+)\s+0\tthird_party/lima/templates/(.*)$') {
                $aliases[$Matches[2]] = git cat-file blob $Matches[1]
            }
        }
        foreach ($file in Get-ChildItem $templates -Recurse -File -Force) {
            $rel = [IO.Path]::GetRelativePath($templates, $file.FullName).Replace('\','/')
            $src = $file.FullName
            if ($aliases.ContainsKey($rel)) {
                $src = [IO.Path]::GetFullPath((Join-Path $file.DirectoryName $aliases[$rel]))
                if (!$src.StartsWith("$templates\", [StringComparison]::OrdinalIgnoreCase)) { throw 'Invalid template link' }
            }
            $dest = "$repo\$assets\templates\$rel"
            New-Item -ItemType Directory -Force (Split-Path $dest) | Out-Null
            [IO.File]::Copy($src, $dest, $true)
        }
        New-CageTailnetAssets (Get-Command go).Source $labRoot
        $tags = 'external_hcs,external_wsl2,yq_noxml,yq_nolua,yq_noini,yq_nohcl,yq_notoml,yq_noprops,yq_nocsv,yq_nouri,yq_nobase64,yq_nosh,yq_noshell'
        # Leave the running integration fixture's bin directory alone.
        $exe = "$labRoot\build\cage.exe"
        $flags = "-s -w -X github.com/lima-vm/lima/v2/pkg/version.Version=$ver"
        if ($Action -eq 'Trial') {
            $app = Join-Path $labRoot ('s6-' + [guid]::NewGuid().ToString('N').Substring(0,8))
            $resources = Join-Path $app 'resources'
            New-Item -ItemType Directory -Path $resources | Out-Null
            $exe = Join-Path $resources 'cage.exe'
            $flags += ' -X main.trialBuild=yes'
            $env:CLAUDE_CAGE_CONFIG = Join-Path $env:USERPROFILE '.cg6-try/config.json'
        }
        go build -trimpath -tags $tags -ldflags $flags -o $exe ./cmd/cage
        & $exe verify-vm-assets
        & $exe verify-web-assets
        if ($Action -eq 'Trial') {
            $runtime = Join-Path $labRoot 'dist\$_56_\resources'
            foreach ($leaf in 'licenses','runtime','dependencies.json','mihomo.exe') {
                Copy-Item -LiteralPath (Join-Path $runtime $leaf) -Destination $resources -Recurse
            }
            $version = (Get-Content VERSION -Raw).Trim() + '.s6'
            $revision = git rev-parse --short=8 HEAD
            dotnet publish desktop/windows/Cage.Windows.csproj -c Release -r win-x64 --self-contained true -p:CageTrial=true -p:NuGetAudit=false -p:RestoreLockedMode=true "-p:Version=$version" "-p:InformationalVersion=$version+$revision" -o $app
            Copy-Item -LiteralPath 'LICENSE' -Destination $app
            Copy-Item -LiteralPath 'docs/p6-trial.md' -Destination "$app\README.md"
            Copy-Item -LiteralPath 'scripts/p6-migrate.ps1' -Destination $app
            # Fresh publish and a strict allow-list: never archive profiles,
            # the smoke output, runtime logs, or either of the test workspaces.
            $zip = "$app-win-x64.zip"
            Push-Location $app
            try {
                & "$labRoot\7z\7z.exe" a -tzip -mx=3 -mmt=2 -bso0 $zip Cage.exe resources LICENSE README.md p6-migrate.ps1
                & "$labRoot\7z\7z.exe" t -bso0 $zip
            } finally { Pop-Location }
            $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $zip).Hash
            "$hash  $(Split-Path $zip -Leaf)" | Set-Content -LiteralPath "$zip.sha256" -Encoding ascii
            Write-Output "TRIAL=$app"
            if ($TrialInstaller) {
                $setup = "$app-win-x64-Setup.exe"
                makensis.exe /V2 /INPUTCHARSET UTF8 "/DAPP=$app" "/DBUILD=$(Split-Path $app -Leaf)" "/DOUTPUT=$setup" packaging/windows/CageTrial.nsi
                $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $setup).Hash
                "$hash  $(Split-Path $setup -Leaf)" | Set-Content -LiteralPath "$setup.sha256" -Encoding ascii
                Write-Output "SETUP=$setup"
            }
        }
    }
} finally {
    foreach ($key in $previous.Keys) {
        [Environment]::SetEnvironmentVariable($key, $previous[$key], 'Process')
    }
    Pop-Location
}
