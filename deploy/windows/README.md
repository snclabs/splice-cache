# SpliceCache on Windows

Files in this directory:

| File | Purpose |
| --- | --- |
| `Start-SpliceCache.ps1` | start the server as a background process |
| `Status-SpliceCache.ps1` | report whether it is running and ready |
| `Stop-SpliceCache.ps1` | stop it gracefully, forcibly if that fails |
| `Smoke.ps1` | end-to-end test of the binaries and the three scripts |
| `SpliceCache.Common.ps1` | functions shared by the scripts; not run on its own |

The server runs as a **managed background process of the current user, not
as a Windows service**. It keeps running after the console is closed, but it
does not start at boot or sign-in, is not restarted if it stops, and ends
when the user signs out. Registering it with the Service Control Manager or
the Task Scheduler is not covered here.

Status: written for Windows PowerShell 5.1 and PowerShell 7. The scripts
have not been run on Windows by their author; the `smoke (windows)` CI job
runs `Smoke.ps1` under both PowerShell versions and is their first
execution.

## Quick start

From an unpacked release archive (`splicecache-<version>-windows-<arch>\`):

```powershell
.\windows\Start-SpliceCache.ps1            # demo mode on 127.0.0.1:7410
.\splicecache-cli.exe ping
.\windows\Status-SpliceCache.ps1
.\windows\Stop-SpliceCache.ps1
```

If PowerShell refuses to run the scripts, the files are blocked because they
were downloaded, or the execution policy does not allow scripts:

```powershell
Get-ChildItem .\windows\*.ps1 | Unblock-File
powershell -ExecutionPolicy Bypass -File .\windows\Start-SpliceCache.ps1
```

From a source checkout, after `scripts/build.sh --target windows/amd64`, the
scripts find the binaries in `dist\windows-amd64` on their own; otherwise
pass `-BinDir`.

## Start

```powershell
.\windows\Start-SpliceCache.ps1 [-Mode demo|standard|full] [-Port 7410] [-AdminPort 7412]
    [-BindAddress 127.0.0.1] [-ConfigPath FILE] [-BinDir DIR] [-MaxMemoryMB N]
    [-StateDir DIR] [-RuntimeDir DIR] [-WaitSeconds 30]
```

| Parameter | Meaning |
| --- | --- |
| `-Mode` | passed as `--mode`. Without `-Mode` and `-ConfigPath` the server runs in demo mode. |
| `-Port` | API port, default 7410. Always passed to the server, so it overrides `server.port` in a configuration file. |
| `-AdminPort` | diagnostics port, default `Port + 2`. Overrides `server.admin_port` in the same way. |
| `-BindAddress` | passed as `--bind`. Default: the server's default (127.0.0.1) or the configuration file. |
| `-ConfigPath` | configuration file for standard or full mode. |
| `-BinDir` | folder holding the two executables. Default: the parent of the script folder. |
| `-MaxMemoryMB` | memory cap in MiB. Handed to the server as the environment variable `SPLICECACHE_RESOURCES__MAX_MEMORY=<N>MiB`, which overrides `resources.max_memory` in the configuration file. 0 (default) leaves the setting alone. |
| `-StateDir` | folder for the PID file, state file and logs. Default: `%LOCALAPPDATA%\SpliceCache`. |
| `-RuntimeDir` | passed as `--runtime-dir`: where a demo server writes the credential for the local CLI. |
| `-WaitSeconds` | how long to wait for readiness, default 30. 0 returns right after the start. |

Files written under the state folder, for port 7410:

```
splicecache-7410.pid          process id
splicecache-7410.json         the settings used for this start
logs\splicecache-7410.err.log server log (the server logs to standard error)
logs\splicecache-7410.out.log standard output
logs\*.log.1                  the same files from the previous run
```

Several servers can run side by side on different ports; each has its own
set of files.

Production example, with a configuration created by
`splicecache-server.exe init --profile standard --layout host --dir C:\SpliceCache`:

```powershell
.\windows\Start-SpliceCache.ps1 -ConfigPath 'C:\SpliceCache\splicecache.yaml' -MaxMemoryMB 2048
.\windows\Status-SpliceCache.ps1 -CredentialsFile 'C:\SpliceCache\secrets\admin_token'
.\windows\Stop-SpliceCache.ps1 -CredentialsFile 'C:\SpliceCache\secrets\admin_token'
```

Restrict the `secrets` folder to your account as `init` advises.

The standard and full profiles keep results in a store server: an external
key-value server that speaks RESP2 and supports server-side scripts and an
append-only file. SpliceCache does not include one and these scripts do not
start one. Start it yourself with the generated `store.conf`, or put the
`resp://` URL of one that already runs into `secrets\store_url`. Until the
store answers, `Start-SpliceCache.ps1` reports "not ready" and exits with
code 4.

## Status

```powershell
.\windows\Status-SpliceCache.ps1 [-Port 7410] [-AdminPort N] [-StateDir DIR] [-BinDir DIR]
    [-CredentialsFile FILE] [-Json]
```

It combines the PID file with `splicecache-cli.exe health --live`,
`splicecache-cli.exe health` and `splicecache-cli.exe info --json`. `-Json`
prints one JSON object instead of text.

## Stop

```powershell
.\windows\Stop-SpliceCache.ps1 [-Port 7410] [-GraceSeconds 30] [-AdminPort N] [-StateDir DIR]
    [-BinDir DIR] [-CredentialsFile FILE] [-Force]
```

The script first runs `splicecache-cli.exe shutdown --grace 30s`: the server
stops accepting work and lets requests in progress finish within the grace
period. If that request fails, or the process is still there 15 seconds after
the grace period, the process recorded in the PID file is stopped forcibly
and a warning is printed. A forced stop cuts off requests in progress.
`-Force` skips the graceful request.

A demo server needs no credential for this: the scripts and the CLI find the
one the server wrote for the same user. In standard and full mode the
shutdown request needs an admin token: pass `-CredentialsFile` or set
`SPLICECACHE_TOKEN_FILE`.

In a console where the server runs in the foreground
(`.\splicecache-server.exe --mode demo`), Ctrl+C starts the same graceful
shutdown.

## Exit codes

| Script | Code | Meaning |
| --- | --- | --- |
| Start | 0 | started and ready (or started, with `-WaitSeconds 0`) |
| Start | 1 | already running on this port, or the script failed |
| Start | 4 | running but not ready in time; the process is left running |
| Start | other | the server exited during startup; its exit code (2: invalid configuration or port in use) |
| Status | 0 | running and ready |
| Status | 1 | not running |
| Status | 4 | running but not ready |
| Status | other | exit code of the failing `splicecache-cli.exe` call (3: credential refused) |
| Stop | 0 | stopped, or it was not running |
| Stop | 1 | could not be stopped |
| Stop | other | no PID file and the shutdown request failed; exit code of `splicecache-cli.exe shutdown` |
| Smoke | 0 / 1 | every check passed / a check failed |

## Paths and text encoding

The scripts quote every path they pass on, so they work from folders whose
names contain spaces or non-ASCII characters such as Korean. `Smoke.ps1`
places its temporary files in such a folder on purpose.

The executables read and print UTF-8. The scripts set the console output
encoding to UTF-8; in your own session do the same before running
`splicecache-cli.exe` with non-ASCII questions or answers:

```powershell
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
```

The script files contain ASCII characters only, so Windows PowerShell 5.1
reads them correctly whatever the system code page is.

## Smoke test

```powershell
.\windows\Smoke.ps1 [-BinDir DIR]
```

Starts a demo server on free loopback ports with its state in a temporary
folder, asks the three demo questions, and checks start, status, graceful
stop, restart, a port conflict and a forced stop. It does not touch a server
that is already running.
