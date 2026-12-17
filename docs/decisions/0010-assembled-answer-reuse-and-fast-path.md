# 0010 - Reusing the assembled answer, and the per-thread fast path

Status: accepted, in force for 0.1.0. Can be turned off with
`storage.response_cache: false`.

## Context

When every result behind a question is already stored, the request still does
work: it derives keys, looks entries up, adds or compares them, renders a
sentence, encodes JSON, and updates shared counters and the request record.
For a question that is repeated unchanged, all of that produces the same bytes
as last time.

The requirement is to make the repeated question as cheap as a single lookup
without weakening anything from [0004](0004-row-level-source-revisions.md)
and [0005](0005-coupled-conditions-stay-in-the-aggregate.md): no answer may
be returned that a full evaluation would not return at this moment.

## Options considered

**A. Do nothing.** Always run the full path. Correct, and it stays the path
for everything that is not an exact repeat. Not sufficient for the lookup
cost the RESP listener is meant to reach
([0011](0011-resp-listener-event-loop.md)).

**B. Store the final answer as an entry keyed by the question text**, with a
lifetime. Not chosen. This is the whole-answer cache the product exists to
improve on: it would have to be invalidated separately from the results it
was built from, and for its lifetime it could outlive a source change.

**C. Store the combined value in the store, keyed by its inputs** (as
`synthesize` is). Not chosen for pure aggregates: it adds a store write and a
read to save a few integer operations, and it does not remove the rendering
and encoding cost.

**D. Keep the assembled answer in process memory, attached to the plan, tied
to the exact entry objects it was built from, and use it only after
re-validating those entries on every request.** Chosen.

## Decision

### What is kept

After a request, `respond` keeps a `hitMemo` on the memoized plan when all of
these hold: normal cache mode; `cache.status` is `full`; the plan is shared
(no conversation, no context document, not a follow-up); none of its
aggregates is itself stored; no explicit `response_format`; no notes and no
degraded dependency; `storage.response_cache` is on.

A `hitMemo` holds the answer text and data, the node reports, the cache
summary, **pointers to the entry objects** the answer was built from, the
configuration object in force, and the response body encoded twice (with and
without node reports). It is not stored anywhere but in the process, and has
no lifetime of its own.

### Validation on the full path (`run.execute`)

A later identical request still does the following every time:

1. validates the request, resolves the scope, applies the rate limit;
2. reads the current view (generation and source revisions), strictly or
   within the bound ([0009](0009-local-tier-and-read-consistency.md));
3. takes the plan's keys for that view, deriving them again if a revision,
   the model revision or the prompt revision changed;
4. looks up each entry by key - in the local tier or the store - and requires
   the lookup to return **the same entry object** that the kept answer was
   built from, with the current generation.

If every check passes, the kept answer is returned with
`cache.response_reused: true`; `work` is all zero because nothing was
combined. If anything differs - a new revision yields other keys and therefore
other entries; an expired or removed entry is not returned; a recomputed entry
is another object - the request continues on the normal path and, if it ends
`full` again, replaces the kept answer.

Not eligible: `cache: only`, `bypass`, `refresh`; requests with
`conversation_id` or `response_format`; a configuration reloaded since the
answer was kept; requests selected for sampled re-verification.

### Validation on the per-thread fast path (`Local.AppendAnswer`)

The I/O threads of the RESP listener go one step further for a plain
`SPLICE.ASK "question"`: they do not enter `Service.Ask` at all when memory
alone can answer. Each request still checks:

- the current generation;
- the current revision of every source the plan reads, against the revisions
  the kept keys were derived from;
- that every entry behind the answer is not marked removed, not expired, and
  of the current generation;
- that the credential is still valid;
- with an engine configured, that the model revision was confirmed within the
  last 60 seconds and, with the prompt revision, is unchanged.

