<#
.SYNOPSIS
End-to-end smoke test of the Windows binaries and of the Start, Status and
Stop scripts.

.DESCRIPTION
Starts a demo server on free loopback ports. Its PID file, logs and CLI
credential go to a temporary folder whose name contains a space and Korean
characters, so the handling of such paths is part of the test. A server you
already run, and its files, are never touched.

What is checked:
  1. Start-SpliceCache.ps1 starts the server and it becomes ready
  2. "ping" replies PONG
  3. three demo questions (Korean text) give the expected amounts, and the
     third one is answered entirely from results stored by the first two
  4. "stats --json" returns valid JSON
  5. Status-SpliceCache.ps1 reports ready
  6. Stop-SpliceCache.ps1 stops the server gracefully
  7. a second start on the same ports succeeds
  8. a server started on a port that is in use fails and names the port
  9. Stop-SpliceCache.ps1 -Force stops the server

.PARAMETER BinDir
Folder holding splicecache-server.exe and splicecache-cli.exe. Default: the
parent folder of this script.

.OUTPUTS
Exit code 0 when every check passed, 1 otherwise.
#>
[CmdletBinding()]
param(
    [string]$BinDir
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'SpliceCache.Common.ps1')
Initialize-SpliceCacheConsole

$script:Step = 0

function Write-Pass {
    param([string]$Message)
    $script:Step++
    Write-Host ("ok   {0}  {1}" -f $script:Step, $Message)
}

function Get-FreePorts {
    param([int]$Count)
    $listeners = @()
    $ports = @()
    try {
        for ($i = 0; $i -lt $Count; $i++) {
            $listener = New-Object System.Net.Sockets.TcpListener([System.Net.IPAddress]::Loopback, 0)
            $listener.Start()
            $listeners += $listener
            $ports += ([System.Net.IPEndPoint]$listener.LocalEndpoint).Port
        }
    } finally {
        foreach ($listener in $listeners) { $listener.Stop() }
    }
    return $ports
}

function ConvertFrom-Utf8Base64 {
    # The questions are stored encoded so that this file stays ASCII.
    param([string]$Text)
    return [System.Text.Encoding]::UTF8.GetString([System.Convert]::FromBase64String($Text))
}

# The three demo questions, in Korean:
#   A  Alpha and Beta in Seoul, one instance each for 100 hours: the price of each and the total
#   B  Gamma and Alpha in Seoul, one instance each for 100 hours: which costs more, and by how much
#   C  Beta and Gamma in Seoul, one instance each for 100 hours: the total
$questions = @(
    @{ Label = 'A'; Field = 'total'; Amount = 30000; Reused = 0; Computed = 2
       Text = '7ISc7Jq47JeQ7IScIEFscGhh7JmAIEJldGHrpbwg7ZWcIOuMgOyUqSDqsIHqsIEgMTAw7Iuc6rCEIOyTsOuptCDqsIHqsIEg7Ja866eI6rOgIO2VqeqzhOuKlD8=' },
    @{ Label = 'B'; Field = 'difference'; Amount = 20000; Reused = 1; Computed = 1
       Text = '7ISc7Jq4IOq4sOykgCDqsJDrp4jrnpEg7JWM7YyM66W8IO2VnCDrjIDslKkgMTAw7Iuc6rCEIOuPjOumrOuptCDslrTripAg7Kq97J20IOyWvOuniOuCmCDruYTsi7g/' },
    @{ Label = 'C'; Field = 'total'; Amount = 50000; Reused = 2; Computed = 0
       Text = '7ISc7Jq47JeQ7IScIEJldGEg7ZWcIOuMgOyZgCBHYW1tYSDtlZwg64yA66W8IOqwgeqwgSAxMDDsi5zqsIQg7JO0IOy0neyVoeydgD8=' }
)

$work = $null
$started = $false
$exitCode = 1
$start = Join-Path $PSScriptRoot 'Start-SpliceCache.ps1'
$status = Join-Path $PSScriptRoot 'Status-SpliceCache.ps1'
$stop = Join-Path $PSScriptRoot 'Stop-SpliceCache.ps1'

