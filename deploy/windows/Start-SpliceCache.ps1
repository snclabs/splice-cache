<#
.SYNOPSIS
Starts splicecache-server as a background process of the current user.

.DESCRIPTION
The server is started without a window and keeps running after this script
returns and after the console is closed. It is a managed background process,
not a Windows service: it does not start at boot or sign-in and is not
restarted if it stops.

The process id is recorded in <StateDir>\splicecache-<Port>.pid, the start
settings in splicecache-<Port>.json, and the server output in
<StateDir>\logs\. Use Status-SpliceCache.ps1 and Stop-SpliceCache.ps1 with
the same -Port (and -StateDir, when given here).

Without -Mode and -ConfigPath the server runs in demo mode, which needs no
configuration.

.PARAMETER Mode
demo, standard or full. Passed to the server as --mode.

.PARAMETER Port
API port (default 7410). Always passed to the server, so it overrides
server.port in a configuration file.

.PARAMETER AdminPort
Diagnostics port (default: Port + 2, that is 7412). Always passed to the
server, so it overrides server.admin_port in a configuration file.

.PARAMETER BindAddress
Address to listen on. Default: the server's own default (127.0.0.1) or the
value in the configuration file.

.PARAMETER ConfigPath
Configuration file for standard or full mode.

.PARAMETER BinDir
Folder holding splicecache-server.exe and splicecache-cli.exe. Default: the
parent folder of this script (release archive layout).

.PARAMETER MaxMemoryMB
Memory cap of the server in MiB. It is handed to the server as the
environment variable SPLICECACHE_RESOURCES__MAX_MEMORY=<n>MiB, which
overrides resources.max_memory in the configuration file. 0 (default) leaves
the setting alone.

.PARAMETER StateDir
Folder for the PID file, state file and logs.
Default: %LOCALAPPDATA%\SpliceCache.

.PARAMETER RuntimeDir
Passed to the server as --runtime-dir: where a demo server writes the
credential for the local CLI. Default: the server's own default.

.PARAMETER WaitSeconds
How long to wait for the server to report ready (default 30). 0 returns
right after the process was started.

.OUTPUTS
Exit code 0: started and ready (or started, with -WaitSeconds 0).
Exit code 1: a server recorded for this port is already running, or the
script itself failed.
Exit code 4: the process is running but was not ready in time; it is left
running. Check Status-SpliceCache.ps1 and the error log.
Any other code: the server exited during startup; this is its exit code
(2 means invalid configuration or a port that is in use).

.EXAMPLE
.\Start-SpliceCache.ps1

.EXAMPLE
.\Start-SpliceCache.ps1 -ConfigPath 'C:\SpliceCache\splicecache.yaml' -MaxMemoryMB 2048
#>
[CmdletBinding()]
param(
    [ValidateSet('demo', 'standard', 'full')]
    [string]$Mode,
    [ValidateRange(1, 65535)]
    [int]$Port = 7410,
    [ValidateRange(0, 65535)]
    [int]$AdminPort = 0,
    [string]$BindAddress,
    [string]$ConfigPath,
    [string]$BinDir,
    [ValidateRange(0, 16777216)]
    [int]$MaxMemoryMB = 0,
    [string]$StateDir,
    [string]$RuntimeDir,
    [ValidateRange(0, 3600)]
    [int]$WaitSeconds = 30
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'SpliceCache.Common.ps1')
Initialize-SpliceCacheConsole

