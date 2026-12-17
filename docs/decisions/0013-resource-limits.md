# 0013 - Resource limits at four levels, refused explicitly

Status: accepted, in force for 0.1.0. None of the defaults was sized for a
particular workload.

## Context

A cache server is shared. One caller's large question, one tenant's burst or
one namespace's growth must not take the service away from the others, and
the process must stay inside what its host or container gives it. When a
limit is reached the caller has to be told which one and whether retrying can
help; a process that slows down or is killed without explanation is the
failure to avoid.

## Options considered

**A. No limits inside the server; rely on the host.** Not chosen. The host
can only stop the whole process. It cannot tell one tenant from another, and
a kill for memory loses every request in flight.

**B. One global limit on concurrent requests.** Not chosen alone. It protects
the process and nothing else: one tenant can hold every slot, and it does not
bound stored data, plan size or request size.

**C. Limits at each level where a resource is consumed - process, namespace,
tenant, request - each with its own explicit refusal.** Chosen.

## Decision

Every limit is a configuration key. A reached limit produces a structured
error with a code, never a silent drop (`../../api/openapi.yaml` lists the
codes). 429 and 503 replies carry `Retry-After: 1`. The operator's view of
each key is in
[`../operations/resource-limits.md`](../operations/resource-limits.md).

### Process (`resources.*`, `limits.max_concurrent`, `limits.queue_limit`)

| Key | Effect when reached |
|---|---|
| `resources.max_memory` | Soft memory limit given to the Go runtime. `auto` uses 90% of the container's memory limit when one is found; a size sets it; `0` removes it. It makes the garbage collector work harder; it is not a hard cap. |
| `resources.cache_memory` | Budget of the in-process store over all namespaces. `auto` is half of the memory limit (no budget when there is no limit). A result that does not fit after eviction is returned but not stored. |
| `resources.cpu_threads` | Number of threads running Go code; 0 leaves it to the runtime. |
| `resources.max_connections` | Open connections of the API listener and of the RESP2 listener. |
| `resources.max_namespaces` | Scopes a process tracks. A request for a further one gets `429 NAMESPACE_LIMIT` (not retryable). |
| `resources.read_timeout_ms`, `resources.write_timeout_ms`, `resources.idle_timeout_s`, `resources.max_header_bytes` | Applied by the HTTP layer; idle RESP2 connections are closed after `resources.idle_timeout_s`. |
| `limits.max_concurrent` | Requests that may be computing at once. |
| `limits.queue_limit` | Requests that may wait for a computing slot. Beyond it: `429 SERVER_BUSY`. |

The concurrency gate applies to requests that have something to compute. A
request answered entirely from stored results does not pass it.

**Container limit detection** (`internal/ops/resources.go`). With
`max_memory: auto` the server reads the memory limit of its control group:
the limit at the root of the visible hierarchy (both the unified and the
older layout), and, following the process's own group path from
`/proc/self/cgroup`, the limit of that group and of each ancestor - which is
where a service manager on a plain host puts it. The tightest value found
applies. What was resolved is logged once at start (`resources` line).
Detection is implemented for Linux control groups only; where nothing is
found there is no limit unless one is configured.

### Namespace (`storage.*`, `resources.max_entries_per_namespace`)

| Key | Effect when reached |
|---|---|
| `storage.max_entry_bytes` | A larger result is returned to the caller and not stored (`stored: false`, `splicecache_publish_refused_total{reason="too_large"}`). |
| `storage.max_namespace_bytes` | Byte budget of a namespace. Publishing makes room by evicting the least valuable entries: the in-process store as many as needed, the remote store at most 32 per publish. If that is not enough the result is not stored (`capacity`). The periodic sweep also evicts while a namespace is over budget. Either way the caller still gets its answer. |
| `resources.max_entries_per_namespace` | Entry budget; 0 means unlimited. Handled like the byte budget at publish; the remote store evicts at most 4 entries per publish for it. |
| `limits.plan_memo_entries` | Memoized plans per scope; the memo is emptied when full. |

### Tenant (`limits.tenant_*`, `limits.enforcement`)

| Key | Effect when reached |
|---|---|
| `limits.tenant_concurrent` | Requests of one tenant that may be computing at once, across its namespaces. Beyond it: `429 TENANT_BUSY`. |
| `limits.tenant_rate_per_s`, `limits.tenant_burst` | Token bucket; 0 turns it off (default). Beyond it: `429 RATE_LIMITED`. The bucket is kept per scope, that is per namespace of a tenant and access group. |
| `limits.enforcement` | Where the two limits above are counted: `server` - by each server on its own; `cluster` - in the store, shared by every server that uses it; `auto` (default) - in the store with the remote store, per server with the in-process store. |

**Shared counting** (`Store.Admit`, `Store.Leave`, `Store.Take`). With
several servers behind one store, per-server counting would give a tenant
each server's allowance. With shared counting:

- a computing slot is an entry in a sorted set of the tenant
  (`<prefix>:{tenant:<digest>}:admit`, the digest being a keyed hash of the
  tenant name), scored by the request's deadline. A script first drops
  holders whose time has lapsed, then grants the slot only if fewer than the
  limit remain. The slot is given back when the computation ends; a server
  that dies holding slots loses them at those requests' deadlines;
