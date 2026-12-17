# Shared functions for Start-, Status-, Stop-SpliceCache.ps1 and Smoke.ps1.
# Dot-sourced by those scripts; not meant to be run on its own.
#
# This file and the scripts that load it contain ASCII characters only, so
# Windows PowerShell 5.1 reads them the same way regardless of the system
# code page. They also run on PowerShell 7.

Set-StrictMode -Version 2.0

# Executables carry ".exe" on Windows only (PowerShell 7 also runs elsewhere).
$script:SpliceCacheExe = ''
if ($env:OS -eq 'Windows_NT') { $script:SpliceCacheExe = '.exe' }

function Initialize-SpliceCacheConsole {
    # The binaries print UTF-8. Without this, non-ASCII output (for example
    # Korean answers) is shown and captured with the wrong characters.
    try {
        [Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)
    } catch {
        # No console is attached (some hosts); captured output is still
        # decoded as UTF-8 by Invoke-SpliceCacheNative.
    }
    $global:OutputEncoding = New-Object System.Text.UTF8Encoding($false)
}

function Resolve-SpliceCacheBinDir {
    param([string]$BinDir)

    $server = 'splicecache-server' + $script:SpliceCacheExe
    $cli = 'splicecache-cli' + $script:SpliceCacheExe
    if ($BinDir) {
        $candidates = @($BinDir)
    } else {
        # Release archive: the scripts are in windows\ next to the binaries.
        # Source tree: the binaries are in dist\windows-<arch>\.
        $root = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
        $candidates = @(
            (Split-Path -Parent $PSScriptRoot),
            $PSScriptRoot,
            (Join-Path (Join-Path $root 'dist') 'windows-amd64'),
            (Join-Path (Join-Path $root 'dist') 'windows-arm64')
        )
    }
    foreach ($dir in $candidates) {
        if ((Test-Path -LiteralPath (Join-Path $dir $server) -PathType Leaf) -and
            (Test-Path -LiteralPath (Join-Path $dir $cli) -PathType Leaf)) {
            return (Resolve-Path -LiteralPath $dir).ProviderPath
        }
    }
    throw ("{0} and {1} were not found in: {2}. Pass -BinDir with the folder that holds them." -f
        $server, $cli, ($candidates -join '; '))
}

function Get-SpliceCacheStateDir {
    param([string]$StateDir)

    if (-not $StateDir) {
        if (-not $env:LOCALAPPDATA) {
            throw 'LOCALAPPDATA is not set. Pass -StateDir with a folder for the PID file and logs.'
        }
        $StateDir = Join-Path $env:LOCALAPPDATA 'SpliceCache'
    }
    if (-not (Test-Path -LiteralPath $StateDir -PathType Container)) {
        $null = New-Item -ItemType Directory -Path $StateDir -Force
    }
    return (Resolve-Path -LiteralPath $StateDir).ProviderPath
}

function Get-SpliceCachePaths {
    param([string]$StateDir, [int]$Port)

    $logs = Join-Path $StateDir 'logs'
    return New-Object PSObject -Property @{
        PidFile   = Join-Path $StateDir ("splicecache-{0}.pid" -f $Port)
        StateFile = Join-Path $StateDir ("splicecache-{0}.json" -f $Port)
        LogDir    = $logs
        OutLog    = Join-Path $logs ("splicecache-{0}.out.log" -f $Port)
        ErrLog    = Join-Path $logs ("splicecache-{0}.err.log" -f $Port)
    }
}

function Read-SpliceCacheState {
    # Returns the state recorded by Start-SpliceCache.ps1, or $null.
    param($Paths)

    if (-not (Test-Path -LiteralPath $Paths.StateFile -PathType Leaf)) { return $null }
    try {
        return [System.IO.File]::ReadAllText($Paths.StateFile) | ConvertFrom-Json
    } catch {
        Write-Warning ("ignoring unreadable state file {0}: {1}" -f $Paths.StateFile, $_.Exception.Message)
        return $null
    }
}

function Get-SpliceCacheProcess {
    # Returns the server process recorded in the PID file, or $null when the
    # file is missing, the process is gone, or the PID now belongs to
    # another program.
    param($Paths)

    if (-not (Test-Path -LiteralPath $Paths.PidFile -PathType Leaf)) { return $null }
    $text = ([System.IO.File]::ReadAllText($Paths.PidFile)).Trim()
    $id = 0
    if (-not [int]::TryParse($text, [ref]$id)) { return $null }
    $process = Get-Process -Id $id -ErrorAction SilentlyContinue
    if (-not $process) { return $null }
    if ($process.ProcessName -ne 'splicecache-server') { return $null }
    return $process
}