$exitCode = 1
try {
    $bin = Resolve-SpliceCacheBinDir $BinDir
    $server = Join-Path $bin ('splicecache-server' + $script:SpliceCacheExe)
    $cli = Join-Path $bin ('splicecache-cli' + $script:SpliceCacheExe)
    $state = Get-SpliceCacheStateDir $StateDir
    $paths = Get-SpliceCachePaths $state $Port
    if ($AdminPort -eq 0) { $AdminPort = $Port + 2 }
    if ($AdminPort -gt 65535) { throw "the diagnostics port $AdminPort is out of range; pass -AdminPort" }

    $running = Get-SpliceCacheProcess $paths
    if ($running) {
        Write-Host ("SpliceCache is already running on port {0} (PID {1}). Stop it with Stop-SpliceCache.ps1 -Port {0}." -f $Port, $running.Id)
        exit 1
    }
    Remove-SpliceCacheState $paths

    $arguments = @()
    $workDir = $state
    if ($ConfigPath) {
        if (-not (Test-Path -LiteralPath $ConfigPath -PathType Leaf)) {
            Write-Host "The configuration file does not exist: $ConfigPath"
            exit 2
        }
        $ConfigPath = (Resolve-Path -LiteralPath $ConfigPath).ProviderPath
        $workDir = Split-Path -Parent $ConfigPath
        $arguments += @('--config', $ConfigPath)
    }
    if ($Mode) {
        $arguments += @('--mode', $Mode)
    } elseif (-not $ConfigPath) {
        $arguments += @('--mode', 'demo')
    }
    $arguments += @('--port', [string]$Port, '--admin-port', [string]$AdminPort)
    if ($BindAddress) { $arguments += @('--bind', $BindAddress) }
    if ($RuntimeDir) {
        if (-not (Test-Path -LiteralPath $RuntimeDir -PathType Container)) {
            $null = New-Item -ItemType Directory -Path $RuntimeDir -Force
        }
        $RuntimeDir = (Resolve-Path -LiteralPath $RuntimeDir).ProviderPath
        $arguments += @('--runtime-dir', $RuntimeDir)
    }

    # Keep the output of the previous run as *.log.1.
    if (-not (Test-Path -LiteralPath $paths.LogDir -PathType Container)) {
        $null = New-Item -ItemType Directory -Path $paths.LogDir -Force
    }
    foreach ($log in @($paths.OutLog, $paths.ErrLog)) {
        if (Test-Path -LiteralPath $log -PathType Leaf) {
            Move-Item -LiteralPath $log -Destination ($log + '.1') -Force
        }
    }

    $startArgs = @{
        FilePath               = $server
        ArgumentList           = (Join-SpliceCacheArguments $arguments)
        WorkingDirectory       = $workDir
        RedirectStandardOutput = $paths.OutLog
        RedirectStandardError  = $paths.ErrLog
        PassThru               = $true
    }
    if ($script:SpliceCacheExe) { $startArgs['WindowStyle'] = 'Hidden' }

    # The server inherits this environment. The memory cap is set for the
    # child only and restored afterwards.
    $memoryName = 'SPLICECACHE_RESOURCES__MAX_MEMORY'
    $previousMemory = [Environment]::GetEnvironmentVariable($memoryName, 'Process')
    try {
        if ($MaxMemoryMB -gt 0) {
            [Environment]::SetEnvironmentVariable($memoryName, ("{0}MiB" -f $MaxMemoryMB), 'Process')
        }
        $process = Start-Process @startArgs
    } finally {
        # Passing $null to a .NET string parameter turns it into "", and
        # PowerShell 7.5 and later keep an empty variable instead of deleting
        # it. Remove the variable when there was none before.
        if ($null -eq $previousMemory) {
            Remove-Item -LiteralPath "Env:$memoryName" -ErrorAction SilentlyContinue
        } else {
            [Environment]::SetEnvironmentVariable($memoryName, $previousMemory, 'Process')
        }
    }
    # Keep a handle so the exit code can be read if the server stops early.
    $null = $process.Handle

    [System.IO.File]::WriteAllText($paths.PidFile, [string]$process.Id)
    $record = New-Object PSObject -Property @{
        pid         = $process.Id
        port        = $Port
        adminPort   = $AdminPort
        bindAddress = [string]$BindAddress
        mode        = [string]$Mode
        configPath  = [string]$ConfigPath
        runtimeDir  = [string]$RuntimeDir
        maxMemoryMB = $MaxMemoryMB
        binDir      = $bin
        outLog      = $paths.OutLog
        errLog      = $paths.ErrLog
        started     = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
    }
    [System.IO.File]::WriteAllText($paths.StateFile, ($record | ConvertTo-Json))

    $cliArgs = Get-SpliceCacheCliArguments -Port $Port -AdminPort $AdminPort -BindAddress $BindAddress -RuntimeDir $RuntimeDir
    $ready = $false
    $reason = ''
    $deadline = (Get-Date).AddSeconds($WaitSeconds)
    while ($WaitSeconds -gt 0) {
        if ($process.HasExited) {
            $code = $process.ExitCode
            if ($null -eq $code -or $code -eq 0) { $code = 1 }
            Write-Host ("splicecache-server exited during startup with code {0}. Its messages:" -f $process.ExitCode)
            if (Test-Path -LiteralPath $paths.ErrLog -PathType Leaf) {
                Get-Content -LiteralPath $paths.ErrLog -Encoding UTF8 -Tail 20 | ForEach-Object { Write-Host "  $_" }
            }
            Remove-SpliceCacheState $paths
            exit $code
        }
        $health = Invoke-SpliceCacheNative -FilePath $cli -Arguments ($cliArgs + @('--timeout', '3s', 'health')) -TimeoutSeconds 10
        if ($health.ExitCode -eq 0) {
            $ready = $true
            break
        }
        $reason = ($health.StdOut + $health.StdErr).Trim()
        if ((Get-Date) -ge $deadline) { break }
        Start-Sleep -Milliseconds 300
    }

    Write-Host ("SpliceCache started (PID {0})." -f $process.Id)
    Write-Host ("  API          {0}:{1}" -f (Get-SpliceCacheHost $BindAddress), $Port)
    Write-Host ("  diagnostics  {0}:{1}" -f (Get-SpliceCacheHost $BindAddress), $AdminPort)
    Write-Host ("  log          {0}" -f $paths.ErrLog)
    Write-Host ("  PID file     {0}" -f $paths.PidFile)
    if ($WaitSeconds -eq 0) {
        Write-Host '  readiness    not checked (-WaitSeconds 0)'
        $exitCode = 0
    } elseif ($ready) {
        Write-Host '  readiness    ready'
        $exitCode = 0
    } else {
        Write-Host ("  readiness    NOT ready after {0} seconds: {1}" -f $WaitSeconds, $reason)
        Write-Host '  The process was left running. Check Status-SpliceCache.ps1 and the log.'
        $exitCode = 4
    }
} catch {
    Write-Host ("Start-SpliceCache: {0}" -f $_.Exception.Message)
    $exitCode = 1
}
exit $exitCode