- the rate bucket is a hash per scope (`<prefix>:{scope:<id>}:rate`) refilled
  by a script from the time since it was last touched;
- **if the store cannot count** - the call fails - the server falls back to
  its own per-process counting for that request instead of refusing it, and
  counts the event in `splicecache_store_errors_total{op="limits"}`.

The server-wide slots (`limits.max_concurrent`, `limits.queue_limit`) are
always per process, since they protect the process.

### Request

| Key or field | Effect when reached |
|---|---|
| `server.max_request_bytes` | `413 REQUEST_TOO_LARGE`; on the RESP2 listener a protocol error. |
| `limits.max_query_bytes` | `413 QUERY_TOO_LARGE`. |
| `server.request_timeout_ms`, shortened by `deadline_ms` | `504 DEADLINE_EXCEEDED`; nothing is stored by a request that timed out or was cancelled. |
| `planner.max_nodes`, `planner.max_depth` | `422 PLAN_REJECTED`; a model-written plan that exceeds them is discarded. |
| `planner.max_parallel` | Leaves of one request computed at once. |
| `planner.max_replans` | Re-evaluations after a source changed; then `409 VERSION_CONFLICT`. |
| `limits.leaf_retries` | Retries of a leaf that failed with a retryable error. |
| `limits.wait_for_leader_ms` | Wait for another server's computation; after it the waiting server computes the result itself and answers without storing it ([0007](0007-duplicate-suppression-and-leases.md)). |
| `inference.timeout_ms`, `semantic.timeout_ms`, `storage.timeout_ms` | Time limits of calls to the model engine, the embedding service and the remote store. |
| `ttl_s` | Can shorten the lifetime of what the request stores, never extend it. |

The keys in `config.Reloadable` (listed under
`POST /admin/v1/config/reload` in the OpenAPI document) are applied by a
reload; every other key needs a restart, among them `resources.max_memory`,
`resources.cache_memory`, `resources.cpu_threads`,
`resources.max_connections`, the timeouts of the HTTP layer and
`limits.max_concurrent` (the number of computing slots is fixed when the
process starts).

## Consequences

Gained:

- A caller always learns which limit applied and whether to retry.
- A full namespace or an oversized result degrades to "computed but not
  stored", not to an error.
- The same binary adapts to a small container and a large host without a
  setting.

Costs and limits:

- **Many keys.** Around thirty settings bound resources; defaults are
  starting values, and nothing beyond the authoring host has been measured.
- **Shared counting costs store calls.** With enforcement in the store, every
  request with a rate limit makes one store call, and every computing request
  with a tenant allowance makes two (take the slot, give it back).
- **Fail-open on store errors.** When the store cannot count, limits are
  applied per server for that request, so during a store outage a tenant can
  briefly exceed the shared allowance. The alternative, refusing requests
  because the limiter is unavailable, was judged worse.
- **Server-wide slots and the namespace count stay per process.** Stored
  bytes and entries, in contrast, are accounted in the shared store.
- **The rate limit is per scope, although its key says tenant.** A tenant
  with several namespaces has one bucket per namespace.
- **The count of tracked namespaces only falls with a restart.**
- **`max_memory` is soft.** A process that needs more than its container
  allows is still killed by the kernel.
- With a rate limit configured, the per-thread fast path is not used, because
  rate limiting is done on the full path
  ([0010](0010-assembled-answer-reuse-and-fast-path.md)).
- The diagnostics listener is not subject to `max_connections`.
- Sampled re-verification recomputes outside the concurrency gate.

## How it is tested

- `internal/core/accept_test.go`: `TestT14CapacityLimits` (entry budget, byte
  budget, per-entry size limit, with correct answers under pressure),
  `TestLimitsAndValidation` (oversized question 413, empty question 400, rate
  limit 429, unknown region refused), `TestT15CancellationStoresNothing`
  (cancelled and timed-out requests store nothing; a draining server refuses
  with 503), `TestCacheModes`, `TestServerQueueLimit`
  (`limits.max_concurrent` and `limits.queue_limit`: work beyond the running
  and waiting allowance is refused, waiting work runs when a slot frees),
  `TestTenantConcurrencyOnOneServer`, `TestNamespaceLimit`.
- `internal/core/remote_test.go`, `TestTenantLimitsAreSharedAcrossServers`:
  two servers on one store share the tenant's concurrency allowance and the
  rate bucket.
- `internal/ops/resources_test.go`: `TestContainerMemoryDetection` (limits
  read from fake control-group trees: container root, nested service group,
  tightest ancestor), `TestApplyResources`.
- `internal/api/api_test.go`, `TestRESPIdleTimeoutAndConnectionLimit`
  (`resources.idle_timeout_s` and `resources.max_connections` on the RESP2
  listener).
- `internal/store/contract_test.go`, `TestStoreContract`: budgets at publish
  and eviction in the sweep, on both stores.
- `internal/config/config_test.go`: `TestSizes` (size syntax),
  `TestEverythingWrongIsReportedAtOnce`,
  `TestReloadAppliesOnlyReloadableSettings`.
- `internal/api/api_test.go`: `TestHTTPErrorsAreStructured` (body over the
  request limit is 413).
- Not covered by an automated test in this version:
  `resources.max_connections` on the HTTP listeners, and the fallback to
  per-server counting when the store cannot count.
