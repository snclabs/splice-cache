# SpliceCache under launchd (macOS)

Files in this directory:

| File | Purpose |
| --- | --- |
| `com.snclabs.splicecache.plist` | job definition; a template with `@NAME@` placeholders |
| `install.sh` | installs the binaries and a per-user agent |
| `uninstall.sh` | unloads and removes the agent |

Status: the template parses as a property list and the placeholder
substitution was tested on its own. `install.sh`, `uninstall.sh` and the
loaded agent have not been run on macOS yet; treat the first installation as
a test.

## Per-user agent

The agent runs as you, starts at login, and needs no administrator rights.
It stops when you log out.

From an unpacked release archive (`splicecache-<version>-darwin-<arch>/`):

```sh
./launchd/install.sh                       # demo mode
./launchd/install.sh --config ~/splicecache/splicecache.yaml
```

From a source checkout, after `scripts/build.sh`:

```sh
deploy/launchd/install.sh --bin-dir dist/darwin-arm64
```

The script copies both binaries to `~/.local/bin` (change with `--prefix`),
writes `~/Library/LaunchAgents/com.snclabs.splicecache.plist` with absolute
paths filled in, and loads the agent. It never creates or changes a
configuration file. Running it again upgrades the binaries and restarts the
agent.

With `--config`, a standard or full configuration keeps results in a store
server: an external key-value server that speaks RESP2 and supports
server-side scripts and an append-only file. SpliceCache does not include one
and the agent does not start one. Start it yourself with the `store.conf`
that `splicecache-server init --layout host` generates, or put the `resp://`
URL of one that already runs into `secrets/store_url`. Until the store
answers, the server runs but reports "not ready".

The release binaries are not signed with a developer certificate or
notarized. macOS may refuse to run copies downloaded with a browser until the
quarantine attribute is removed: `xattr -d com.apple.quarantine <file>`.

### Operate

```sh
launchctl print gui/$(id -u)/com.snclabs.splicecache      # state, last exit status
splicecache-cli health                                    # exit status 0 when ready
tail -f ~/Library/Logs/SpliceCache/splicecache.err.log    # the server logs to standard error

launchctl bootout gui/$(id -u)/com.snclabs.splicecache    # stop and unload
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.snclabs.splicecache.plist   # load and start
launchctl kickstart -k gui/$(id -u)/com.snclabs.splicecache   # restart
```

| Event | What happens |
| --- | --- |
| `bootout`, logout, shutdown | launchd sends SIGTERM; requests in progress finish within `server.graceful_shutdown_s` (default 30); SIGKILL after `ExitTimeOut` (45 seconds) |
| `splicecache-cli shutdown --grace 30s` | the server exits with status 0 and stays stopped until the agent is started again (`kickstart` or next login) |
| Crash or non-zero exit | restarted, at most once every 10 seconds (`ThrottleInterval`) |
| Invalid configuration, port in use | the server exits with status 2 and is retried every 10 seconds until the cause is fixed or the agent is unloaded; the reason is in the error log |

launchd does not rotate the log files.

### Resource limits

| Limit | Where | Shipped value |
| --- | --- | --- |
| Open files | `SoftResourceLimits` / `NumberOfFiles` in the plist | 8192 |
| Memory | `resources.max_memory` in the configuration file | `auto` |
| CPU threads | `resources.cpu_threads` in the configuration file | 0 (all) |

launchd has no memory limit that the server can read, so
`resources.max_memory: auto` applies no cap on macOS. Set an explicit size in
the configuration file, or, for demo mode without a file, add this to the
installed plist and reload the agent:

```xml
<key>EnvironmentVariables</key>
<dict>
    <key>SPLICECACHE_RESOURCES__MAX_MEMORY</key>
    <string>2GiB</string>
</dict>
```

An environment variable takes precedence over the configuration file.

`resources.max_connections` defaults to 10000, above the shipped open-file
limit. Lower it, or raise `NumberOfFiles`, so that the two agree.

### Remove

```sh
./launchd/uninstall.sh                     # unload the agent, remove the plist
./launchd/uninstall.sh --remove-binaries   # also remove the two binaries
```

Configuration files and logs are kept.

## System-wide daemon (not exercised)

To run the server without a logged-in user, install the job as a
LaunchDaemon instead. This variant is described for completeness and has not
been tested.

1. Copy the binaries to `/usr/local/bin` and the configuration to a directory
   only the service account and administrators can read.
2. Copy the template to `/Library/LaunchDaemons/com.snclabs.splicecache.plist`,
   owned by `root:wheel` with mode 0644, and replace the placeholders by hand:
   `@SERVER@` with `/usr/local/bin/splicecache-server`, `@OPTION@` with
   `--config`, `@VALUE@` with the configuration path, `@WORK_DIR@` and
   `@LOG_DIR@` with directories the service account can write. Remove the
   explanatory comment at the top or keep it free of double hyphens.
3. Add the account the server runs as; without it the daemon runs as root:

   ```xml
   <key>UserName</key>
   <string>_splicecache</string>
   ```

4. Load it:

   ```sh
   sudo launchctl bootstrap system /Library/LaunchDaemons/com.snclabs.splicecache.plist
   sudo launchctl print system/com.snclabs.splicecache
   ```
