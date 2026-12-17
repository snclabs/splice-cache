# Backup and restore

This page covers standard and full mode, where results live in the store
server. Demo mode keeps everything in memory; there is nothing to back up.

The commands below were rehearsed on the authoring host with a small data
set. They are sent to the store server over RESP2 with `splicecache-cli raw`;
any RESP2 client works the same way. The store's address and password file
are given explicitly:

```sh
store() { splicecache-cli --resp-addr 127.0.0.1:6379 --credentials-file secrets/store_password raw "$@"; }
```

## What is where

| Data | Where | Back up? |
|---|---|---|
| Stored results, their source revisions and dependency links | the store server | yes, but see "What a restore gives you" |
| Source rows changed through the API (`source set`), invalidation generations | the store server | keep your own record of source changes as well |
| Request records, conversation state, invalidation previews | the store server, short-lived | no |
| The catalog (revision 1 of every source) | `catalog.yaml` | yes |
| Configuration and semantic policy | `splicecache.yaml`, `semantic-policy.yaml` | yes |
| Credentials file, **scope secret**, store password and URL | `secrets/` | yes, encrypted and apart from the data |

The scope secret matters most. Scope identifiers are derived from it, so a
store restored without the same scope secret holds data no server can reach.

## Durability settings of the store

The generated `store.conf` contains:

```text
appendonly yes
appendfsync everysec
maxmemory-policy noeviction
```

- `appendonly yes`: every write is appended to a file in the store's data
  directory (`data/store/appendonlydir/`), and replayed at start.
  `splicecache-cli doctor` reads this setting and reports it as
  `store durability`; with the append-only file off the check is a warning,
  and in full mode the server does not become ready.
- `appendfsync everysec`: the file is flushed to disk once per second.
  If only the store *process* dies, nothing acknowledged is lost: in the
  acceptance test a hard kill lost 0 of 60 entries. If the *host* crashes or
  loses power, **about the last second of writes can be lost**. That case was
  not tested.
- What a lost second means: a lost result is simply computed again. A lost
  source change (`source set`) or invalidation is more serious, because the
  store then still holds the earlier revision and the results computed from
  it. After a host crash, apply again every source change and invalidation
  made shortly before it.
- `appendfsync always` removes that window at the price of one disk flush per
  write. It was not measured.

## Taking a consistent backup

A backup is a copy of the append-only directory taken right after the store
rewrote it, while no further rewrite can start.

```sh
store CONFIG SET auto-aof-rewrite-percentage 0     # no automatic rewrite during the copy
store BGREWRITEAOF
store INFO persistence | grep -E 'aof_rewrite_in_progress|aof_last_bgrewrite_status'
```

Repeat the last command until it prints:

```text
aof_rewrite_in_progress:0
aof_last_bgrewrite_status:ok
```

Then copy the directory, restore the rewrite setting to the value it had (100
unless you changed it), and record checksums:

```sh
mkdir -p backup/2026-12-17
cp -a data/store/appendonlydir backup/2026-12-17/
store CONFIG SET auto-aof-rewrite-percentage 100
(cd backup/2026-12-17 && find appendonlydir -type f | sort | xargs sha256sum > SHA256SUMS)
```

Writes that arrive while the directory is being copied may or may not be in
the copy. For a backup at an exact point, stop the SpliceCache servers (or the
store server itself) before copying. Move the backup off the host. Back up
`splicecache.yaml`, `catalog.yaml`, `semantic-policy.yaml` and `secrets/`
separately; note the value of `auth.policy_epoch` at the time of the backup.

### With a store cluster

Not rehearsed. In a cluster every node holds the namespaces whose slots it
owns, so the steps above apply to each node, and the per-node copies are not
taken at one instant. Since the mandatory step after a restore makes the
cache start empty in any case (below), the dependable recovery for a cluster
is the simple one: bring the cluster back, empty if need be, raise
`auth.policy_epoch`, and re-apply source changes.

## Restoring

Always restore into a **new, empty directory or volume**. Never copy a backup
over the data directory of a store that is running or that you may still need
to examine.

1. Stop the SpliceCache servers, then the store server.

   ```sh
   splicecache-cli --credentials-file secrets/admin_token shutdown --grace 30s
   ```

2. Verify the backup and copy it into a new directory.

   ```sh
   (cd backup/2026-12-17 && sha256sum -c SHA256SUMS)
   mkdir -p data/store-restored
   cp -a backup/2026-12-17/appendonlydir data/store-restored/
   ```

