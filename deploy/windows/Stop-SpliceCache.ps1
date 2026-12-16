<#
.SYNOPSIS
Stops the SpliceCache server on a port.

.DESCRIPTION
Asks the server to shut down gracefully with
"splicecache-cli shutdown --grace <n>s": it stops accepting work, lets
requests in progress finish within the grace period, then exits.

If that request fails (no admin credential, server not answering) or the
process is still there after the grace period, the process recorded in the
PID file is stopped forcibly. A forced stop is not graceful: requests in
progress are cut off.

.PARAMETER Port
API port of the server (default 7410).

.PARAMETER AdminPort
Diagnostics port. Default: the port recorded by Start-SpliceCache.ps1,
otherwise Port + 2.

.PARAMETER GraceSeconds
Grace period for requests in progress (default 30).

.PARAMETER StateDir
Folder given to Start-SpliceCache.ps1. Default: %LOCALAPPDATA%\SpliceCache.

.PARAMETER BinDir
Folder holding splicecache-cli.exe. Default: the parent folder of this script.

.PARAMETER CredentialsFile
File holding an admin token. Not needed for a demo server started by
Start-SpliceCache.ps1 as the same user; in other modes pass the admin token
file or set SPLICECACHE_TOKEN_FILE.

.PARAMETER Force
Skip the graceful request and stop the recorded process immediately.

.OUTPUTS
Exit code 0: the server is stopped (or was not running). A warning is
printed when the stop had to be forced.
Exit code 1: the server could not be stopped.
Other codes: no PID file exists and the graceful request failed; this is
the exit code of "splicecache-cli shutdown" (3 means the credential was
refused or is missing).
#>
[CmdletBinding()]
param(
    [ValidateRange(1, 65535)]
    [int]$Port = 7410,
    [ValidateRange(0, 65535)]
    [int]$AdminPort = 0,
    [ValidateRange(0, 3600)]
    [int]$GraceSeconds = 30,
    [string]$StateDir,
    [string]$BinDir,
    [string]$CredentialsFile,
    [switch]$Force
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'SpliceCache.Common.ps1')
Initialize-SpliceCacheConsole

function Test-SpliceCacheAlive {
    param([string]$Cli, [string[]]$CliArgs)
    $live = Invoke-SpliceCacheNative -FilePath $Cli -Arguments ($CliArgs + @('--timeout', '3s', 'health', '--live')) -TimeoutSeconds 10
    return ($live.ExitCode -eq 0)
}

$exitCode = 1
try {
    $bin = Resolve-SpliceCacheBinDir $BinDir
    $cli = Join-Path $bin ('splicecache-cli' + $script:SpliceCacheExe)
    $paths = Get-SpliceCachePaths (Get-SpliceCacheStateDir $StateDir) $Port
    $target = Resolve-SpliceCacheTarget (Read-SpliceCacheState $paths) $Port $AdminPort
    $process = Get-SpliceCacheProcess $paths
    $cliArgs = Get-SpliceCacheCliArguments -Port $target.Port -AdminPort $target.AdminPort `
        -BindAddress $target.BindAddress -RuntimeDir $target.RuntimeDir -CredentialsFile $CredentialsFile

    if (-not $process -and -not (Test-SpliceCacheAlive $cli $cliArgs)) {
        Remove-SpliceCacheState $paths
        Write-Host ("SpliceCache is not running on port {0}." -f $Port)
        exit 0
    }

    $graceful = $false
    $requestCode = 0
    if (-not $Force) {
        $request = Invoke-SpliceCacheNative -FilePath $cli `
            -Arguments ($cliArgs + @('shutdown', '--grace', ("{0}s" -f $GraceSeconds))) -TimeoutSeconds 30
        $requestCode = $request.ExitCode
        if ($requestCode -eq 0) {
            # The grace period, plus time for the process to close its listeners.
            $deadline = (Get-Date).AddSeconds($GraceSeconds + 15)
            while ((Get-Date) -lt $deadline) {
                if ($process) {
                    if ($process.HasExited) { $graceful = $true; break }
                } elseif (-not (Test-SpliceCacheAlive $cli $cliArgs)) {
                    $graceful = $true
                    break
                }
                Start-Sleep -Milliseconds 300
            }
            if (-not $graceful) {
                Write-Warning ("the server was still running {0} seconds after the shutdown request" -f ($GraceSeconds + 15))
            }
        } else {
            Write-Warning ("the graceful shutdown request failed (exit code {0}): {1}" -f $requestCode, $request.StdErr.Trim())
        }
    }

    if ($graceful) {
        Remove-SpliceCacheState $paths
        Write-Host ("SpliceCache on port {0} stopped gracefully." -f $Port)
        exit 0
    }

    if (-not $process) {
        Write-Host ("SpliceCache on port {0} was not started by Start-SpliceCache.ps1 with this -StateDir, so there is no recorded process to stop." -f $Port)
        if ($requestCode -ne 0) { exit $requestCode }
        exit 1
    }

    Write-Warning ("stopping PID {0} forcibly; requests in progress are cut off" -f $process.Id)
    if (-not $process.HasExited) {
        Stop-Process -Id $process.Id -Force -ErrorAction SilentlyContinue
        $null = $process.WaitForExit(15000)
    }
    if ($process.HasExited) {
        Remove-SpliceCacheState $paths
        Write-Host ("SpliceCache on port {0} stopped (forced)." -f $Port)
        $exitCode = 0
    } else {
        Write-Host ("SpliceCache (PID {0}) could not be stopped." -f $process.Id)
        $exitCode = 1
    }
} catch {
    Write-Host ("Stop-SpliceCache: {0}" -f $_.Exception.Message)
    $exitCode = 1
}
exit $exitCode
