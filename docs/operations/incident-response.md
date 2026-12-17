# Incident response

Symptom, what to check, what to do. Commands assume an operator or admin
token; outside demo mode add `--credentials-file secrets/admin_token` (or set
`SPLICECACHE_TOKEN_FILE`), and `--addr` / `--admin-addr` if the ports are not
the defaults.

First look, for any incident:

```sh
splicecache-cli health            # ready, or the reason it is not
splicecache-cli health --live     # is the process alive at all
splicecache-cli info              # mode, store status, which features are degraded
splicecache-cli doctor            # configuration, secrets, store write and read, durability, embedding, engine
splicecache-cli stats             # errors, reuse, in flight and queued, degraded dependencies
```

`stats` prints two error figures, for example `errors 40.0% (server 0.0%)`.
The first counts every refused or failed request, including questions that
needed clarification and requests over a limit; the second counts only
failures on the server's side (5xx). A high first figure with a low second
one points at callers or limits, not at the server.

Exit codes of the CLI: 0 ok, 2 bad arguments or configuration, 3 permission
denied, 4 dependency unavailable, 5 timeout, 6 validation failed.

## 1. The store is unreachable or degraded

**Symptoms.** Requests fail with 503 `STORE_UNAVAILABLE`; `health` prints
`not_ready: the result store is unreachable`; `info` shows
`status degraded` and `storage ... degraded`; `splicecache_degraded` is above
0 and `splicecache_store_errors_total` rises. The process stays alive
(`health --live` prints `alive`), so an orchestrator takes it out of rotation
without restarting it.

**What still works.** Nothing that depends on versioned sources: without the
store the revision of a source cannot be confirmed, so the server refuses
rather than answer unverified. Questions that read no source are computed
around the cache and reported with `"degraded": ["store"]`.

**Check.**

```sh
splicecache-cli doctor
```

`store reachable` and `store write and read` name the failure. Look at the
store server itself: is it running, does the URL in `storage.url_file` point
at it, is the password right, is the network path open. With a store cluster
the server follows the cluster's redirections on its own, but it needs every
node that owns slots to be reachable from the server, and `doctor` reads the
durability settings of the node named in the URL only.

**Act.** Bring the store server back. The server reconnects on its own;
nothing needs restarting. Confirm with a question whose results were stored
before:

```sh
splicecache-cli ask "..." --explain      # expect "cache full" or "partial", not an error
```

If the store came back from a backup or lost data, do not serve yet: follow
[backup-restore.md](backup-restore.md).

**A special case: the store accepts reads but refuses writes**, for example
because it is out of memory. Stored results are still reused, but every
request that has to compute something fails with 503 `STORE_UNAVAILABLE`
("could not coordinate the computation"). The server reports the dependency
`store_writes` as degraded, with the store's error text:

```text
SpliceCache 0.1.0, mode standard, status degraded
  degraded: store_writes (store script: OOM command not allowed when used memory > 'maxmemory'. ...)
```

(the first line is from `info`, the second from `stats`). `splicecache_degraded`
is 1, `splicecache_store_errors_total{op="lease"}` rises and `doctor` fails
`store write and read`. Readiness stays true, because stored results can
still be served, so `health` prints `ready`. Free or add memory on the store
server; see "Memory pressure" below. The dependency recovers by itself with
the next successful write.

## 2. Readiness is false

`splicecache-cli health` (or `GET /readyz`) prints the reason.

| Reason | Meaning | Action |
|---|---|---|
| `starting` | the dependency check has not finished | wait; look at the log if it stays |
| `the result store is unreachable: ...` | the store did not answer at start, or stopped answering | section 1 |
| `model prefix reuse: ...`, `model engine: ...` or another check name | full mode only: a required check of the doctor is not `PASS` | `doctor --strict` shows the evidence; section 8 |
| `shutting down` | a stop was requested | none |

The server keeps checking: every few seconds during `server.startup_wait_s`,
then every 30 seconds, logging `not ready` with the reason. It becomes ready
by itself once the dependency is usable. Liveness is unaffected, so do not
configure anything to restart the process on failed readiness.

If the process is not running at all, read the last lines of its log. Exit
status 2 means the configuration is invalid or a port is in use; the message
names the key or the port. Validate before starting:

```sh
splicecache-server check --config ./splicecache.yaml --profile local
```

## 3. Publish refusals are rising

`splicecache_publish_refused_total{reason=...}` counts results that were
computed but not stored because a condition no longer held. The answer was
still returned.

| Reason | Meaning | Action |
|---|---|---|
| `source_changed`, `epoch_changed` | a source row was changed, or the namespace was invalidated, while the result was being computed. The request is evaluated again on the new state | expected while sources change; a constant high rate means something rewrites sources in a loop: find the caller in the audit trail (`source.update`, `invalidation.apply`) |
| `lease_lost` | the server that owned the computation could not renew its ownership in time (it renews every third of `storage.lease_ttl_ms`) and another server took the computation over | a stalled server or a slow connection to the store; check the store's latency and the server's log. A long computation alone does not cause this |
| `dependency_gone` | a result this one was built from expired or was removed meanwhile | harmless in small numbers |
| `capacity` | the result did not fit into the namespace's byte or entry budget even after the least valuable entries were removed | section 4 |
| `too_large` | one result exceeds `storage.max_entry_bytes` | raise the limit, or accept that this result is never stored |