try {
    $bin = Resolve-SpliceCacheBinDir $BinDir
    $server = Join-Path $bin ('splicecache-server' + $script:SpliceCacheExe)
    $cli = Join-Path $bin ('splicecache-cli' + $script:SpliceCacheExe)

    # Settings of the calling shell must not leak into the test.
    foreach ($name in @(Get-ChildItem Env: | Where-Object { $_.Name -like 'SPLICECACHE_*' } | ForEach-Object { $_.Name })) {
        # Remove-Item deletes the variable; setting it to $null would leave an
        # empty one behind on PowerShell 7.5 and later.
        Remove-Item -LiteralPath "Env:$name" -ErrorAction SilentlyContinue
    }

    # "SpliceCache smoke <Korean word for test> <random>": a path with a
    # space and non-ASCII characters.
    $korean = -join [char[]](0xD14C, 0xC2A4, 0xD2B8)
    $work = Join-Path ([System.IO.Path]::GetTempPath()) ("SpliceCache smoke {0} {1}" -f $korean, [System.Guid]::NewGuid().ToString('N').Substring(0, 8))
    $null = New-Item -ItemType Directory -Path $work -Force
    $runtime = Join-Path $work 'runtime'

    $ports = Get-FreePorts 3
    $port = $ports[0]
    $admin = $ports[1]
    $admin2 = $ports[2]
    Write-Host ("binaries: {0}" -f $bin)
    Write-Host ("ports: API {0}, diagnostics {1}; state folder: {2}" -f $port, $admin, $work)

    $cliArgs = @('--addr', "127.0.0.1:$port", '--admin-addr', "127.0.0.1:$admin",
        '--credentials-file', (Join-Path $runtime "local-$port.json"), '--timeout', '10s')

    # --- 1. start ---------------------------------------------------------------
    & $start -Mode demo -Port $port -AdminPort $admin -BinDir $bin -StateDir $work -RuntimeDir $runtime
    if ($LASTEXITCODE -ne 0) { throw "Start-SpliceCache.ps1 exited with code $LASTEXITCODE" }
    $started = $true
    Write-Pass 'Start-SpliceCache.ps1 started the server and it is ready'

    # --- 2. ping ----------------------------------------------------------------
    $reply = Invoke-SpliceCacheNative -FilePath $cli -Arguments ($cliArgs + @('ping'))
    if ($reply.ExitCode -ne 0) { throw "ping exited with code $($reply.ExitCode): $($reply.StdErr)" }
    if ($reply.StdOut.Trim() -ne 'PONG') { throw "ping replied '$($reply.StdOut.Trim())', expected PONG" }
    Write-Pass 'ping replied PONG'

    # --- 3. demo questions --------------------------------------------------------
    foreach ($q in $questions) {
        $text = ConvertFrom-Utf8Base64 $q.Text
        $reply = Invoke-SpliceCacheNative -FilePath $cli -Arguments ($cliArgs + @('ask', $text, '--explain', '--json'))
        if ($reply.ExitCode -ne 0) { throw "question $($q.Label) exited with code $($reply.ExitCode): $($reply.StdErr)" }
        $answer = $reply.StdOut | ConvertFrom-Json
        $amount = $answer.data.($q.Field)
        $problems = @()
        if ([double]$amount -ne [double]$q.Amount) { $problems += "$($q.Field) is $amount, expected $($q.Amount)" }
        if ([int]$answer.cache.reused -ne $q.Reused) { $problems += "reused is $($answer.cache.reused), expected $($q.Reused)" }
        if ([int]$answer.cache.computed -ne $q.Computed) { $problems += "computed is $($answer.cache.computed), expected $($q.Computed)" }
        if ([int]$answer.work.leaf_executions -ne $q.Computed) { $problems += "leaf_executions is $($answer.work.leaf_executions), expected $($q.Computed)" }
        if ($problems.Count -gt 0) { throw "question $($q.Label): $($problems -join '; ')" }
        Write-Pass ("question {0}: {1} {2}, reused {3}, computed {4}, leaf executions {5}" -f
            $q.Label, $q.Field, $amount, $answer.cache.reused, $answer.cache.computed, $answer.work.leaf_executions)
    }

    # --- 4. stats -----------------------------------------------------------------
    $reply = Invoke-SpliceCacheNative -FilePath $cli -Arguments ($cliArgs + @('stats', '--json'))
    if ($reply.ExitCode -ne 0) { throw "stats --json exited with code $($reply.ExitCode): $($reply.StdErr)" }
    $null = $reply.StdOut | ConvertFrom-Json
    Write-Pass 'stats --json printed valid JSON'

    # --- 5. status ----------------------------------------------------------------
    & $status -Port $port -BinDir $bin -StateDir $work
    if ($LASTEXITCODE -ne 0) { throw "Status-SpliceCache.ps1 exited with code $LASTEXITCODE, expected 0" }
    Write-Pass 'Status-SpliceCache.ps1 reported ready'

    # --- 6. graceful stop -----------------------------------------------------------
    $errLog = Join-Path (Join-Path $work 'logs') "splicecache-$port.err.log"
    $serverId = [int]([System.IO.File]::ReadAllText((Join-Path $work "splicecache-$port.pid"))).Trim()
    & $stop -Port $port -GraceSeconds 5 -BinDir $bin -StateDir $work
    if ($LASTEXITCODE -ne 0) { throw "Stop-SpliceCache.ps1 exited with code $LASTEXITCODE" }
    $started = $false
    if (Get-Process -Id $serverId -ErrorAction SilentlyContinue) { throw "the server process (PID $serverId) is still running after the stop" }
    $log = [System.IO.File]::ReadAllText($errLog)
    if ($log -notmatch 'shutdown requested') { throw 'the server log does not show a graceful shutdown ("shutdown requested")' }
    if (Test-Path -LiteralPath (Join-Path $work "splicecache-$port.pid")) { throw 'the PID file was left behind after the stop' }
    Write-Pass 'Stop-SpliceCache.ps1 stopped the server gracefully'

    # --- 7. restart on the same ports -------------------------------------------------
    & $start -Mode demo -Port $port -AdminPort $admin -BinDir $bin -StateDir $work -RuntimeDir $runtime
    if ($LASTEXITCODE -ne 0) { throw "the second Start-SpliceCache.ps1 exited with code $LASTEXITCODE" }
    $started = $true
    $reply = Invoke-SpliceCacheNative -FilePath $cli -Arguments ($cliArgs + @('ping'))
    if ($reply.ExitCode -ne 0 -or $reply.StdOut.Trim() -ne 'PONG') { throw "ping after the restart failed: $($reply.StdOut) $($reply.StdErr)" }
    Write-Pass ("a second start on port {0} succeeded" -f $port)

    # --- 8. a port that is in use ---------------------------------------------------------
    $busy = Invoke-SpliceCacheNative -FilePath $server -TimeoutSeconds 20 -Arguments @(
        '--mode', 'demo', '--bind', '127.0.0.1', '--port', [string]$port, '--admin-port', [string]$admin2,
        '--runtime-dir', (Join-Path $work 'runtime-busy'))
    if ($busy.ExitCode -eq 0) { throw "a server on the busy port $port exited with code 0" }
    if ($busy.ExitCode -eq 5 -and $busy.StdErr -match '^timed out') { throw "a server started on port $port although that port is in use" }
    if ($busy.StdErr -notmatch [regex]::Escape([string]$port)) { throw "the failure message does not name port ${port}: $($busy.StdErr)" }
    Write-Pass ("a start on the busy port {0} failed with code {1}: {2}" -f $port, $busy.ExitCode, ($busy.StdErr.Trim() -split "`n")[0])

    # --- 9. forced stop ---------------------------------------------------------------------
    $serverId = [int]([System.IO.File]::ReadAllText((Join-Path $work "splicecache-$port.pid"))).Trim()
    & $stop -Port $port -BinDir $bin -StateDir $work -Force
    if ($LASTEXITCODE -ne 0) { throw "Stop-SpliceCache.ps1 -Force exited with code $LASTEXITCODE" }
    $started = $false
    if (Get-Process -Id $serverId -ErrorAction SilentlyContinue) { throw "the server process (PID $serverId) is still running after the forced stop" }
    Write-Pass 'Stop-SpliceCache.ps1 -Force stopped the server'

    Write-Host ("smoke test passed ({0} checks)" -f $script:Step)
    $exitCode = 0
} catch {
    Write-Host ("FAIL {0}" -f $_.Exception.Message)
    if ($work) {
        $logs = Join-Path $work 'logs'
        if (Test-Path -LiteralPath $logs) {
            foreach ($file in Get-ChildItem -LiteralPath $logs -Filter '*.err.log*') {
                Write-Host ("--- {0} ---" -f $file.Name)
                Get-Content -LiteralPath $file.FullName -Encoding UTF8 -Tail 40 | ForEach-Object { Write-Host $_ }
            }
        }
    }
    $exitCode = 1
} finally {
    if ($started) {
        try { & $stop -Port $port -BinDir $bin -StateDir $work -Force | Out-Null } catch { }
    }
    if ($work -and (Test-Path -LiteralPath $work)) {
        Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
    }
}
exit $exitCode
