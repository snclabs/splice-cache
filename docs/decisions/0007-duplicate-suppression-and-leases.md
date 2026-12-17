# 0007 - One computation per key: in-process flights and store leases

Status: accepted, in force for 0.1.0. Verified with two server instances in
one test process and with two separate server processes
(`scripts/e2e-two-servers.sh`).

## Context

When a result is missing, several requests usually want it at the same time:
the same question from many callers, or different questions that share a
leaf. Computing it once per request wastes exactly the work the cache exists
to save, and for a model call the waste is large. The requirement:

- concurrent requests for the same key compute it once, in one process and
  across several server processes sharing a store;
- a server that stops while computing must not block the key for long;
- a server that is alive but slow must not make the requests waiting on it
  fail;
- a server that was presumed dead and comes back late must not overwrite
  anything with its result.

## Options considered

**A. No coordination.** Every request that misses computes and publishes; the
last writer wins. Not chosen: duplicate work grows with concurrency.

**B. In-process coordination only.** Not chosen alone: several servers behind
one store would each compute.

**C. A lock in the store without an expiry.** Not chosen: a crashed owner
would block the key until someone intervened.

**D. A lock in the store with an expiry, and nothing else.** Not chosen alone:
when the lock expires while its owner is merely slow, the owner still believes
it holds the lock and publishes over the new owner's work.

**E. Two levels: a flight table inside each process, and in the store a lease
that expires and carries a fencing token which the publish step checks.**
Chosen.

For a waiter whose owner does not finish in time, two further options were
weighed. Failing the waiter with a retryable error keeps the "compute once"
rule absolute but turns one slow computation into errors for everyone behind
it. Letting the waiter take the lease away from a live owner would have two
servers computing and both trying to publish. Chosen instead: the waiter
computes for itself and answers, and does not publish, so the owner's result
remains the only one written.

## Decision

### Inside one process: flights

`cache.Flights` maps `scope id + entry key` to a computation in progress. The
first request for a key becomes the leader and computes. Later requests for
the same key wait on the leader's completion (or on their own deadline) and
take its result; they are reported as `action: join`, `reason: in_flight`,
and counted in `cache.joined`.

If the leader fails, what a joiner does depends on why. When the leader
stopped for a reason of its own request - it was cancelled or ran out of
time - and the joiner's own deadline still holds, the joiner computes the
result itself. Any other failure is returned to each joiner as its own copy
of the error, under its own request id.

With the in-process store the leader looks the key up once more before it
computes, because a concurrent request may have stored the result between
this request's lookup and its taking the lead; such a result is taken as a
join with `reason: just_stored`.

### Across processes: leases with fencing tokens

Only with a shared store. The leader of a flight asks the store for ownership
of the key (`Store.Acquire`):

- Granted when no other owner holds an unexpired lease. The lease expires
  after `storage.lease_ttl_ms` (default 15,000 ms). Every grant in a scope
  gets a **token** larger than any issued before.
- While the computation runs, the owner renews the lease every third of the
  lease time (`Store.Renew`), which extends the expiry without changing the
  token. Renewal stops when the computation ends, when the store reports
  that ownership was lost, or when the computation has run for
  `server.request_timeout_ms`, the longest any request may run: a stuck
  owner cannot hold a key beyond that. A process that has stopped -
  crashed, or frozen - does not renew, so its lease runs out.
- Not granted: the server waits, starting at 15 ms and doubling to 120 ms,
  and each round re-reads the key. If the entry has appeared, it joins
  (`reason: other_server`). If the lease has gone, the next round acquires
  it: that is the takeover.
- Not granted for `limits.wait_for_leader_ms` (default 10,000 ms): the owner
  is alive and slow. The waiting server stops waiting, computes the result
  itself and answers. It does not publish: the node is reported as
  `action: compute`, `reason: owner_slow`, `stored: false`, and counted in
  `splicecache_nodes_total{action="compute_unowned"}`.
- Right after acquiring, the key is read once more, because the previous
  owner may have published in between.

The publish step carries owner and token and the store writes only if the
lease is still held by exactly that owner and token ([0008](0008-remote-store-layout-and-atomic-publish.md)).
A lease is released only by the owner and token that hold it.

### Why a late owner is refused