Equality of revisions makes re-deriving the keys unnecessary: keys are a pure
function of plan and revisions. Holding the entry objects makes a lookup
unnecessary where the store can tell the holder that an entry was removed;
the in-process store marks the object. With the remote store the fast path
runs only under `bounded` consistency and only within the staleness bound.
Everything else makes it decline, and the caller uses the full path. The full
list of conditions is in
[`../architecture.md`](../architecture.md#10-the-per-thread-fast-path).

### Bookkeeping without shared writes

- **Statistics are batched per I/O thread.** A `Local` accumulates request
  counts, reuse counts, a latency histogram and per-entry hit counts, and
  applies them to the shared counters once per pass over the ready
  connections (`Local.Flush`), or earlier when 256 distinct entries have
  accumulated. Totals are exact; they appear with a delay of one pass.
- **Request ids are taken in blocks of 256 per thread**, so ids are unique
  but not ordered across threads.
- **Request records are lazy.** The fast path stores a small record (sequence
  number, time, duration, plan, kept answer, scope). The full record is built
  only when the explanation is requested, and is scope-checked like any
  other.

### Interaction with sampled re-verification

`observability.verify_sample_rate: N` asks for one in N requests to recompute
the deterministic results they reuse and compare them with what is stored
(`verifyReused`; described in
[`../architecture.md`](../architecture.md#sampled-re-verification-of-reused-results)).
A shortcut that skips the computation would hide exactly what this check is
for, so:

- a request selected by `Service.sampled` does not take the assembled-answer
  shortcut; it looks its entries up, runs the candidate search, recomputes
  the eligible leaves it reused (by exact key or as a similar candidate),
  compares digests, and assembles the answer again;
- selection uses one server-wide counter, advanced once by every request
  that could be sampled on either path; every N-th tick selects. When the
  fast path takes a selected tick it declines the request and records that a
  sample is owed; `Service.sampled` pays owed samples first, so that very
  request reaches `run.execute` and is verified;
- on a mismatch of a result reused by exact key the stored entry is deleted
  and the recomputed value is used. The kept answer was built from the
  deleted entry object, so it can no longer validate; the next full request
  rebuilds it from fresh entries. On a mismatch of a result reused as a
  similar candidate the entry stays (it is right for its own question) and
  only this reuse is refused. Outcomes are counted in
  `splicecache_reuse_verified_total{kind,outcome}`.

The rate is therefore one in N of all requests, however they are answered
(`TestSamplingRateHoldsAcrossBothPaths`); with N equal to 1 every request is
sampled and the fast path is never taken.

## Consequences

Gained:

- A repeated question costs a view read, pointer comparisons and one write of
  prepared bytes. In-process, one validated lookup on the fast path takes
  about 0.3 µs on one core (`BenchmarkLocalLookup`, as recorded in
  `../evidence/acceptance.md`).
- No new invalidation rule: the kept answer is valid exactly as long as the
  entries behind it are, and that is checked each time.

Costs:

- **More state per plan** in process memory: the kept answer and two encoded
  bodies for each memoized question that was answered in full. The plan memo
  is bounded by `limits.plan_memo_entries` per scope and emptied when full.
- **Two paths must give the same answer.** The fast path duplicates part of
  the response encoding; a change to the response format has to be made in
  both.
- **Pointer identity is the test**, so with the remote store the shortcut
  works only while the local tier holds the entries. An entry evicted from
  the tier and read again is a new object; the request takes the normal path
  once and keeps a new answer.
- A request served by the fast path is not entered in the slow log and does
  not arm a deadline; it cannot block.
- `work` reads zero for a reused answer, which is accurate for that request
  but hides what the first evaluation cost.
- The fast path serves the credential's default namespace and plain questions
  only.
- With sampling on, the fast path adds one shared counter update to every
  request it answers, and every N-th request takes the full path.

## How it is tested

- `internal/core/scenario_test.go`,
  `TestAssembledAnswerIsReusedOnlyWhileItsEntriesStand`: the third identical
  request reuses the answer; the pre-encoded body decodes to the same
  document as the regular encoding; explain still works; the shortcut is not
  taken after a price change, after expiry, after a namespace invalidation,
  for `refresh`, or for another scope, and resumes on the new entries.
- `internal/core/local_test.go`, `TestLocalFastPathMatchesFullPath`: the fast
  path declines before an answer exists, returns the same answer as the full
  path, is counted in the statistics after a flush, can be explained, and
  declines for another scope and after a source change, an eviction, a
  namespace invalidation and an expiry.
- `internal/core/local_test.go`,
  `TestSampledVerificationCatchesAWrongStoredResult`: with a sample rate of 1,
  matching entries verify and stay; a stored value altered behind the cache's
  back is detected, removed and not returned; the fast path declines.
- `internal/core/local_test.go`, `TestSamplingRateHoldsAcrossBothPaths`: with
  a rate of 1 in 4, about a quarter of 400 requests are sampled when they are
  offered to the fast path first.
- `internal/core/scenario_test.go`, `TestT03PartialReuseAcrossRequests` runs
  with `storage.response_cache: false`, so per-result reuse is tested without
  the shortcut.
- Benchmarks: `BenchmarkLocalLookup`, `BenchmarkLocalLookupParallel`
  (`internal/core/local_test.go`), `BenchmarkHitOneResult`,
  `BenchmarkHitTwoResultsCombined` (`internal/core/bench_test.go`).
