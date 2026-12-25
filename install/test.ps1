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

# Invoke-Install VARS [-Command COMMAND]: install.ps1 run as a file, or COMMAND, in which IEX stands for
# irm <install.ps1 on the fake server> | iex, with only these EMBER_ variables, in the case's home. Sets $script:out
# (stdout and stderr) and $script:status.
function Invoke-Install([hashtable]$vars = @{}, [string]$Command) {
    $psi = [Diagnostics.ProcessStartInfo]::new($shellPath)
    foreach ($arg in '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass') { $psi.ArgumentList.Add($arg) }
    if ($Command) {
        $psi.ArgumentList.Add('-Command')
        $psi.ArgumentList.Add($Command.Replace('IEX', "irm '$url/download/vscript/install.ps1' | iex"))
    } else {
        $psi.ArgumentList.Add('-File')
        $psi.ArgumentList.Add("$here\install.ps1")
    }
    $psi.UseShellExecute = $false
    $psi.WorkingDirectory = $script:userHome
    $psi.RedirectStandardOutput = $true
    $psi.RedirectStandardError = $true
    foreach ($name in @($psi.Environment.Keys)) {
        if ($name -like 'EMBER_*') { [void]$psi.Environment.Remove($name) }
    }
    # Started as a command, pwsh would reset it; inherited, Windows PowerShell 5.1 would load pwsh's modules.
    [void]$psi.Environment.Remove('PSModulePath')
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

# Get-SetAside DIR: the old binaries upgrades moved aside and could not remove yet.
function Get-SetAside([string]$dir) { @(Get-ChildItem -LiteralPath $dir -Filter '.ember.old.*' -Force) }

# Start-Ember EXE: EXE running until the process is killed, as an ember daemon would.
function Start-Ember([string]$exe) {
    $psi = [Diagnostics.ProcessStartInfo]::new($exe)
    $psi.ArgumentList.Add('wait')
    $psi.UseShellExecute = $false
    $psi.RedirectStandardInput = $true
    return [Diagnostics.Process]::Start($psi)
}

# Explorer reads the user PATH again after this broadcast, as after install.ps1's.
function Send-SettingChange {
    Add-Type -Namespace EmberTest -Name Native -MemberDefinition @'
[DllImport("user32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
public static extern IntPtr SendMessageTimeout(IntPtr hWnd, uint msg, UIntPtr wParam, string lParam, uint flags,
    uint timeout, out UIntPtr result);
'@
    $result = [UIntPtr]::Zero
    [void][EmberTest.Native]::SendMessageTimeout([IntPtr]0xffff, 0x1a, [UIntPtr]::Zero, 'Environment', 2, 5000, [ref]$result)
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
    New-Item -ItemType Directory -Path "$work\releases\script" | Out-Null
    Copy-Item -LiteralPath "$here\install.ps1" -Destination "$work\releases\script\install.ps1"

    Invoke-Go @('build', '-o', "$work\fakerelease.exe", './internal/tools/fakerelease')
    $server = Start-Process -PassThru -NoNewWindow -FilePath "$work\fakerelease.exe" `
        -ArgumentList '-dir', "`"$work\releases`"", '-url-file', "`"$work\url`"", '-lifetime', '10m'
    $deadline = (Get-Date).AddSeconds(10)
    while (-not (Test-Path -LiteralPath "$work\url")) {
        if ((Get-Date) -gt $deadline) { throw 'the fake release server did not start' }
        Start-Sleep -Milliseconds 100
    }
    $url = (Get-Content -LiteralPath "$work\url" -Raw).Trim()

    # Errors the fake server cannot cause, such as -OutFile failing to write on a full disk.
    $script:case = 'transient-errors'
    $install = [Management.Automation.Language.Parser]::ParseFile("$here\install.ps1", [ref]$null, [ref]$null)
    . ([scriptblock]::Create($install.Find({
        param($node) $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq 'Test-EmberTransient'
    }, $true).Extent.Text))
    $diskFull = [IO.IOException]::new('There is not enough space on the disk.', -2147024784)
    $httpRequest = { param($inner) [Net.Http.HttpRequestException]::new('An error occurred while sending the request.', $inner) }
    $errors = [ordered]@{
        'disk full writing -OutFile' = $false, [AggregateException]::new($diskFull)
        'disk full, unwrapped' = $false, $diskFull
        'TLS handshake' = $false, (& $httpRequest ([Security.Authentication.AuthenticationException]::new('handshake')))
        'TLS trust' = $false, [Net.WebException]::new('trust', [Net.WebExceptionStatus]::TrustFailure)
        'connection refused' = $true, (& $httpRequest ([Net.Sockets.SocketException]::new(10061)))
        'response cut short' = $true, (& $httpRequest ([IO.IOException]::new('The response ended prematurely.')))
        'body cut short during -OutFile' = $true, [AggregateException]::new([Net.Http.HttpIOException]::new(
            [Net.Http.HttpRequestError]::ResponseEnded, 'The response ended prematurely.'))
        'timeout' = $true, [Threading.Tasks.TaskCanceledException]::new('timeout')
        'connect failure in 5.1' = $true, [Net.WebException]::new('refused', [Net.WebExceptionStatus]::ConnectFailure)
        'connection reset inside WebException' = $true, [Net.WebException]::new('reset', [IO.IOException]::new('reset'),
            [Net.WebExceptionStatus]::UnknownError, $null)
    }
    foreach ($name in $errors.Keys) {
        $want, $exception = $errors[$name]
        if ((Test-EmberTransient $exception) -ne $want) { Fail "Test-EmberTransient on $name is not $want" }
    }
    Write-Host 'ok   network errors are transient; a full disk and TLS failures are not'

    Write-Host "install.ps1 under $Shell ($shellPath)"
    $script:userHome = $work
    Invoke-Install -Command "'Expand-Archive from Microsoft.PowerShell.Archive ' + (Get-Command Expand-Archive).Module.Version"
    Write-Host $script:out.Trim()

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
    if ((Get-SetAside $tools).Count) { Fail 'left the replaced binary behind' }
    Write-Host 'ok   upgrade replaces the installed binary'

    Remove-Item -LiteralPath "$script:userHome\ember-calls"
    Invoke-Install @{ EMBER_VERSION = '1.2.5'; EMBER_INSTALL_DIR = $tools }
    Assert-Failed
    Assert-Output 'checksum mismatch for ember_1.2.5_windows_amd64.zip'
    Assert-Output 'nothing was installed'
    Assert-Installed "$tools\ember.exe" 1.2.3
    Assert-Call ''
    Start-Case upgrade-while-running
    $tools = "$script:userHome\tools"
    Invoke-Install @{ EMBER_VERSION = '1.2.3'; EMBER_INSTALL_DIR = $tools }
    Assert-Succeeded
    $running = Start-Ember "$tools\ember.exe"
    try {
        Invoke-Install @{ EMBER_VERSION = '1.2.4-rc.1'; EMBER_INSTALL_DIR = $tools }
        Assert-Succeeded
        Assert-Installed "$tools\ember.exe" 1.2.4-rc.1
        Invoke-Install @{ EMBER_INSTALL_DIR = $tools }
        Assert-Succeeded
        Assert-Installed "$tools\ember.exe" 1.2.3
        if ((Get-SetAside $tools).Count -ne 1) { Fail "set aside: $(Get-SetAside $tools), want the running binary only" }
        if ($running.HasExited) { Fail 'the running ember exited' }
    } finally {
        $running.Kill()
        $running.WaitForExit()
        # An antivirus scan can hold the exe a moment after its process ends.
        Start-Sleep -Seconds 2
    }
    Invoke-Install @{ EMBER_INSTALL_DIR = $tools }
    Assert-Succeeded
    if ((Get-SetAside $tools).Count) { Fail "set aside: $(Get-SetAside $tools), want none once nothing runs" }
    Write-Host 'ok   upgrades replace a running ember twice, and the next one removes it'

    Start-Case relative-dir
    Set-ItemProperty -LiteralPath $envKey -Name Path -Type ExpandString -Value '%USERPROFILE%\ember-test-keep;C:\ember-test-keep;bin'
    Invoke-Install @{ EMBER_INSTALL_DIR = 'bin' }
    Assert-Succeeded
    Assert-Installed "$script:userHome\bin\ember.exe" 1.2.3
    Assert-UserPath 'bin', "$script:userHome\bin"
    Write-Host 'ok   a relative EMBER_INSTALL_DIR goes into the user PATH as a full path, a relative entry does not count'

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
        'dir-with-semicolon' = @{ vars = @{ EMBER_INSTALL_DIR = 'C:\ember;x' }; text = "EMBER_INSTALL_DIR must be a directory path without ';'" }
        'bad-version' = @{ vars = @{ EMBER_VERSION = '1.2.3/../x' }; text = 'EMBER_VERSION must be a release version' }
        'x86' = @{ vars = @{ PROCESSOR_ARCHITECTURE = 'x86' }; text = 'no ember release for x86 Windows' }
    }
    foreach ($name in $refusals.Keys) {
        Start-Case $name
        Invoke-Install $refusals[$name].vars
        Assert-Failed
        Assert-Output $refusals[$name].text
        Assert-NoOutput 'retrying'
        Assert-Missing "$script:userHome\AppData\Local\Programs"
        Assert-UserPath @()
    }
    Write-Host 'ok   a bad checksums.txt, archive, release, version or platform installs nothing, a 404 without retries'

    Start-Case transient-failures
    $failOnce = "$work\releases\latest", "$work\releases\1.2.3\checksums.txt", "$work\releases\1.2.3\ember_1.2.3_windows_amd64.zip"
    foreach ($file in $failOnce) { Set-Content -LiteralPath "$file.fail-once" -Value '' }
    Invoke-Install
    Assert-Succeeded
    Assert-Installed "$script:userHome\AppData\Local\Programs\ember\ember.exe" 1.2.3
    foreach ($what in "$url/latest", 'checksums.txt of release 1.2.3', 'ember_1.2.3_windows_amd64.zip of release 1.2.3') {
        Assert-Output "Could not get $what ("
    }
    Assert-Output 'retrying in 1 s'
    foreach ($file in $failOnce) { Assert-Missing "$file.fail-once" }
    Write-Host 'ok   a 503 from /latest, checksums.txt or the zip is retried and the install succeeds'

    Start-Case connection-refused
    $closed = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
    $closed.Start()
    $closedUrl = "http://127.0.0.1:$($closed.LocalEndpoint.Port)"
    $closed.Stop()
    Invoke-Install @{ EMBER_VERSION = '1.2.3'; EMBER_RELEASES_URL = $closedUrl }
    Assert-Failed
    Assert-Output 'retrying in 4 s'
    Assert-Output "cannot download checksums.txt of release 1.2.3 from $closedUrl"
    Assert-Missing "$script:userHome\AppData\Local\Programs"
    Write-Host 'ok   a refused connection is retried three times, then fails'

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
    Invoke-Install @{ EMBER_VERSION = '9.9.9' } -Command "IEX; 'still running after iex'"
    Assert-Failed
    Assert-Output 'ember install: cannot download'
    Assert-NoOutput 'still running after iex'
    Invoke-Install @{ EMBER_VERSION = '9.9.9' } -Command "try { IEX } catch { 'caught: ' + `$_ }; 'still running after iex'"
    Assert-Succeeded
    Assert-Output 'caught: ember install: cannot download'
    Assert-Output 'still running after iex'
    Start-Case iex
    Invoke-Install -Command "IEX; 'still running after iex'"
    Assert-Succeeded
    Assert-Output 'still running after iex'
    Assert-Installed "$script:userHome\AppData\Local\Programs\ember\ember.exe" 1.2.3
    Write-Host 'ok   irm | iex: a failure exits non-zero without closing the session, and an install works'

    Write-Host "install.ps1 under ${Shell}: all cases passed"
} finally {
    if ($server) { Stop-Process -InputObject $server -Force -ErrorAction SilentlyContinue }
    if ($null -eq $savedPath) {
        Remove-ItemProperty -LiteralPath $envKey -Name Path -ErrorAction SilentlyContinue
    } else {
        Set-ItemProperty -LiteralPath $envKey -Name Path -Value $savedPath -Type $savedKind
    }
    try { Send-SettingChange } catch { Write-Warning "user PATH restored; sign out and in if new terminals miss it ($_)" }
    Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
}