## 4. Memory pressure and capacity refusals

**Namespace budget.** `splicecache-cli stats` shows
`stored: N entries, X bytes of BUDGET`. A namespace at its budget removes its
least valuable entries to make room for new ones, so it keeps working, but
results are recomputed soon after they were stored and `node reuse` falls. A
`capacity` refusal means one result did not fit even then. Raise
`storage.max_namespace_bytes` or `resources.max_entries_per_namespace` and
apply with `splicecache-cli config reload`, shorten `storage.default_ttl_s`,
or drop what is stored in that namespace:

```sh
splicecache-cli invalidate --source "*" --dry-run
splicecache-cli invalidate --apply PLAN_ID
```

**Store server memory.** If the store reaches its own memory ceiling it
refuses writes (`store_writes` degraded, the special case in section 1). Raise the ceiling and the
container or host memory behind it, or reduce what is stored as above.

**Server process memory.** Check the `resources` line logged at start
(`memory_limit_bytes`, `memory_limit_source`) and `heap` in `stats`. If the
process is killed by its container or service limit, give it more memory or
lower `storage.local_tier_bytes`, `limits.plan_memo_entries` or
`limits.trace_buffer_size`. If `memory_limit_source` is `none` where you
expected a limit, set `resources.max_memory` explicitly; see
[resource-limits.md](resource-limits.md).

**Busy refusals.** 429 `SERVER_BUSY`, `TENANT_BUSY` and `RATE_LIMITED` are
limits doing their job. `stats` shows `in flight` and `queued`. Find which
tenant produces the load before raising a limit. With a store server the
tenant limits are shared by all servers (`limits.enforcement`); if
`splicecache_store_errors_total{op="limits"}` rises, the store could not
count and each server is counting on its own, so a tenant may get more than
its allowance until the store recovers.

## 5. Requests are slow

```sh
splicecache-cli slowlog --limit 20
```

```text
2026-12-16T19:33:07.298865945Z     1.282 ms  miss     req_643dfb4a1  nodes 1, computed 1, slowest stage compute
```

The slow log lists requests that took at least `observability.slowlog_ms`
(default 250), newest first, without question text. Take a request id and
look at where the time went:

```sh
splicecache-cli explain req_643dfb4a1
```

```text
request  req_643dfb4a1 at 2026-12-16T19:33:07.298865945Z via http (1.282 ms), planner rules
cache    miss: reused 0, computed 1, joined 0 of 1 cacheable results
work     computed 1, combined 0, planner calls 0, model calls 0, replans 0
stages   assemble 0us, compute 907us, lookup 37us, plan 37us, semantic 0us, view 228us
nodes
  n1     Gamma          compute    no_entry           default/gamma/v1
```

`stages` gives microseconds per stage: `plan`, `view` (reading source
revisions), `lookup`, `semantic`, `compute`, `assemble`. Times are UTC.

| Slowest stage | Likely cause | Check |
|---|---|---|
| `view`, `lookup` | the store server or the network to it | its latency; `storage.timeout_ms`; with `read_consistency: strict` every request makes at least one round trip |
| `semantic` | the embedding service | `doctor` (embedding); `semantic.timeout_ms` |
| `compute` | the computation itself, usually a model call, or waiting for another server that owns it | the engine; nodes in `explain`: `join` with reason `other_server` means the result came from the owner, `compute` with reason `owner_slow` means the wait ran out |
| `plan` | a question no built-in rule covers, planned by the model | the engine |

Also check `queued` in `stats`: requests waiting for a computation slot are
slow without any stage being slow.

**A slow owner.** When another server owns a computation and does not finish
within `limits.wait_for_leader_ms` (default 10 seconds), the waiting request
computes the result itself and answers without storing it: `explain` shows
the node as `compute` with reason `owner_slow`, and
`splicecache_nodes_total{action="compute_unowned"}` counts it. Requests are
not failed, but each of them pays the wait plus the computation, and nothing
is stored until the owner finishes or its ownership ends (it stops renewing
after `server.request_timeout_ms`). A rising count means one server is stuck
or much slower than the others: find it in its own slow log and log.

To lower the threshold while investigating, change `observability.slowlog_ms`
in the file and run `splicecache-cli config reload`.

## 6. A wrong answer is suspected

Work from the request, not from the question.

1. Get the request id (the reply, the `X-Request-Id` header, or the caller's
   log) and see what the answer was built from:

   ```sh
   splicecache-cli explain REQUEST_ID
   ```

   Each node says `compute`, `reuse exact`, `reuse semantic` (with the
   similarity) or `aggregate`, the source revision it read, and the entry id.

2. Inspect a reused entry: its arguments, value, the source revision it was
   computed from, and whether it is still current.

   ```sh
   splicecache-cli cache inspect ENTRY_ID
   splicecache-cli source get price/seoul/alpha
   ```

