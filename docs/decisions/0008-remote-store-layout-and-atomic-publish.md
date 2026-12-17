# 0008 - Remote store: key layout and atomic publish

Status: accepted, in force for 0.1.0.

## Context

In standard and full mode results live in the **remote store**: an external
key-value server that speaks RESP2 and supports server-side scripts, sorted
sets and an append-only file. Several SpliceCache processes share it, and its
contents survive restarts.

What the store layer has to guarantee:

1. A result becomes visible only if everything it was computed from is still
   current ([0004](0004-row-level-source-revisions.md)) and the publisher
   still owns the computation ([0007](0007-duplicate-suppression-and-leases.md)).
2. An entry never exists without its bookkeeping, or bookkeeping without the
   entry, as far as any reader can observe.
3. Expired entries and over-budget namespaces are cleaned up without ever
   scanning the server's key space, which would stall a shared server.
4. Expiry is an absolute point in time that reads do not move.
5. A result built from other results never outlives them.
6. Nothing can be read or listed across scopes.
7. The same layout and the same scripts must work on one store server and on
   a store cluster that spreads keys over several nodes.

## Options considered

**A. Plain reads and writes from the application: read the revision, then
write the entry.** Not chosen. Between the read and the write another process
can change the revision or take the lease; requirement 1 fails exactly in the
case it exists for.

**B. Optimistic transactions: watch the keys, read, write in a transaction,
retry on conflict.** Not chosen. It needs several round trips per publish and
a retry loop in the client, the number of watched keys varies with the number
of sources and dependencies, and the reason for a refusal has to be worked out
again by the client after the transaction failed.

**C. Find related entries by scanning keys with a pattern.** Not chosen for
cleanup and invalidation: cost grows with the size of the whole server, not
of the scope.

**D. One server-side script per state change, and explicit index structures
per scope.** Chosen.

## Decision

### Layout

