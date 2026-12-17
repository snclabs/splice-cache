# SpliceCache as a systemd service

Files in this directory:

| File | Installed as | Purpose |
| --- | --- | --- |
| `splicecache.service` | `/etc/systemd/system/splicecache.service` | the unit |
| `splicecache.sysusers.conf` | `/etc/sysusers.d/splicecache.conf` | the `splicecache` system account |
| `splicecache.tmpfiles.conf` | `/etc/tmpfiles.d/splicecache.conf` | configuration, state and log directories |
| `install.sh` | not installed | installs all of the above and the two binaries |

Status: the unit passes `systemd-analyze verify` on systemd 259, and the
sysusers and tmpfiles entries parse in a dry run. `install.sh` and a running
service under this unit have not been exercised yet; treat the first
installation as a test and read the journal.

## Install

From an unpacked release archive (`splicecache-<version>-linux-<arch>/`):

```sh
sudo ./systemd/install.sh
```

From a source checkout, after `scripts/build.sh`:

```sh
sudo deploy/systemd/install.sh --bin-dir dist/linux-amd64
```

The script copies `splicecache-server` and `splicecache-cli` to
`/usr/local/bin`, installs the unit, creates the `splicecache` account and
the directories, and enables the unit. It does not start the service and it
never creates, replaces or edits a configuration or secret file. Running it
again upgrades the binaries and the unit.

## Configure

```sh
sudo splicecache-server init --profile standard --layout host --dir /etc/splicecache
sudo ./systemd/install.sh --fix-permissions
sudo splicecache-server check --config /etc/splicecache/splicecache.yaml --profile local
```

`init` keeps files that already exist. It writes the configuration, a
catalog, and generated secrets under `/etc/splicecache/secrets`.

The standard profile keeps results in a store server: an external key-value
server that speaks RESP2 and supports server-side scripts and an append-only
file. SpliceCache does not include one and this unit does not start one. The
generated configuration expects it at `127.0.0.1:6379`, with the address and
password in `secrets/store_url`. Either

- start your store server with the generated `/etc/splicecache/store.conf`
  (review its `dir` setting first: it is where the store server keeps its
  data, and it includes the generated password from
  `secrets/store_auth.conf`), or
- put the `resp://` URL of a store server that already runs into
  `secrets/store_url`.

If the store server runs as a systemd unit on the same host, order
SpliceCache after it with a drop-in (`After=` and `Wants=`). Without that the
server still starts: it reports "not ready" until the store answers.

`--fix-permissions` sets `root:splicecache` on everything under
`/etc/splicecache`, mode 0750 on directories, and group-read without access
for others on files. The service reads the files through its group and cannot
change them. The server refuses a secret file that other users can read.

Optional `SPLICECACHE_*` overrides go into `/etc/splicecache/splicecache.env`,
one `NAME=value` per line. They take precedence over the configuration file.

## Run

```sh
sudo systemctl start splicecache
systemctl status splicecache
journalctl -u splicecache -f
sudo splicecache-cli --credentials-file /etc/splicecache/secrets/admin_token doctor --strict
```

| Action | Command | What happens |
| --- | --- | --- |
| Stop | `systemctl stop splicecache` | SIGTERM; requests in progress finish within `server.graceful_shutdown_s` (default 30); remaining processes are killed after `TimeoutStopSec=45` |
| Restart | `systemctl restart splicecache` | stop as above, then start |
| Crash or non-zero exit | automatic | restarted after 2 seconds, at most 5 times in 2 minutes |
| Exit status 2 | none | not restarted: the configuration is invalid or a port is in use; fix it, then `systemctl start splicecache` |

If `server.graceful_shutdown_s` is raised above 40, raise `TimeoutStopSec`
with it.

## Resource limits

The unit ships with starting values. They are not sized for any particular
workload; change them in a drop-in so that an upgrade of the unit keeps them:

```sh
sudo systemctl edit splicecache
```

```ini
[Service]
MemoryMax=8G
MemoryHigh=6G
CPUQuota=400%
TasksMax=8192
LimitNOFILE=131072
```

| Setting | Shipped value | Meaning |
| --- | --- | --- |
| `MemoryMax` | 2G | hard limit; the kernel kills the service above it |
| `MemoryHigh` | 1536M | reclaim and throttling start here; keep it below `MemoryMax` |
| `CPUQuota` | 200% | 100% is one CPU |
| `TasksMax` | 4096 | threads and processes |
| `LimitNOFILE` | 65536 | open files; keep it above `resources.max_connections` (default 10000) |

### Memory limit and `resources.max_memory: auto`

With `resources.max_memory: auto` (the default) the server reads its limit
from `/sys/fs/cgroup/memory.max` and keeps its own memory below 90% of it;
`resources.cache_memory: auto` is half of that.

A host service usually runs in a nested control group. The server therefore
also follows its own entry in `/proc/self/cgroup` and reads `memory.max` of
that group and of every group above it, taking the tightest limit, so the
`MemoryMax` this unit sets is found on any systemd version. The unit also asks
for a private cgroup namespace with `ProtectControlGroups=strict` (systemd 257
and later; older versions log a warning for that line and ignore it). If the
control-group files cannot be read at all, `auto` applies no cap; then set an
explicit size, about 90% of `MemoryMax`:

```yaml
resources:
  max_memory: 1800MiB
```

Check what was applied in the `resources` line the server logs at startup:

```sh
journalctl -u splicecache | grep memory_limit_source
```

`memory_limit_source=container` means the cgroup limit was found,
`configured` means an explicit size is used, `none` means no cap is applied.
This behaviour has not been verified on a running system service yet.

## Hardening

The unit runs as the unprivileged `splicecache` account with an empty
capability set, a read-only file system outside its own directories
(`ProtectSystem=strict`), no access to home directories or devices, a private
`/tmp`, and a system call filter (`@system-service`). `/etc/splicecache` is
read-only for the service.

Consequences:

- Ports below 1024 cannot be bound. Keep the default ports (7410, 7411, 7412)
  and put a proxy in front if needed.
- Files the server writes must be under `/var/lib/splicecache` or
  `/var/log/splicecache`, for example `observability.audit_file`.
- `AF_UNIX` is allowed for local sockets. Remove it from
  `RestrictAddressFamilies` if none are used.

`systemd-analyze security splicecache` lists the remaining exposure.

## Uninstall

```sh
sudo systemctl disable --now splicecache
sudo rm /etc/systemd/system/splicecache.service /etc/sysusers.d/splicecache.conf /etc/tmpfiles.d/splicecache.conf
sudo rm /usr/local/bin/splicecache-server /usr/local/bin/splicecache-cli
sudo systemctl daemon-reload
```

`/etc/splicecache`, `/var/lib/splicecache`, `/var/log/splicecache` and the
`splicecache` account are left in place; remove them by hand if they are no
longer needed.
