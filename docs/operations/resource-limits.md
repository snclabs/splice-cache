# Resource limits

Every limit SpliceCache 0.1.0 applies, where it is set, and what a caller or
an operator sees when it is reached. Keys are explained one by one in
[configuration.md](configuration.md).

None of the defaults is sized for a particular workload. They are starting
values; nothing beyond the authoring host has been benchmarked.

## Overview

| Layer | Set with | Limits |
|---|---|---|
| Process | `resources.*` | memory, cache memory, CPU threads, connections, timeouts, tracked namespaces |
| Request | `server.*`, `planner.*`, `limits.max_query_bytes`, `storage.max_entry_bytes` | body and question size, time, plan size, result size |
| Tenant and namespace | `limits.*`, `storage.max_namespace_bytes`, `resources.max_entries_per_namespace` | concurrency, request rate, stored bytes and entries |
| Store server | `store.conf` (`maxmemory`), `STORE_MEMORY` | memory of the result store |
| Container, service, pod | Compose `.env`, systemd unit, Kubernetes `resources` | what the process is given; the server reads it for `auto` |

Refusals carry a structured body, `{"error": {"code", "message", "retryable", ...}}`.
Replies with status 429 or 503 also carry `Retry-After: 1`. The CLI maps 429
and 503 to exit status 4, 504 to 5, and 409 and 422 to 6.

## Process limits (`resources`)

| Key | Default | When it is reached |
|---|---|---|
| `max_memory` | `auto` | A soft limit handed to the Go runtime: the garbage collector works harder to stay below it. It is not a hard cap; the hard cap is the container or service limit, above which the kernel kills the process. |
| `cache_memory` | `auto` (half of the memory limit) | Budget of the in-process store over all namespaces. When a new result does not fit, the namespace being written evicts its least valuable entries; if that does not make room, the result is returned but not stored (`splicecache_publish_refused_total{reason="capacity"}`). Has no effect with `storage.backend: remote`. |
| `cpu_threads` | `0` | Number of threads running Go code. 0 leaves the choice to the runtime. |
| `max_connections` | `10000` | API listener: further connections are not accepted until one closes; they wait in the kernel's queue. RESP listener: further connections are closed at once. The diagnostics listener is not limited. |
| `max_namespaces` | `10000` | A request for a namespace the server does not track yet gets 429 `NAMESPACE_LIMIT`. The count only falls with a restart. |
| `read_timeout_ms`, `write_timeout_ms`, `idle_timeout_s`, `max_header_bytes` | 30000, 120000, 120, 16384 | The connection is closed, or the request is refused by the HTTP layer before it reaches the server's own handlers. `idle_timeout_s` also closes idle connections of the RESP listener. |

### How `auto` resolves

At start the server logs one `resources` line. Read it after changing any
limit:

```text
INFO resources cpu_threads=2 memory_limit_bytes=536870912 memory_limit_source=configured cache_memory_bytes=268435456 max_connections=10000
```

`memory_limit_source` is `container` (a cgroup limit was found), `configured`
(an explicit size) or `none` (no cap applied).

With `max_memory: auto` the server looks for a memory limit in
`/sys/fs/cgroup/memory.max`, in `/sys/fs/cgroup/memory/memory.limit_in_bytes`,
and on the process's own control group, named by `/proc/self/cgroup`, and
each of its ancestors. That covers a limit set by a container runtime and one
set by a service manager on a plain host. It takes the tightest one and uses
90% of it. If none is found there is no cap, and `cache_memory: auto` then
means no cache budget either.

| Where it runs | What `auto` finds |
|---|---|
| Docker, Compose | the container memory limit (`SPLICECACHE_MEMORY` in `.env`, default `1g`) |
| Kubernetes | `resources.limits.memory` of the container. Chart and manifests ship `1Gi`. They also pass the CPU limit, rounded up to whole cores, as `SPLICECACHE_RESOURCES__CPU_THREADS` |
| systemd | `MemoryMax` of the unit (shipped: `2G`), found on the service's own control group |
| macOS, Windows, a plain shell | nothing: no cap. Set a size, for example `resources.max_memory: 2GiB` or `SPLICECACHE_RESOURCES__MAX_MEMORY=2GiB` |

The lookup is covered by `TestContainerMemoryDetection` and
`TestApplyResources`. On the authoring host only the plain-shell case and an
explicit size were run with the real server; a container, a pod and a running
systemd service were not.

With `storage.backend: remote` each server also keeps up to `storage.local_tier_bytes`
(256 MiB) of copies of entries it has read. Keep the memory limit comfortably
above that.

## Request limits

