<#
.SYNOPSIS
Reports whether the SpliceCache server on a port is running and ready.

.DESCRIPTION
Combines the PID file written by Start-SpliceCache.ps1 with what the server
itself answers: "splicecache-cli health --live" (the process responds),
"splicecache-cli health" (it is ready to serve) and
"splicecache-cli info --json" (version, mode, storage).

A server that was started by other means is reported as well, as long as
it answers on the given ports.

.PARAMETER Port
API port of the server (default 7410).

.PARAMETER AdminPort
Diagnostics port. Default: the port recorded by Start-SpliceCache.ps1,
otherwise Port + 2.

.PARAMETER StateDir
Folder given to Start-SpliceCache.ps1. Default: %LOCALAPPDATA%\SpliceCache.

.PARAMETER BinDir
Folder holding splicecache-cli.exe. Default: the parent folder of this script.

.PARAMETER CredentialsFile
File holding a token for "info". Not needed for a demo server; in other
modes pass a token file or set SPLICECACHE_TOKEN_FILE.

.PARAMETER Json
Print one JSON object instead of text.

.OUTPUTS
Exit code 0: running and ready.
Exit code 1: not running (nothing answers on the diagnostics port).
Exit code 4: running but not ready.
Other codes: the exit code of the failing splicecache-cli call
(3 means the credential was refused).
#>
[CmdletBinding()]
param(
    [ValidateRange(1, 65535)]
    [int]$Port = 7410,
    [ValidateRange(0, 65535)]
    [int]$AdminPort = 0,
    [string]$StateDir,
    [string]$BinDir,
    [string]$CredentialsFile,
    [switch]$Json
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'SpliceCache.Common.ps1')
Initialize-SpliceCacheConsole

$exitCode = 1
try {
    $bin = Resolve-SpliceCacheBinDir $BinDir
    $cli = Join-Path $bin ('splicecache-cli' + $script:SpliceCacheExe)
    $paths = Get-SpliceCachePaths (Get-SpliceCacheStateDir $StateDir) $Port
    $target = Resolve-SpliceCacheTarget (Read-SpliceCacheState $paths) $Port $AdminPort
    $process = Get-SpliceCacheProcess $paths
    $cliArgs = Get-SpliceCacheCliArguments -Port $target.Port -AdminPort $target.AdminPort `
        -BindAddress $target.BindAddress -RuntimeDir $target.RuntimeDir -CredentialsFile $CredentialsFile

    $live = Invoke-SpliceCacheNative -FilePath $cli -Arguments ($cliArgs + @('--timeout', '5s', 'health', '--live')) -TimeoutSeconds 15
    $alive = ($live.ExitCode -eq 0)
    $ready = $false
    $reason = ''
    $info = $null
    $infoError = ''
    $infoCode = 0
    if ($alive) {
        $health = Invoke-SpliceCacheNative -FilePath $cli -Arguments ($cliArgs + @('--timeout', '5s', 'health')) -TimeoutSeconds 15
        $ready = ($health.ExitCode -eq 0)
        if (-not $ready) { $reason = ($health.StdOut + $health.StdErr).Trim() }

        $reply = Invoke-SpliceCacheNative -FilePath $cli -Arguments ($cliArgs + @('--timeout', '5s', 'info', '--json')) -TimeoutSeconds 15
        $infoCode = $reply.ExitCode
        if ($infoCode -eq 0) {
            try { $info = $reply.StdOut | ConvertFrom-Json } catch { $infoError = 'the reply of "info --json" is not valid JSON' }
        } else {
            $infoError = $reply.StdErr.Trim()
        }
    } else {
        $reason = $live.StdErr.Trim()
    }

    if (-not $alive) {
        $exitCode = 1
    } elseif (-not $ready) {
        $exitCode = 4
    } elseif ($infoCode -ne 0) {
        $exitCode = $infoCode
    } else {
        $exitCode = 0
    }

    $processId = $null
    if ($process) { $processId = $process.Id }

    if ($Json) {
        $result = New-Object PSObject -Property @{
            port      = $target.Port
            adminPort = $target.AdminPort
            pid       = $processId
            alive     = $alive
            ready     = $ready
            reason    = $reason
            info      = $info
            infoError = $infoError
        }
        Write-Output ($result | ConvertTo-Json -Depth 8)
    } else {
        if ($process) {
            Write-Host ("process    running (PID {0}, started by Start-SpliceCache.ps1)" -f $process.Id)
        } elseif ($alive) {
            Write-Host 'process    running (not started by Start-SpliceCache.ps1 with this -StateDir; no PID file)'
        } elseif (Test-Path -LiteralPath $paths.PidFile -PathType Leaf) {
            Write-Host ("process    not running (stale PID file: {0})" -f $paths.PidFile)
        } else {
            Write-Host 'process    not running'
        }
        if ($alive) {
            Write-Host ("liveness   alive (diagnostics port {0})" -f $target.AdminPort)
            if ($ready) {
                Write-Host 'readiness  ready'
            } else {
                Write-Host ("readiness  NOT ready: {0}" -f $reason)
            }
            if ($info) {
                Write-Host ("version    {0} (commit {1}), mode {2}, status {3}" -f
                    $info.version.release, $info.version.commit, $info.mode, $info.status)
                Write-Host ("storage    {0} (persistent: {1})" -f $info.storage.backend, $info.storage.persistent)
            } else {
                Write-Host ("info       unavailable: {0}" -f $infoError)
            }
        } else {
            Write-Host ("liveness   no answer on diagnostics port {0}: {1}" -f $target.AdminPort, $reason)
        }
    }
} catch {
    Write-Host ("Status-SpliceCache: {0}" -f $_.Exception.Message)
    $exitCode = 1
}
exit $exitCode