3. Point the store at the new directory (the `dir` line of `store.conf`, or
   the volume mounted at `/data` in a container) and start it. Check that it
   loaded the data:

   ```sh
   store PING
   store INFO persistence | grep -E '^loading:|aof_enabled'
   store DBSIZE
   ```

4. **Do not start the servers yet.** Carry out the mandatory step below.

## The mandatory step after a restore

A restored store knows nothing about what happened after the backup was
taken. Every source change and every invalidation made since then is missing,
and the results they removed are back. Started as it is, the server serves
them. This was reproduced: a price was changed after the backup, the backup
was restored, and the server answered with the old amount, reused from the
restored data.

So, before any server serves requests on restored data:

1. **Raise `auth.policy_epoch`** in the configuration of **every** server
   that uses this store, for example from 1 to 2. The epoch is part of every
   scope identifier, so all scopes move to a new generation that starts
   empty. Nothing stored under the old epoch can be read any more. The key is
   read at start; a reload does not apply it.

   ```yaml
   auth:
     policy_epoch: 2
   ```

2. Start the servers and check them:

   ```sh
   splicecache-server --config ./splicecache.yaml
   splicecache-cli --credentials-file secrets/admin_token doctor --strict
   ```

3. **Apply your source changes again.** In the new generation every source is
   back at the revision of the catalog file. That includes changes made
   *before* the backup: they were stored under the old epoch. For each row or
   document that differs from the catalog, in each namespace it was changed
   in:

   ```sh
   splicecache-cli --credentials-file secrets/admin_token source get price/seoul/alpha
   splicecache-cli --credentials-file secrets/admin_token source set price/seoul/alpha --file alpha-price.json
   ```

   ```text
   {"id":"price/seoul/alpha","rev":1,"data":{"unit_price":100,"currency":"KRW","billing_minutes":1}}
   price/seoul/alpha is now revision 2 in namespace default; 0 dependent entries removed
   ```

   Keeping current data in the catalog file, and using `source set` only for
   changes that are also recorded elsewhere, makes this step short.

4. Verify with a question whose answer depends on a changed source. It must
   be computed, not reused, and show the current value:

   ```text
   서울에서 Alpha 1대를 100시간 사용하면 12,000원입니다.

   request  req_43c788992   (0.574 ms)
   cache    miss: reused 0, computed 1, joined 0 of 1 cacheable results
   ```

This is the procedure the acceptance test
`TestT14RestoreDoesNotResurrectInvalidatedEntries` in
`internal/core/remote_test.go` follows: restore into a fresh directory, show
that the unmodified restore would serve the stale result, then raise the
epoch, re-apply the source change, and check that the result is computed
anew and that the new generation starts empty.

### What a restore gives you

Be clear about the consequence: after the mandatory step the cache is
**cold**. The restored entries are still in the store, unreachable, until
they expire. A restore therefore brings the store server back to a
consistent, working state; it does not bring back a warm cache: a restore
always starts with an empty cache. What must
survive a disaster is the configuration, the catalog, the secrets and your
record of source changes. The stored results can always be computed again.

For the same reason, replacing a lost store with an **empty** one is a valid
recovery: start the store with an empty data directory, raise
`auth.policy_epoch` if any old data could still be present, and re-apply
source changes.

## Restore drill record

Rehearse the restore before you need it, and keep a record like this one.

```text
Restore drill
  Date and operator      :
  SpliceCache version    :          (splicecache-server version)
  Store server version   :
  Backup used            :          (path, time taken, checksum file verified: yes / no)
  Backup size            :          (bytes, number of keys reported by DBSIZE after loading)
  Restored into          :          (new directory or volume; confirm it was empty)
  Time: copy             :
  Time: store start/load :
  auth.policy_epoch      :   old ->   new   (changed on every server: yes / no)
  Source changes re-applied (namespace, source id, new revision):
    -
  Check 1: doctor --strict passes                          : PASS / FAIL
  Check 2: a question on a changed source is computed
           (reused 0) and shows the current value          : PASS / FAIL
  Check 3: a question on an unchanged source is computed
           once, then reused on the second ask              : PASS / FAIL
  Check 4: a reader token of another tenant sees nothing   : PASS / FAIL / NOT_RUN
  Problems found and follow-up:
    -
```

Record `NOT_RUN` for a check you skipped; do not mark it as passed.

The rehearsal on the authoring host, with about twenty keys: copy and load
took well under a second, the epoch went from 1 to 2, two source changes were
re-applied, and checks 1 and 2 passed. That says nothing about the time a
large data set needs.