| Limit | Key | Default | When it is reached |
|---|---|---|---|
| Body size | `server.max_request_bytes` | 262144 | HTTP 413 `REQUEST_TOO_LARGE`. On the RESP listener: an error reply, then the connection is closed. |
| Question size | `limits.max_query_bytes` | 8192 | 413 `QUERY_TOO_LARGE`. |
| Time | `server.request_timeout_ms`, or the request's `deadline_ms` if smaller | 60000 | 504 `DEADLINE_EXCEEDED`, retryable. Nothing computed by the request is stored after its deadline. A client that disconnects gets nothing stored either. |
| Plan size | `planner.max_nodes`, `planner.max_depth` | 32, 4 | 422 `PLAN_REJECTED`, for example `invalid plan: 3 nodes exceed the limit of 2`. |
| Parallelism inside a request | `planner.max_parallel` | 4 | No refusal; further results of the request wait their turn. |
| Result size | `storage.max_entry_bytes` | 1048576 | The answer is returned; the oversized result is not stored (`splicecache_publish_refused_total{reason="too_large"}`). |
| Lifetime of a result | `storage.default_ttl_s`, or the request's `ttl_s` if smaller | 3600 | The entry expires and is computed again when next needed. |
| Source changed during the request | `planner.max_replans` | 1 | The request is evaluated again on the new revision; after the allowed number of attempts, 409 `VERSION_CONFLICT`, retryable. |
| `cache: only` and something is missing | | | 409 `CACHE_INCOMPLETE`. |

## Tenant and namespace limits

Only computation is admitted through these gates. A request answered entirely
from stored results does not queue.

| Limit | Key | Default | When it is reached |
|---|---|---|---|
| Computations at once, per server | `limits.max_concurrent` | 256 | Further computations wait. |
| Waiting computations, per server | `limits.queue_limit` | 1024 | 429 `SERVER_BUSY`, retryable. |
| Computations at once, per tenant | `limits.tenant_concurrent` | 64 | 429 `TENANT_BUSY`, retryable. 0 removes the limit. Counted per server or across servers, see below. |
| Request rate, per namespace | `limits.tenant_rate_per_s`, `limits.tenant_burst` | 0 (off) | 429 `RATE_LIMITED`, retryable. Applies to every request, stored or not. Counted per server or across servers, see below. |
| Waiting for another server's computation | `limits.wait_for_leader_ms` | 10000 | No refusal. The request computes the result itself and answers without storing it: the node is reported as `compute` with reason `owner_slow` and `"stored": false`, and `splicecache_nodes_total{action="compute_unowned"}` counts it. |
| Stored bytes, per namespace | `storage.max_namespace_bytes` | 536870912 | See below. |
| Stored entries, per namespace | `resources.max_entries_per_namespace` | 0 (unlimited) | See below. |

### Where tenant limits are counted

`limits.enforcement` decides whether the two tenant limits hold per server or
for the whole installation:

| Value | Counting |
|---|---|
| `server` | Each server counts on its own. With three servers a tenant can run three times `tenant_concurrent`. |
| `cluster` | Counted in the store and shared by every server that uses it. Tenant names are stored only as keyed digests. |
| `auto` (default) | `cluster` with `storage.backend: remote`, `server` with the in-process store. |

If the store cannot count (it is unreachable or refuses writes), a server
falls back to its own count for that request and increments
`splicecache_store_errors_total{op="limits"}`. `limits.max_concurrent`,
`limits.queue_limit` and `resources.max_namespaces` are always per server.

### A slow or stuck owner

When several servers need the same missing result, one of them owns the
computation and the others wait for it. An owner renews its ownership every
third of `storage.lease_ttl_ms`, for at most `server.request_timeout_ms`; a
stuck owner therefore cannot hold a result longer than that. A waiting
request gives up after `limits.wait_for_leader_ms`, computes the result
itself and answers without storing it, so a slow owner delays others but does
not fail them.

`splicecache-cli stats` shows usage against the byte budget:

```text
  stored: 1 entries, 636 bytes of 1200; index vectors 0
```

### A namespace at its budget

The caller always gets the answer. Before a new result is stored, the
namespace makes room by removing its least valuable entries: those that are
cheap to recompute, large, rarely reused or close to expiry.

- **In-process store** (`storage.backend: memory`). Expired entries go first,
  then the least valuable ones, until the new result fits. Observed with an
  entry budget of 2: three different questions were all stored, and two
  entries remained.
- **Store server** (`storage.backend: remote`). One publish removes up to 32
  of the least valuable entries for the byte budget, and one for the entry
  budget. Observed with a byte budget of 1200, which holds one result: five
  different questions were each stored (`"stored": true`) and one entry
  remained afterwards.

Only if that is not enough is the result returned without being stored, with
`splicecache_publish_refused_total{reason="capacity"}` counting it. That
happens when a single result needs more room than removing 32 entries frees,
or more than the budget itself. A housekeeping pass every 15 seconds removes
expired entries and brings a namespace back under a budget that was lowered;
with a store server it covers every namespace the store knows, not only the
ones this server has served.