3. Compare with a fresh computation that ignores the cache (operator role):

   ```sh
   splicecache-cli ask "the same question" --cache bypass --explain
   ```

4. Remove what is wrong. Preview first; the preview says how many entries are
   affected and gives a plan id that stays valid for `limits.preview_ttl_s`
   (120 seconds):

   ```sh
   splicecache-cli invalidate --source price/seoul/alpha --dry-run
   splicecache-cli invalidate --apply PLAN_ID
   ```

   Use the id of the source the wrong result read. `--source "*"` starts a
   new generation of the whole namespace. If the namespace changed between
   preview and apply, the apply is refused with 409 `PLAN_STALE`; preview
   again. To replace the result once without touching others, ask with
   `--cache refresh`.

5. If the source itself was wrong, correct it. Only the results that read
   that row are removed:

   ```sh
   splicecache-cli source set price/seoul/alpha --file corrected.json
   ```

6. If a `reuse semantic` node was the cause, the candidate passed the
   similarity threshold and the condition check (numbers, negation, aspect,
   names, time, direction, remaining content words) although it should not
   have. If a declared synonym group made the two wordings meet, remove the
   word from the group in the policy file and restart. Otherwise raise
   `semantic.min_similarity`, or set `semantic.enabled: false` until the case
   is understood, and keep the two questions as a test case.

**Standing check.** `observability.verify_sample_rate: N` (reloadable) makes
one in N requests recompute the deterministic stored results it reused, by
exact key or by resemblance, and compare them. A mismatch is logged at error
level, counted in
`splicecache_reuse_verified_total{kind="exact"|"semantic",outcome="mismatch"}`
and in `splicecache_reuse_rejected_total{reason="verification_mismatch"}`,
and the fresh value is used for the answer.

- `kind="exact"`: the stored value is wrong for its own key
  (`a stored result differs from its recomputation; the entry was removed`).
  The entry is removed. This is a defect worth a bug report with the entry id.
- `kind="semantic"`: the stored entry is right for the question it was stored
  for, but reusing it for this differently worded question was wrong
  (`a result reused by resemblance differs from the recomputation for this
  question`). The entry is kept. Raise `semantic.min_similarity` and keep the
  two questions as a test case.

Turn it on, for example at 100, while investigating. Model-written results
are not sampled, because they do not reproduce bit for bit.

## 7. A credential leaked

1. Delete the credential's line from the credentials file
   (`auth.credentials_file`). No restart is needed: the server notices the
   change within a few seconds, and requests in progress under that
   credential are refused with 403 `CREDENTIAL_REVOKED`.
2. Confirm that it is dead (the CLI exits with status 3):

   ```sh
   splicecache-cli --credentials-file leaked.token ping
   ```

   ```text
   splicecache-cli: a valid bearer token is required (401 UNAUTHENTICATED)
   ```

3. Issue a replacement under the same id:

   ```sh
   splicecache-server token --id NAME --role reader --tenant TENANT --group GROUP \
     --namespaces NS --credentials-file secrets/splicecache_auth --out secrets/NAME.token
   ```

4. Review what the credential could do. An `admin` or `operator` token: read
   the audit trail for `invalidation.apply`, `source.update`, `config.reload`
   and `shutdown` events by that actor, and re-check sources it may have
   changed (`source get`). A `reader` token could only read results of its
   namespaces.
5. In Kubernetes, update the Secret that holds the credentials file; the
   mounted file is refreshed and re-read without a restart.

If the **scope secret** or the **store password** leaked, replace it and
restart every server. A new scope secret makes everything stored so far
unreachable; the cache starts empty.

## 8. The model engine is down

Applies when `inference.engine` is configured.

**Symptoms.** Questions that need the engine fail with 503
`ENGINE_UNAVAILABLE` (retryable); `info` shows the inference status as
degraded; `splicecache_engine_calls_total{outcome="error"}` rises. In full
mode a server that was not ready stays unready.

**What still works.** Everything the built-in rules cover, and every
model-written result that is already stored and still valid.

**Check and act.**

```sh
splicecache-cli doctor --strict
```

`model engine` shows whether the engine answers and which model revision it
serves; `model prefix reuse` shows the three probe requests with their reused
token counts. Bring the engine back. If its model or revision changed, results
written under the old revision are not reused, because the revision is part
of their key; expect a cold start for model-written results. If you changed
prompts, change `inference.prompt_revision` too.

**The model build cannot be identified.** If the engine answers questions
but its model listing cannot be read, and the server has not seen it before,
results that depend on the model are neither reused nor stored. Answers are
still returned, with the note "the model build could not be identified;
results that depend on the model were neither reused nor stored", and
`cache: only` requests get 409 `CACHE_INCOMPLETE`. Every such question costs
a model call until the listing is readable again; check `inference.base_url`
and the engine's model endpoint.

The embedding service failing is milder: requests continue with exact keys
only and report `"degraded": ["embedding"]`.

Nothing in this section has been exercised against a real engine.