```mermaid
sequenceDiagram
  participant A as Server A
  participant S as Store
  participant B as Server B
  A->>S: acquire key
  S-->>A: granted, token 7
  Note over A: stops and no longer renews
  B->>S: acquire key
  S-->>B: held by another owner
  Note over S: lease of A expires
  B->>S: acquire key
  S-->>B: granted, token 8
  B->>S: publish with token 8
  S-->>B: stored
  A->>S: publish with token 7
  S-->>A: refused, lease_lost
```

A server that was frozen and resumes cannot know that its lease expired; the
store can. Because the comparison of owner and token happens inside the
atomic publish, A's late result is dropped regardless of timing. A still
returns its computed value to its own caller, reported with `stored: false`.

## Consequences

Gained:

- In the acceptance run, 20 simultaneous requests for one key across two
  servers produced 1 computation and 19 joins; with the owner stopped, the
  other server took over after roughly the lease time (400 ms), and the
  stopped owner's late result was refused (`lease_lost`); with the owner
  alive but slow, the waiting server answered without storing. With two
  separate server processes, 20 simultaneous requests over both computed the
  result once.
- A crashed owner delays a key by at most the lease time.
- A slow owner delays others by at most `limits.wait_for_leader_ms`, and
  nobody fails because of it.
- A computation that takes longer than the lease keeps its ownership and its
  result is stored, so the lease time can be short without being tied to the
  longest computation.
- A cancelled caller does not take down the requests that were waiting on its
  computation.

Costs:

- **Renewal is a background call per computation.** Every computation that
  outlasts a third of the lease time adds store calls, and a renewal that
  fails because the store is unreachable is simply tried again at the next
  tick; if the store stays unreachable for a whole lease time the lease
  expires and the eventual publish is refused.
- **A slow owner causes duplicate work.** Every request that waits longer
  than `limits.wait_for_leader_ms` on a live owner computes the result
  again for itself, and none of those results is stored. "Once per key" is
  therefore a rule for the normal case, not for a slow one; with an expensive
  computation the wait time should be set with that in mind.
- **A stuck owner holds the right to store for up to
  `server.request_timeout_ms`** plus one lease time. Until then other
  servers answer without storing; afterwards the next request takes
  ownership and stores.
- **Waiting is polling**, not notification: a waiting server learns of the
  result up to 120 ms after it was published, and each round costs store
  calls.
- **Joiners share the leader's failure** when it is not a cancellation or a
  timeout of the leader's own request: an engine failure or a validation
  failure is reported to every joiner. After a cancelled leader one of the
  joiners becomes the new leader and the others join it, so the result is
  still computed once.
- Coordination adds store round trips to every computed result (acquire,
  re-read, renew, publish, release). It is skipped with the in-process store,
  where flights are sufficient.
- Duplicate suppression is per key. Two different keys that happen to cost
  the same model call are not merged.

## How it is tested

- `internal/core/accept_test.go`, `TestT10ConcurrentRequestsComputeOnce`: 20
  concurrent identical requests in one process: 1 run, 1 computed, 19 joined.
- `internal/core/local_test.go`, `TestJoinerSurvivesACancelledLeader`: a
  request that joined a computation gets its answer although the request
  leading it was cancelled.
- `internal/core/remote_test.go`: `TestT10TwoServersComputeOnce` (two servers
  on one store), `TestT10OwnerFailureIsTakenOver` (the owner stops; takeover
  after the lease time; the late publish is refused and counted as
  `lease_lost`), `TestLeaseIsRenewedDuringALongComputation` (a computation
  three times as long as the lease is stored, with no `lease_lost`),
  `TestSlowOwnerDoesNotFailOthers` (a live, slow owner: the other server
  answers with `owner_slow` and does not store; after the longest request
  time the owner stops renewing, the next request takes ownership and
  stores, and the stuck owner's late result is not stored).
- `internal/store/contract_test.go`, `TestStoreContract`: two owners at once
  are refused; takeover after expiry yields a larger token; the expired owner
  cannot publish or renew; the current owner can do both, and renewing does
  not change the token; a stale release does not free the current lease.
  Runs against both stores.
- `scripts/e2e-two-servers.sh` (log in `../evidence/e2e-two-servers.log`):
  two separate server processes on one store server.
- Acceptance record T10 (`../evidence/acceptance.md`): PASS with two server
  instances in one test process and with two separate server processes.