A namespace that keeps evicting stores little that lasts: results are
recomputed soon after they were stored, and reuse falls
(`splicecache-cli stats`, `node reuse`). Raise the budget (`config reload`
applies it), shorten `storage.default_ttl_s`, or split the workload over
namespaces.

## Memory of the store server

The generated `store.conf` sets `maxmemory 768mb` and
`maxmemory-policy noeviction`: SpliceCache removes entries itself, and the
store must never evict behind its back. Keep `maxmemory` below the memory the
store server is given (`STORE_MEMORY` in the Compose `.env`, default `1g`),
leaving room for the rewrite of the append-only file.

When the store server reaches `maxmemory` it refuses writes. Observed with a
deliberately tiny `maxmemory`:

- results that are already stored are still read and reused;
- a request that has to compute something fails with 503 `STORE_UNAVAILABLE`
  ("could not coordinate the computation"), because taking ownership of a
  computation is a write;
- the server reports the dependency `store_writes` as degraded, with the
  store's error text: `info` shows `status degraded`, `stats` shows
  `degraded: store_writes (...)`, `/readyz` lists it, and
  `splicecache_degraded` is 1. `splicecache_store_errors_total{op="lease"}`
  rises, and `splicecache-cli doctor` reports `FAIL store write and read`;
- readiness stays true, because stored results can still be served.

Size the store so that the sum of the namespace budgets you expect to fill
fits below `maxmemory`, and alert on `splicecache_degraded` and on store
errors (the rules in [deploy/observability](../../deploy/observability/README.md)
do).

With a store cluster, `maxmemory` applies to each node, and a namespace lives
on the node that owns its slot. Budget per node, not for the cluster as a
whole.

## The RESP listener under load

- A client that sends commands without reading the replies is not read from
  while about 1 MiB of replies waits for it. It still receives every reply;
  it just cannot make the server buffer without bound.
- Idle connections are closed after `resources.idle_timeout_s`.
- Connections beyond `resources.max_connections` are closed at once.

## Container, service and pod limits

| Platform | Where | Shipped values |
|---|---|---|
| Compose | `.env`: `SPLICECACHE_CPUS`, `SPLICECACHE_MEMORY`, `STORE_CPUS`, `STORE_MEMORY`; `maxmemory` in `store.conf` | 2 CPUs, 1g; store server 1 CPU, 1g, 768mb |
| systemd | drop-in for `MemoryMax`, `MemoryHigh`, `CPUQuota`, `TasksMax`, `LimitNOFILE` | 2G, 1536M, 200%, 4096, 65536 |
| launchd | `NumberOfFiles` in the plist; memory in the configuration | 8192 open files |
| Windows scripts | `-MaxMemoryMB` of `Start-SpliceCache.ps1` | none |
| Kubernetes | `resources` of the chart values or of the Deployment | limits: 2 CPUs, 1Gi |

Keep the open-file limit above `resources.max_connections`. The launchd
default (8192) is below the default of 10000; lower one or raise the other.

## Checking limits at run time

```sh
splicecache-cli info --json      # .limits for every caller; .resources for operators
splicecache-cli stats            # per-namespace usage; in flight and queued for operators
splicecache-cli slowlog          # recent slow requests, without question text
```

Metrics worth watching: `splicecache_queued`, `splicecache_in_flight`,
`splicecache_publish_refused_total`, `splicecache_store_errors_total`,
`splicecache_entries_removed_total` (a rising `cause="evicted_on_write"`
means a namespace is working at its budget), `splicecache_cache_bytes`
(in-process store) and `splicecache_local_tier_bytes` (store server).

## Tests behind this page

| Limit | Test |
|---|---|
| Computation queue per server | `TestServerQueueLimit` |
| Tenant concurrency on one server, and shared across servers | `TestTenantConcurrencyOnOneServer`, `TestTenantLimitsAreSharedAcrossServers` |
| Tracked namespaces | `TestNamespaceLimit` |
| Byte and entry budgets of a namespace | `TestT14CapacityLimits`, `TestRemoteStoreMakesRoomWithinItsBudget` |
| A slow owner does not fail others | `TestSlowOwnerDoesNotFailOthers` |
| RESP back-pressure, idle timeout, connection limit | `TestRESPBackPressure`, `TestRESPIdleTimeoutAndConnectionLimit` |
| Memory limit detection and `auto` | `TestContainerMemoryDetection`, `TestApplyResources` |
| `strict` and `bounded` read consistency | `TestReadConsistency` |

The tests named `…AcrossServers`, `TestRemoteStore…`, `TestSlowOwner…` and
`TestReadConsistency` need a real store server
(`SPLICECACHE_TEST_STORE_SERVER`); without it they report `NOT RUN`.
