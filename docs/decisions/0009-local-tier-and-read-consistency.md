# 0009 - Local tier in front of the remote store, and strict or bounded reads

Status: accepted, in force for 0.1.0. `strict` is the default and the mode the
remote-store tests run in.

## Context

With the remote store every lookup is a network round trip. Entries are read
far more often than they are written, and the same entries are read again and
again. Two questions follow:

1. May a server keep copies of entries in its own memory, and what makes a
   copy safe when another server can invalidate at any time?
2. Must every request ask the store for the current generation and source
   revisions, or may a server trust what it learned a moment ago?

## Options considered

For copies of entries:

**A. No local copies.** Always safe, always a round trip per lookup. Not
chosen.

**B. Local copies with a time limit.** A copy is trusted for some seconds. Not
chosen: it serves results of a superseded revision until the time limit
passes, on every server but the one that made the change.

**C. Local copies with invalidation messages between servers.** Not chosen:
it needs a channel between servers, and correctness would depend on every
message arriving.

**D. Local copies that need no invalidation because the key already says what
they depend on.** Chosen.

For the view of generation and revisions:

**E. Always read it from the store** (`strict`). Chosen as the default.

**F. Reuse a recently confirmed view for a bounded time** (`bounded`). Offered
as an explicit setting.

## Decision

### The local tier

`cache.Tier` is a bounded in-process map of entries a server has read from or
published to the remote store (`storage.local_tier_bytes`, default 256 MiB;
64 shards; when over budget, a shard drops expired entries and its less
valuable half). It is used only with a shared store.

A copy is safe by construction:

- **Entries are immutable.** A key is published once with one value; a
  correction is a new key.
- **The key names every source revision** the result was computed from
  ([0004](0004-row-level-source-revisions.md)). After a source changes, new
  requests derive a different key. The old copy is not wrong; it is simply
  never asked for again.
- **The generation is compared on every use.** A namespace-wide invalidation
  changes the generation; a copy of an older generation is dropped when it is
  next looked at.
- **Expiry is absolute** and is checked against the clock when the copy is
  read.

So the only thing a server must learn from the store to use its copies
correctly is the current view: the generation and the revisions. No message
about individual entries is ever needed.

### Strict and bounded

`storage.read_consistency`:

- **`strict`** - `rowsFor` reads the view from the store for every request.
  A change acknowledged by any server is seen by the next request on every
  server. Cost: at least one store round trip per request, even when every
  entry is in the local tier.
- **`bounded`** - a view confirmed less than `storage.bounded_staleness_ms`
  ago (default 100 ms) may be reused, for requests in normal cache mode, when
  it covers every source the plan reads. A view is replaced whenever the
  store is read; merging newer rows into it does not extend its age.

Regardless of the setting, the store is always asked when it matters for what
gets written or released after work was done:

- publishing is conditional inside the store on the actual generation and
  revisions;
- the final re-check after a computation always reads the store;
- `cache: only`, `bypass` and `refresh` requests, and all administrative
  reads, do not use a bounded view.

## Consequences

Gained:

- Repeated lookups are served from process memory; in strict mode a fully
  cached request costs one small round trip (the view) instead of one per
  entry.
- No invalidation traffic between servers, and nothing to go wrong if servers
  cannot reach each other.
- The assembled-answer shortcut works with the remote store, because the tier
  returns the same entry object on repeated lookups
  ([0010](0010-assembled-answer-reuse-and-fast-path.md)).

What `bounded` trades:

- **Staleness.** After a source is changed or a namespace invalidated through
  one server, another server may keep answering from the previous revision or
  generation for up to `storage.bounded_staleness_ms`. The answers it gives
  were correct for the view it holds; they are not correct for the new state.
  The server that made the change drops its own view at once.
- In return, repeated questions can be answered without any store round trip,
  and the per-thread fast path becomes available with the remote store (it
  always declines under `strict`).
- Nothing stale can be *stored* in either mode.

Costs in both modes:

- Memory for the tier, bounded by the setting. An entry larger than one
  sixty-fourth of the budget is not kept.
- Hit counts and eviction value are per process.
- An entry deleted in the store for capacity reasons can still be served from
  a local copy until that copy expires or is evicted. Such an entry is still
  valid; only its storage was reclaimed.

## How it is tested

- `internal/core/remote_test.go`, `TestRemoteStoreSharedAcrossServers`: one
  server computes, the other reuses; after both hold local copies, a price
  change made through one server is reflected in the next answer of the other
  (strict mode).
- `internal/core/scenario_test.go`,
  `TestAssembledAnswerIsReusedOnlyWhileItsEntriesStand`: copies are not used
  after a source change, an expiry or a namespace invalidation.
- `internal/core/accept_test.go`, `TestExpiryIsAbsolute`.
- `internal/core/remote_test.go`, `TestReadConsistency`: with `bounded`, a
  price changed through another server is served once the staleness bound has
  passed; with `strict`, the next request already sees it. The bound itself
  is enforced by the comparisons in `rowsFor` (`internal/core/core.go`) and
  `Local.AppendAnswer` (`internal/core/local.go`).