function Remove-SpliceCacheState {
    param($Paths)

    foreach ($file in @($Paths.PidFile, $Paths.StateFile)) {
        if (Test-Path -LiteralPath $file) { Remove-Item -LiteralPath $file -Force }
    }
}

function ConvertTo-SpliceCacheArgument {
    # Quotes one argument the way Windows programs parse a command line, so
    # values with spaces or non-ASCII characters arrive unchanged.
    param([string]$Value)

    if ($Value -ne '' -and $Value -notmatch '[\s"]') { return $Value }
    $escaped = $Value -replace '(\\*)"', '$1$1\"'
    $escaped = $escaped -replace '(\\+)$', '$1$1'
    return '"' + $escaped + '"'
}

function Join-SpliceCacheArguments {
    param([string[]]$Arguments)

    return (($Arguments | ForEach-Object { ConvertTo-SpliceCacheArgument $_ }) -join ' ')
}

function Invoke-SpliceCacheNative {
    # Runs a program, waits for it, and returns its exit code, standard
    # output and standard error as UTF-8 text. Nothing is written to the
    # console and no PowerShell error is raised for output on standard error.
    param(
        [string]$FilePath,
        [string[]]$Arguments = @(),
        [int]$TimeoutSeconds = 60
    )

    $info = New-Object System.Diagnostics.ProcessStartInfo
    $info.FileName = $FilePath
    $info.Arguments = Join-SpliceCacheArguments $Arguments
    $info.UseShellExecute = $false
    $info.CreateNoWindow = $true
    $info.RedirectStandardOutput = $true
    $info.RedirectStandardError = $true
    $info.StandardOutputEncoding = New-Object System.Text.UTF8Encoding($false)
    $info.StandardErrorEncoding = New-Object System.Text.UTF8Encoding($false)

    $process = New-Object System.Diagnostics.Process
    $process.StartInfo = $info
    $null = $process.Start()
    $stdout = $process.StandardOutput.ReadToEndAsync()
    $stderr = $process.StandardError.ReadToEndAsync()
    if (-not $process.WaitForExit($TimeoutSeconds * 1000)) {
        try { $process.Kill() } catch { }
        $process.WaitForExit()
        return New-Object PSObject -Property @{
            ExitCode = 5
            StdOut   = $stdout.Result
            StdErr   = ("timed out after {0} seconds`n{1}" -f $TimeoutSeconds, $stderr.Result)
        }
    }
    $process.WaitForExit()
    return New-Object PSObject -Property @{
        ExitCode = $process.ExitCode
        StdOut   = $stdout.Result
        StdErr   = $stderr.Result
    }
}

function Get-SpliceCacheHost {
    # Address the CLI uses to reach a server bound to $BindAddress.
    param([string]$BindAddress)

    if (-not $BindAddress -or $BindAddress -eq '0.0.0.0') { return '127.0.0.1' }
    if ($BindAddress -eq '::') { return '[::1]' }
    if ($BindAddress.Contains(':') -and -not $BindAddress.StartsWith('[')) { return '[' + $BindAddress + ']' }
    return $BindAddress
}

function Get-SpliceCacheCliArguments {
    # Global CLI options for the server on $Port: addresses, and a credential
    # when one is known. Otherwise the CLI falls back to SPLICECACHE_TOKEN_FILE
    # or to the credential a demo server wrote for this user.
    param(
        [int]$Port,
        [int]$AdminPort,
        [string]$BindAddress,
        [string]$RuntimeDir,
        [string]$CredentialsFile
    )

    $hostName = Get-SpliceCacheHost $BindAddress
    $arguments = @(
        '--addr', ("{0}:{1}" -f $hostName, $Port),
        '--admin-addr', ("{0}:{1}" -f $hostName, $AdminPort)
    )
    if (-not $CredentialsFile -and $RuntimeDir) {
        $local = Join-Path $RuntimeDir ("local-{0}.json" -f $Port)
        if (Test-Path -LiteralPath $local -PathType Leaf) { $CredentialsFile = $local }
    }
    if ($CredentialsFile) { $arguments += @('--credentials-file', $CredentialsFile) }
    return $arguments
}

function Resolve-SpliceCacheTarget {
    # Combines the parameters of Status/Stop with what Start recorded.
    # Explicit parameters win over the state file.
    param($State, [int]$Port, [int]$AdminPort)

    $target = New-Object PSObject -Property @{
        Port        = $Port
        AdminPort   = $AdminPort
        BindAddress = ''
        RuntimeDir  = ''
    }
    if ($State) {
        if ($target.AdminPort -eq 0) { $target.AdminPort = [int]$State.adminPort }
        $target.BindAddress = [string]$State.bindAddress
        $target.RuntimeDir = [string]$State.runtimeDir
    }
    if ($target.AdminPort -eq 0) { $target.AdminPort = $Port + 2 }
    return $target
}
