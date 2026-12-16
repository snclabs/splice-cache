# 0004 - Row-level source revisions inside keys, conditional publish, and a generation per namespace

Status: accepted, in force for 0.1.0.

## Context

Results are computed from sources that change: a price row is corrected, a
document is edited. The requirements:

1. A change to one row must invalidate the results that read that row and
   nothing else.
2. After the change no request may receive a result computed from the old
   row, on any server, from the moment the change is acknowledged.
3. A computation that started before the change and finishes after it must
   not leave its result in the store.
4. An operator must be able to see what an invalidation would remove before
   it happens, and the preview must not be applied to a state it did not
   describe.
5. There must be a way to invalidate a whole namespace at once.

## Options considered

**A. Expiry only.** Let entries age out. Not chosen: stale answers for up to
the lifetime of an entry violates requirement 2.

**B. Delete affected entries when a source changes, keys unchanged.** Not
chosen on its own. Deleting is not atomic with computations in flight: a
computation that read the old row can publish after the delete, and its entry
then sits under the same key the new row would use (requirement 3). Every
server holding a local copy would also need to be told.

**C. One version number for the whole namespace.** Not chosen as the only
mechanism: any change would invalidate everything (requirement 1). It is kept
as the tool for requirement 5.

**D. A revision per source row; the revision is part of every key that read
the row; publishing is conditional on the revision still being current; a
generation counter per namespace for wholesale invalidation.** Chosen.

## Decision

- **Revisions.** Every source (`price/<region>/<service>`, `doc/<id>`) has a
  revision per scope. Revision 1 is the catalog's. Writing a source stores
  `max(stored, catalog) + 1`; revisions only move forward.
- **Revisions inside keys.** A leaf key contains the id and revision of every
  source the leaf reads ([0002](0002-keys-from-meaning-not-wording.md)). When
  a row moves to revision 2, the key a new request derives differs from the
  key of every result computed from revision 1. Old results become
  unreachable at that instant, wherever they are stored or copied. Deleting
  them afterwards is housekeeping, not what makes the answer correct.
- **One view per attempt.** A request reads the generation and all revisions
  its plan needs in one store call and derives every key from that view.
- **Conditional publish.** A result is written only if, in the same atomic
  step, the generation and every source revision are still the ones the
  computation read (`store.Cond`, the publish script of the remote store, the
  scope lock of the in-process store). Otherwise the store answers
  `source_changed` or `epoch_changed` and writes nothing.
- **Final re-check and re-evaluation.** If an attempt computed or joined
  anything, the view is read again before the answer is released. If it
  moved, or a publish was refused for that reason, the attempt is discarded
  and run again on the new view, at most `planner.max_replans` times, then
  `409 VERSION_CONFLICT`.
- **Generation.** Each scope has a counter (epoch in the code). Entries record
  the generation they were published in and are ignored under any other.
  Incrementing it invalidates the namespace in one step.
- **Preview, then apply.** `preview` stores a plan holding the source, its
  revision, the generation and the affected count, valid for
  `limits.preview_ttl_s`. `apply` requires the admin role and carries the plan
  out only if generation and revision still equal the plan's; otherwise
  `409 PLAN_STALE`. A plan is deleted when applied or found stale.

### Why a late result cannot be published

```mermaid
sequenceDiagram
  participant Q as Request
  participant S as Store
  participant A as Admin
  Q->>S: view: price row at revision 1
  Note over Q: computes from revision 1
  A->>S: write price row, now revision 2
  Q->>S: publish if row is at revision 1
  S-->>Q: refused, source_changed
  Q->>S: view again: revision 2
  Note over Q: computes again, key names revision 2
  Q->>S: publish if row is at revision 2
  S-->>Q: stored
```

The comparison and the write are one step inside the store, so there is no
interval in which the old result can slip in. Even if the old result had been
written a moment before the change, it would sit under a key that names
revision 1 and no later request derives that key.

## Consequences

Gained:

- Invalidation is exactly as wide as the change: in the acceptance scenario a
  changed Alpha price leaves the Beta and Gamma results untouched and Beta is
  never recomputed.
- Local copies of entries need no invalidation messages
  ([0009](0009-local-tier-and-read-consistency.md)).
- A wrong sequence of operator actions is refused instead of applied.

Costs:

- **The server is the authority for revisions.** A source changes only when
  it is written through `PUT /admin/v1/sources/{id}`. A change made elsewhere
  and not written here is invisible to the cache.
- Every request reads the view (one store round trip in strict mode), and a
  request that computed something reads it twice.
- Results of superseded revisions occupy space until they are deleted. The
  list of affected entries is followed through dependents and capped at
  20,000 per operation; anything beyond the cap stays unreachable and leaves
  by expiry.
- A burst of changes to the same row can exhaust `planner.max_replans`; the
  request then fails with a retryable conflict instead of returning a result
  of unknown age.
- **Restoring a backup of the remote store brings back old revision numbers.**
  A result invalidated after the backup can become reachable again. The
  procedure after a restore is to start a new scope generation by raising
  `auth.policy_epoch` and re-applying the source changes made since the
  backup.

## How it is tested

- `TestT07CoupledDiscountAndRowLevelInvalidation`: one changed row; only the
  results that read it are recomputed.
- `TestT08LateResultIsNotPublished`: a computation is held while its row
  changes; the late publish is refused (`source_changed`), the answer is
  evaluated again on the new revision (`replans` = 1), unrelated entries
  still hit, and a preview older than the change is refused (`PLAN_STALE`).
- `TestInvalidationPreviewThenApply`: role checks, a preview changes nothing,
  apply removes exactly the affected entry, a plan cannot be applied twice, a
  namespace-wide plan moves the generation.
- `TestT04EvidencePerDocument`: editing one document invalidates only its
  evidence.
- `TestStoreContract`: publishing against a stale generation or a stale
  revision is refused on both stores; revisions only move forward.
- `TestAssembledAnswerIsReusedOnlyWhileItsEntriesStand` and
  `TestLocalFastPathMatchesFullPath`: the shortcuts decline after a source
  change and after a namespace invalidation.
- Restore hazard and procedure:
  `TestT14RestoreDoesNotResurrectInvalidatedEntries` in
  `internal/core/remote_test.go`.

All in `internal/core` except `TestStoreContract` (`internal/store`).
