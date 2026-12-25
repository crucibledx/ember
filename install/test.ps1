#Requires -Version 7
# AC-41: runs install.ps1 against a fake release server (internal/tools/fakerelease) that serves zips of a stand-in
# ember (internal/tools/fakeember), and checks what it installs, prints and refuses, and the user PATH it writes.
#
# Usage: pwsh -File install/test.ps1 [-Shell powershell|pwsh], on Windows. -Shell is the PowerShell that runs
# install.ps1: Windows PowerShell 5.1 (the default, what most irm | iex users have) or PowerShell 7. Needs Go. Stops
# at the first failing case. It changes the user PATH in the registry while it runs and restores it afterwards.
param(
    [ValidateSet('powershell', 'pwsh')]
    [string]$Shell = 'powershell'
)
$ErrorActionPreference = 'Stop'
if (-not $IsWindows) { throw 'install/test.ps1 runs on Windows; install/test.sh covers macOS and Linux' }

$here = $PSScriptRoot
$repo = Split-Path -Parent $here
$work = Join-Path ([IO.Path]::GetTempPath()) ('ember-install-test-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $work | Out-Null
$shellPath = (Get-Command $Shell).Source
$envKey = 'HKCU:\Environment'
$savedPath = (Get-Item -LiteralPath $envKey).GetValue('Path', $null, 'DoNotExpandEnvironmentNames')
$savedKind = if ($null -ne $savedPath) { (Get-Item -LiteralPath $envKey).GetValueKind('Path') }
$server = $null
$script:case = ''
$script:out = ''
$script:status = 0
$script:userHome = ''

function Fail([string]$message) {
    throw "FAIL ${script:case}: $message`n$($script:out -replace '(?m)^', '    | ')"
}

function Invoke-Go([string[]]$arguments) {
    Push-Location $repo
    try {
        & go @arguments
        if ($LASTEXITCODE -ne 0) { throw "go $arguments failed" }
    } finally {
        Pop-Location
    }
}

# New-Release VERSION [DRY_RUN_EXIT]: the windows/amd64 zip of a stand-in ember and its checksums.txt.
function New-Release([string]$version, [int]$dryRunExit = 0, [switch]$WithoutBinary) {
    $dir = Join-Path $work "releases\$version"
    $stage = Join-Path $work "stage\$version"
    New-Item -ItemType Directory -Force -Path $dir, "$stage\bin", "$stage\share\ember" | Out-Null
    Invoke-Go @('build', '-ldflags', "-X main.version=$version -X main.dryRunExit=$dryRunExit",
        '-o', "$stage\bin\ember.exe", './internal/tools/fakeember')
    Set-Content -LiteralPath "$stage\share\ember\collector.yaml" -Value 'receivers: {}'
    $zip = Join-Path $dir "ember_${version}_windows_amd64.zip"
    $content = if ($WithoutBinary) { "$stage\share" } else { "$stage\bin", "$stage\share" }
    Compress-Archive -Path $content -DestinationPath $zip
    $hash = (Get-FileHash -LiteralPath $zip -Algorithm SHA256).Hash.ToLowerInvariant()
    Add-Content -LiteralPath "$dir\checksums.txt" -Value "$hash  $(Split-Path -Leaf $zip)"
}

# Start-Case NAME: a new case with an empty home, and the user PATH reset to two entries, one of them unexpanded.
function Start-Case([string]$name) {
    $script:case = $name
    $script:out = ''
    $script:userHome = Join-Path $work "home\$name"
    New-Item -ItemType Directory -Path "$script:userHome\AppData\Local" | Out-Null
    Set-ItemProperty -LiteralPath $envKey -Name Path -Type ExpandString -Value '%USERPROFILE%\ember-test-keep;C:\ember-test-keep'
}

# Invoke-Install VARS [-Iex]: install.ps1 run as a file, or piped to iex as irm | iex does, with only these EMBER_
# variables. Sets $script:out (stdout and stderr) and $script:status.
function Invoke-Install([hashtable]$vars = @{}, [switch]$Iex) {
    $psi = [Diagnostics.ProcessStartInfo]::new($shellPath)
    foreach ($arg in '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass') { $psi.ArgumentList.Add($arg) }
    if ($Iex) {
        $psi.ArgumentList.Add('-Command')
        $psi.ArgumentList.Add("Get-Content -Raw -LiteralPath '$here\install.ps1' | Invoke-Expression; 'still running after iex'")
    } else {
        $psi.ArgumentList.Add('-File')
        $psi.ArgumentList.Add("$here\install.ps1")
    }
    $psi.UseShellExecute = $false
    $psi.RedirectStandardOutput = $true
    $psi.RedirectStandardError = $true
    foreach ($name in @($psi.Environment.Keys)) {
        if ($name -like 'EMBER_*') { [void]$psi.Environment.Remove($name) }
    }
    $psi.Environment['LOCALAPPDATA'] = "$script:userHome\AppData\Local"
    $psi.Environment['EMBER_RELEASES_URL'] = $url
    $psi.Environment['EMBER_FAKE_CALLS'] = "$script:userHome\ember-calls"
    $psi.Environment['PROCESSOR_ARCHITECTURE'] = 'AMD64'
    [void]$psi.Environment.Remove('PROCESSOR_ARCHITEW6432')
    foreach ($name in $vars.Keys) { $psi.Environment[$name] = $vars[$name] }
    $process = [Diagnostics.Process]::Start($psi)
    $stdout = $process.StandardOutput.ReadToEndAsync()
    $stderr = $process.StandardError.ReadToEndAsync()
    if (-not $process.WaitForExit(120000)) {
        $process.Kill($true)
        Fail 'install.ps1 did not finish within 2 minutes'
    }
    $script:out = $stdout.Result + $stderr.Result
    $script:status = $process.ExitCode
}

function Assert-Succeeded { if ($script:status -ne 0) { Fail "exit $script:status, want 0" } }
function Assert-Failed { if ($script:status -eq 0) { Fail 'exit 0, want an error' } }
function Assert-Output([string]$text) { if (-not $script:out.Contains($text)) { Fail "output lacks: $text" } }
function Assert-NoOutput([string]$text) { if ($script:out.Contains($text)) { Fail "output has: $text" } }
function Assert-Missing([string]$path) { if (Test-Path -LiteralPath $path) { Fail "$path exists" } }

# Assert-Installed EXE VERSION: EXE is the stand-in of that release.
function Assert-Installed([string]$exe, [string]$version) {
    if (-not (Test-Path -LiteralPath $exe -PathType Leaf)) { Fail "$exe is missing" }
    $got = & $exe version
    if ($got -ne "ember $version (test, unknown) otelcol 0.0.0 windows/amd64") { Fail "$exe version: $got, want $version" }
    $left = @(Get-ChildItem -LiteralPath (Split-Path -Parent $exe) -Filter '.ember.install.*' -Force)
    if ($left.Count) { Fail "left $($left[0].FullName)" }
}

function Assert-Call([string]$want) {
    $file = "$script:userHome\ember-calls"
    $got = if (Test-Path -LiteralPath $file) { ((Get-Content -LiteralPath $file) -join "`n") } else { '' }
    if ($got -ne $want) { Fail "ember was called with [$got], want [$want]" }
}

# Assert-UserPath ENTRY...: the user PATH in the registry, still REG_EXPAND_SZ with %USERPROFILE% unexpanded.
function Assert-UserPath([string[]]$entries) {
    $key = Get-Item -LiteralPath $envKey
    $want = (@('%USERPROFILE%\ember-test-keep', 'C:\ember-test-keep') + $entries) -join ';'
    $got = $key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
    if ($got -ne $want) { Fail "user PATH is '$got', want '$want'" }
    if ($key.GetValueKind('Path') -ne 'ExpandString') { Fail "user PATH is $($key.GetValueKind('Path')), want ExpandString" }
}

try {
    New-Release 1.2.3
    New-Release 1.2.4-rc.1
    New-Release 1.3.0 -dryRunExit 2
    New-Release 1.2.5
    Add-Content -LiteralPath "$work\releases\1.2.5\ember_1.2.5_windows_amd64.zip" -Value 'tampered'
    New-Release 1.2.6
    Set-Content -LiteralPath "$work\releases\1.2.6\checksums.txt" -Value ''
    New-Release 1.2.7 -WithoutBinary
    New-Release 1.2.8
    Remove-Item -LiteralPath "$work\releases\1.2.8\ember_1.2.8_windows_amd64.zip"
    Set-Content -LiteralPath "$work\releases\latest" -Value '1.2.3'

    Invoke-Go @('build', '-o', "$work\fakerelease.exe", './internal/tools/fakerelease')
    $server = Start-Process -PassThru -NoNewWindow -FilePath "$work\fakerelease.exe" `
        -ArgumentList '-dir', "$work\releases", '-url-file', "$work\url", '-lifetime', '10m'
    $deadline = (Get-Date).AddSeconds(10)
    while (-not (Test-Path -LiteralPath "$work\url")) {
        if ((Get-Date) -gt $deadline) { throw 'the fake release server did not start' }
        Start-Sleep -Milliseconds 100
    }
    $url = (Get-Content -LiteralPath "$work\url" -Raw).Trim()
    Write-Host "install.ps1 under $Shell ($shellPath)"

    Start-Case latest-default-dir
    $default = "$script:userHome\AppData\Local\Programs\ember"
    Invoke-Install
    Assert-Succeeded
    Assert-Installed "$default\ember.exe" 1.2.3
    Assert-Output 'Downloading ember 1.2.3 for windows/amd64'
    Assert-Output "Added $default to your user PATH"
    Assert-Output 'dry run: no changes'
    Assert-Output "& '$default\ember.exe' setup --endpoint"
    Assert-Call "version`nsetup --dry-run"
    Assert-UserPath $default
    Write-Host 'ok   latest release into %LOCALAPPDATA%\Programs\ember, user PATH added, setup --dry-run only'

    Invoke-Install
    Assert-Succeeded
    Assert-NoOutput 'to your user PATH'
    Assert-UserPath $default
    Write-Host 'ok   a rerun keeps one PATH entry'

    Start-Case pinned-dir-on-path
    $tools = "$script:userHome\tools"
    Invoke-Install @{ EMBER_VERSION = 'v1.2.4-rc.1'; EMBER_INSTALL_DIR = $tools; Path = "$tools;$env:Path" }
    Assert-Succeeded
    Assert-Installed "$tools\ember.exe" 1.2.4-rc.1
    Assert-Output '  ember setup --endpoint'
    Assert-UserPath $tools
    Write-Host 'ok   EMBER_VERSION and EMBER_INSTALL_DIR, user PATH added'

    Invoke-Install @{ EMBER_INSTALL_DIR = $tools }
    Assert-Succeeded
    Assert-Installed "$tools\ember.exe" 1.2.3
    Assert-Missing "$tools\ember.exe.old"
    Write-Host 'ok   upgrade replaces the installed binary'

    Remove-Item -LiteralPath "$script:userHome\ember-calls"
    Invoke-Install @{ EMBER_VERSION = '1.2.5'; EMBER_INSTALL_DIR = $tools }
    Assert-Failed
    Assert-Output 'checksum mismatch for ember_1.2.5_windows_amd64.zip'
    Assert-Output 'nothing was installed'
    Assert-Installed "$tools\ember.exe" 1.2.3
    Assert-Call ''
    Start-Case checksum-mismatch-fresh
    Invoke-Install @{ EMBER_VERSION = '1.2.5' }
    Assert-Failed
    Assert-Output 'checksum mismatch'
    Assert-Missing "$script:userHome\AppData\Local\Programs"
    Assert-UserPath @()
    Write-Host 'ok   checksum mismatch exits non-zero and installs nothing'

    $refusals = [ordered]@{
        'not-in-checksums' = @{ vars = @{ EMBER_VERSION = '1.2.6' }; text = 'checksums.txt of release 1.2.6 does not list' }
        'archive-without-binary' = @{ vars = @{ EMBER_VERSION = '1.2.7' }; text = 'has no bin/ember.exe; nothing was installed' }
        'missing-archive' = @{ vars = @{ EMBER_VERSION = '1.2.8' }; text = 'cannot download ember_1.2.8_windows_amd64.zip' }
        'missing-release' = @{ vars = @{ EMBER_VERSION = '9.9.9' }; text = 'cannot download checksums.txt of release 9.9.9' }
        'bad-version' = @{ vars = @{ EMBER_VERSION = '1.2.3/../x' }; text = 'EMBER_VERSION must be a release version' }
        'x86' = @{ vars = @{ PROCESSOR_ARCHITECTURE = 'x86' }; text = 'no ember release for x86 Windows' }
    }
    foreach ($name in $refusals.Keys) {
        Start-Case $name
        Invoke-Install $refusals[$name].vars
        Assert-Failed
        Assert-Output $refusals[$name].text
        Assert-Missing "$script:userHome\AppData\Local\Programs"
        Assert-UserPath @()
    }
    Write-Host 'ok   a bad checksums.txt, archive, release, version or platform installs nothing'

    Start-Case no-published-release
    Remove-Item -LiteralPath "$work\releases\latest"
    Invoke-Install
    Assert-Failed
    Assert-Output 'no published release'
    Assert-Output 'set EMBER_VERSION'
    Set-Content -LiteralPath "$work\releases\latest" -Value '1.2.3'
    Write-Host 'ok   no published release asks for EMBER_VERSION'

    Start-Case unwritable-dir
    Set-Content -LiteralPath "$script:userHome\file" -Value ''
    Invoke-Install @{ EMBER_INSTALL_DIR = "$script:userHome\file\ember" }
    Assert-Failed
    Assert-Output "cannot create $script:userHome\file\ember"
    Assert-UserPath @()
    Write-Host 'ok   an unusable install directory fails'

    Start-Case dry-run-fails
    Invoke-Install @{ EMBER_VERSION = '1.3.0' }
    Assert-Succeeded
    Assert-Output 'ember setup --dry-run exited 2'
    Assert-Installed "$script:userHome\AppData\Local\Programs\ember\ember.exe" 1.3.0
    Write-Host 'ok   a failing setup --dry-run is reported, the install stands'

    foreach ($arch in @{ PROCESSOR_ARCHITECTURE = 'ARM64' }, @{ PROCESSOR_ARCHITECTURE = 'x86'; PROCESSOR_ARCHITEW6432 = 'AMD64' }) {
        Start-Case "platform-$($arch.Values -join '-')"
        Invoke-Install $arch
        Assert-Succeeded
        Assert-Installed "$script:userHome\AppData\Local\Programs\ember\ember.exe" 1.2.3
        if ($arch.PROCESSOR_ARCHITECTURE -eq 'ARM64') { Assert-Output 'Windows on Arm' }
    }
    Write-Host 'ok   Windows on Arm and 32-bit PowerShell get the amd64 build'

    Start-Case iex-failure
    Invoke-Install @{ EMBER_VERSION = '9.9.9' } -Iex
    Assert-Output 'ember install: cannot download'
    Assert-Output 'still running after iex'
    Start-Case iex
    Invoke-Install -Iex
    Assert-Succeeded
    Assert-Output 'still running after iex'
    Assert-Installed "$script:userHome\AppData\Local\Programs\ember\ember.exe" 1.2.3
    Write-Host 'ok   through iex, a failure leaves the session running and an install works'

    Write-Host "install.ps1 under ${Shell}: all cases passed"
} finally {
    if ($server) { Stop-Process -InputObject $server -Force -ErrorAction SilentlyContinue }
    if ($null -eq $savedPath) {
        Remove-ItemProperty -LiteralPath $envKey -Name Path -ErrorAction SilentlyContinue
    } else {
        Set-ItemProperty -LiteralPath $envKey -Name Path -Value $savedPath -Type $savedKind
    }
    Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
}