Every key of a scope has the form `<prefix>:{<scope id>}:<kind>...`. The
braces make the scope id a hash tag, so all keys of a scope are placed
together. The full table is in
[`../architecture.md`](../architecture.md#remote-store-key-layout). In short:

- `entry:<key>` - the entry as JSON, with an absolute expiry;
- `source:<id>` - revision and payload; `epoch` - the generation;
- `rev:<source id>` and `parent:<key>` - sets that answer "which entries read
  this source" and "which entries were built from this entry";
- `lease:<key>`, `leaseseq` - ownership of computations in progress;
- `exp`, `val` - sorted sets of entry keys by expiry time and by eviction
  priority; `size`, `refs`, `usage` - per-entry size and references, and the
  scope's totals;
- blobs with a time limit for conversation state, request records and
  invalidation plans.

Two further keys hold the shared tenant limits
([0013](0013-resource-limits.md)), each under its own hash tag:
`<prefix>:{tenant:<keyed digest>}:admit` and `<prefix>:{scope:<id>}:rate`.

The scope id is the output of a keyed hash, so nothing in a key reveals the
tenant or namespace, and a client of SpliceCache cannot construct another
scope's prefix.

### One scope, one slot

On a store cluster, keys are assigned to one of 16,384 slots by a checksum of
the hash tag, and each slot belongs to one node. Because every key of a scope
carries the same tag, a scope lives on exactly one node, and every operation
on a scope - a view, a publish with all its bookkeeping, a sweep - is served
by that node in one step. Different scopes spread over the nodes. The only
key that is not scoped, the set of known scopes, is a single key and is
routed by its own name.

The client (`internal/store/remoteconn.go`) computes the slot itself
(`slotOf`), learns which node owns which slots from the configured server,
keeps a connection pool per node, and follows the cluster's redirections: a
permanent one updates the slot table, a temporary one during a migration is
honoured for that command only, and "try again" answers are retried. A server
that is not part of a cluster is used as a single node with the same code.

### Scripts

Each state change is one script, executed atomically by the store server
(`internal/store/remote.go`). The script is sent by digest and its source
only when the server does not know it. Every script declares one key - the
scope's key prefix, or the limit key - and builds the other key names from
it, so all keys it touches share that key's hash tag. That declared key is
what a cluster routes the script by.

**Publish** checks, in this order, and returns the first failure without
writing:

1. generation equals the one the computation read - else `epoch_changed`;
2. every source is at the revision the computation read (the catalog revision
   when the store has none) - else `source_changed`;
3. when a lease was taken, the lease key still holds this owner and token -
   else `lease_lost`;
4. every dependency entry exists and has the recorded content digest - else
   `dependency_gone`.

Then it makes sure the namespace budgets have room. If the byte budget would
be exceeded it removes the least valuable entries, at most 32, until the new
entry fits; if the entry budget would be exceeded it removes at most 4. It
first adds up what those candidates would free: if that is not enough it
returns `capacity` and removes nothing, so entries are never given up
without the new one being stored. The bound keeps the script short however
full the namespace is.

Then, in the same step: any previous entry under the key is removed with its
references; the entry is written with an absolute expiry
(`PXAT`), lowered to the earliest expiry of its dependencies; the expiry and
priority indexes, the size, the references, the usage counters and the
`rev:` / `parent:` sets are updated.

**Remove** deletes an entry together with its references, index members and
its share of the usage counters. It does not need the entry itself, so it
also cleans up after an entry the server already expired.

**Sweep** takes at most 200 entries due in the expiry index and removes them;
then, if the scope is above its byte budget, it evicts at most 200 entries of
lowest priority. It reports whether more remain; the client repeats it at
most 50 times per scope and pass, so no single script runs long.

**Set source**, **bump generation**, **acquire lease**, **renew lease** and
**release lease** are single read-modify-write steps: revisions and
generations only grow, a lease is granted with a token larger than any
before, and renewed or released only by its holder. **Admit** and **take**
implement the shared tenant limits: a concurrency slot is granted only while
fewer than the limit are held, after lapsed holders were dropped; a token is
taken from a bucket refilled at the configured rate.

### Reads

A view (generation plus the revisions of several sources) is one pipelined
round trip. Entries are fetched with one multi-key read. A record that cannot
be decoded, whose key does not match, that is not ready or that is past its
expiry is treated as absent, never as an error.

## Consequences

Gained:

- Requirements 1 and 2 hold without client-side retries: a publish either
  happened completely or reports why not.
- Cleanup and invalidation cost is proportional to the entries concerned.
  Listing dependents pages through a set; scanning a scope for an index
  rebuild pages through that scope's expiry index.
- Expiry is absolute: reading never extends it, and it survives a restart of
  both SpliceCache and the store server unchanged.
- Parents cannot outlive children, by construction in the publish script and
  again in the application before publishing.

Costs:

- **Bookkeeping is roughly doubled writes.** One publish touches the entry,
  two sorted sets, three hashes and one set per source and dependency.
- **Scripts are code that runs inside the store server.** They must stay
  short and bounded; a mistake there affects every scope on that server.
- **A scope cannot be spread.** One scope is one slot and therefore one node:
  a single very large or very busy scope does not benefit from more nodes.
- **Scripts build key names from the declared key.** Only the scope prefix is
  declared; the other keys are derived inside the script. This is correct
  only because of the shared hash tag, and it relies on the store server
  allowing a script to touch such keys.
- **Cluster support is routing and redirection.** The client reads and writes
  on the nodes that own slots; it does not read from replicas, and a cluster
  offers database 0 only, so a storage URL that names another database is
  refused. A redirected operation is tried on at most five hops.
- **Making room is bounded.** A publish evicts at most 32 entries for bytes
  and 4 for the entry count. A new entry larger than what that would free is
  not stored (`capacity`), and nothing is evicted for it. The
  in-process store has no such bound: it evicts as many of the least valuable
  entries as needed.
- **Eviction priority in the remote store is fixed at publish** (computation
  cost per stored byte). Reuse counts are kept per process and do not reach
  it.
- **Housekeeping is driven by SpliceCache processes.** Every 15 seconds each
  process sweeps the scopes it has served and every scope registered in the
  store's scope set (`Store.Scopes`), so scopes left over from before a
  restart, or served only by another server, are cleaned too. With several
  servers the same scope is swept by each of them.
- Durability is that of the store server's persistence settings. The doctor
  reports whether the append-only file is enabled; a host crash can lose
  about the last second with once-per-second syncing.
- A restored backup can bring back entries invalidated after it was taken
  ([0004](0004-row-level-source-revisions.md)).

## How it is tested

- `internal/store/contract_test.go`, `TestStoreContract`: the same sequence
  against the in-process store and the remote store - scope separation; each
  refusal reason; a parent tracked as consumer of its child; revisions moving
  forward; leases and tokens; blobs expiring; delete removing every
  reference; budgets, including that a full namespace accepts a new entry by
  making room; expired entries not returned and removed by the sweep;
  eviction down to a one-byte budget; generation; paging through a scope.
- `internal/core/remote_test.go`, `TestRemoteStoreMakesRoomWithinItsBudget`.
- `internal/store/cluster_test.go`, against a three-node store cluster
  started by `internal/storetest`: `TestSlotOf` (slot computation),
  `TestStoreContractOnCluster` (the same contract, with scopes spread over
  the nodes), `TestClusterRedirectionIsFollowed` (an out-of-date slot table
  is corrected by the cluster's redirection).
- `internal/core/remote_test.go`, `TestScenarioSequencesOnStoreCluster`: the
  sequence scenario with two servers on the cluster.
- `internal/core/accept_test.go`: `TestExpiryIsAbsolute` (a read does not
  extend an entry), `TestT14CapacityLimits` (in-process store).
- `internal/core/remote_test.go`, against a real store server:
  `TestT09RestartKeepsValidEntries` (both sides stopped and started: a valid
  entry is still hit with an unchanged deadline, an entry that expired during
  the outage is missed), `TestT09CrashLossIsReported` (store server killed),
  `TestRemoteStoreSharedAcrossServers`, `TestStoreOutageIsDegradedNotWrong`,
  `TestT14RestoreDoesNotResurrectInvalidatedEntries`.
