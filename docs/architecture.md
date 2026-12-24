# SpliceCache architecture

This document describes SpliceCache 0.1.0 as it is implemented. Every
statement can be checked against the code; file and test names are given
where a reader would want to look. What has been measured or verified, and
what has not, is taken from [`evidence/acceptance.md`](evidence/acceptance.md)
and `bench/results/`. The reasoning behind individual choices is in
[`decisions/`](decisions/README.md). The interfaces are specified in
[`../api/openapi.yaml`](../api/openapi.yaml) and
[`../api/README.md`](../api/README.md).

## 1. What the system does

A caller sends a question. SpliceCache turns it into a **plan**: a small
directed acyclic graph whose leaves are independent computations (the price of
one service under fixed conditions, the evidence one document holds on a
topic, one model answer) and whose inner nodes combine them (sum, difference,
ranking, comparison). Each cacheable result is stored on its own, under a key
derived from what the computation means. A later question that needs some of
the same computations reuses those results and computes only the rest; the
combination is produced again for every request.

Three questions from the acceptance scenario show the effect
(`TestT03PartialReuseAcrossRequests`):

| Question | Results needed | Computed | Reused |
|---|---|---|---|
| A: Alpha and Beta in Seoul, one each, 100 hours each, each price and the total | Alpha, Beta | 2 | 0 |
| B: Gamma against Alpha in Seoul, one each, 100 hours, which costs more | Gamma, Alpha | 1 | 1 |
| C: Beta and Gamma in Seoul, one each, 100 hours each, total | Beta, Gamma | 0 | 2 |

Alpha, Beta and Gamma are the fictional services of the built-in
demonstration catalog.

The server runs in one of three modes (`mode` in the configuration). The table
shows the defaults of each mode:

| Mode | Store | Embeddings | Model engine | Authentication |
|---|---|---|---|---|
| `demo` (default) | in-process memory | built-in lexical embedder | none | optional; anonymous reader allowed |
| `standard` | remote store | embedding service over HTTP | optional | required |
| `full` | remote store | embedding service over HTTP | required, with prefix reuse verified on the live engine before the server reports ready | required |

The **remote store** is an external key-value server that speaks RESP2 and
supports server-side scripts, sorted sets and an append-only file. The
operator chooses and runs it; SpliceCache connects to it as a client.

## 2. Components

```mermaid
flowchart LR
  subgraph clients [Callers]
    H["HTTP client, splicecache-cli"]
    R["RESP2 client, splicecache-cli raw"]
  end
  subgraph proc [splicecache-server process]
    API["api: HTTP listeners, RESP listener, authentication"]
    CORE["core: Service.Ask, run.execute, admin operations"]
    PLAN["planner: rules, model-plan validation"]
    GRAPH["graph: operation registry, plan normalization"]
    CACHE["cache: keys, flights, local tier"]
    SEM["semantic: embedder, candidate index"]
    VER["verify: condition signature"]
    COMP["compose: aggregates, rendering"]
    ENG["engine: engine contract, probe"]
    STORE["store: Store interface"]
    OPS["ops: metrics, windows, slow log, audit, log"]
  end
  RS[(Remote store)]
  EMB[Embedding service]
  LLM[Model engine]
  H --> API
  R --> API
  API --> CORE
  CORE --> PLAN --> GRAPH
  CORE --> CACHE
  CORE --> SEM --> VER
  CORE --> COMP
  CORE --> ENG --> LLM
  CORE --> STORE
  CORE --> OPS
  SEM -.-> EMB
  STORE -.-> RS
```

Dashed arrows are optional connections: in demo mode the store is in-process
and the embedder is built in. A drawn overview is in
[`images/architecture.svg`](images/architecture.svg).

### Packages

| Package | Responsibility |
|---|---|
| `cmd/splicecache-server` | Process entry point: loads configuration, builds the store, embedder, engine and `core.Service`, starts the listeners, readiness loop, housekeeping, signal handling. Sub-commands `init`, `check`, `token`, `version`. |
| `cmd/splicecache-cli` | Command-line client of the HTTP API and the diagnostics listener; `raw` sends one command to the RESP2 listener. |
| `internal/api` | The two HTTP listeners (`http.go`), the RESP2 listener (`respsrv.go`, `evloop_linux.go`, `evloop_other.go`), the credential table (`auth.go`), listener lifecycle and shutdown (`server.go`). |
| `internal/core` | The single executor behind every interface: request validation and flow (`ask.go`), leaf executors and result validation (`leaf.go`), model-written plans and synthesis (`model.go`), the per-thread fast path (`local.go`), scopes, plan memo, traces (`core.go`), invalidation, sources, index rebuild, statistics, info, doctor, housekeeping (`admin.go`). |
| `internal/planner` | Turns a question into a plan with built-in rules for Korean and English (`scan.go`, `parse.go`), or validates a plan written by a model against the question (`modelplan.go`). Returns a clarification instead of a plan when a condition is missing. |
| `internal/graph` | The closed registry of operations, the plan and value types, and plan normalization: registry and limit checks, argument coercion, cycle detection, merging of identical nodes, dependency ordering. |
| `internal/cache` | Scope id and entry key derivation, suppression of duplicate computations inside one process (`Flights`), and the bounded local tier in front of a shared store (`Tier`). |
| `internal/canon` | The canonical encoding every key is hashed from, text folding, SHA-256 and HMAC helpers. |
| `internal/store` | The persistence contract (`store.go`), including leases and the shared tenant limits, and its two implementations: in-process (`memory.go`) and the remote store (`remote.go`, with its own pooled RESP2 client in `remoteconn.go`, which works against one store server or a store cluster). |
| `internal/storetest` | Test helper that starts real store servers, including a three-node cluster, for the tests that need them. |
| `internal/semantic` | Embedders (built-in lexical, HTTP service) and the in-process candidate index, partitioned by scope and exact-match binding. |
| `internal/verify` | The condition signature of a text, the comparison that decides whether a similar candidate may be reused, and the declared synonyms texts are rewritten with. |
| `internal/compose` | Aggregate functions (sum, each, ranking, difference, discount, evidence comparison) and rendering of the answer as text, table or data. |
| `internal/engine` | The contract with a model engine, an adapter for engines that speak the chat-completions wire format, the isolation salt, and the prefix-reuse probe. |
| `internal/source` | Versioned sources (price rows, documents), the catalog file format and the built-in demonstration catalog. |
| `internal/config` | Layered configuration (options, environment variables, file, defaults), validation, reloadable keys, secret files, the semantic policy file. Of the environment only `SPLICECACHE_MODE`, `SPLICECACHE_VERSION` and names containing a double underscore (`SPLICECACHE_SERVER__PORT`) are read as settings; other variables with the prefix are ignored (`TestForeignVariablesAreIgnored`). |
| `internal/ops` | Metrics registry with plain-text exposition output, windowed statistics, slow log, audit trail, process log (`ops.go`); process resource limits and container memory detection (`resources.go`). |
| `internal/resp` | RESP2 codec, used by the RESP listener, by the client of the remote store and by `splicecache-cli raw`. |
| `internal/yamlite` | Parser for the YAML subset used by configuration and catalog files. |
| `internal/local` | The per-user runtime file through which a demo server and the CLI of the same user find each other. |
| `internal/scaffold` | `splicecache-server init`, `check` and `token`: generating a deployment directory, validating it, issuing credentials. |
| `internal/version` | Release version and the contract versions (API, configuration, data schema, plan, policy, index). |
| `bench/loadgen` | Load generator over HTTP, used for `bench/results/mixed-load.md`. |
| `bench/respbench` | Measures how fast a running server answers a repeated question over its RESP2 listener. |

### Operations

A plan may only use operations registered in `internal/graph/graph.go`. The
executor, permissions and source revisions are decided by the server, never by
the plan.

| Operation | Kind | Cacheable | Found by similarity | Bound to model and prompt | Result |
|---|---|---|---|---|---|
| `service_cost` | leaf | yes | no | no | money |
| `doc_evidence` | leaf | yes | yes | only when an engine is configured | evidence (verbatim quotes) |
| `llm_answer` | leaf | yes | yes | yes | text |
| `sum`, `subtract`, `threshold_discount` | aggregate | no | - | - | money |
| `each`, `each_and_total`, `rank` | aggregate | no | - | - | list |
| `higher_and_delta`, `evidence_compare` | aggregate | no | - | - | comparison |
| `synthesize` | aggregate | yes | no | yes | text |

Aggregates over stored results are pure functions and are evaluated for every
request. `synthesize`, which a model writes, is the one aggregate that is
stored; its key contains the content digests of what it was built from.

## 3. Request flow

All interfaces call `Service.Ask` (`internal/core/ask.go`). `run.do` validates
and plans; `run.execute` runs one attempt against one consistent view of the
sources.

```mermaid
flowchart TD
  A["Validate request, resolve scope, rate limit, set deadline"] --> B{Plan}
  B -- "clarification needed" --> X1["422 NEEDS_CLARIFICATION"]
  B -- plan --> C["Read view: generation and source revisions"]
  C -- "store down and plan reads sources" --> X2["503 STORE_UNAVAILABLE"]
  C --> D["Derive leaf keys from plan and revisions"]
  D --> E{"Assembled answer of an identical request kept, and every entry behind it still the same valid entry?"}
  E -- yes --> Z["Return the kept answer"]
  E -- no --> F["Batched exact lookup of all leaf keys"]
  F --> G["Similar candidates for missed leaves, condition check"]
  G --> H{"Anything still missing?"}
  H -- "yes, cache=only" --> X3["409 CACHE_INCOMPLETE"]
  H -- yes --> I["Compute missing leaves: bounded parallelism, one computation per key, conditional publish"]
  J["Evaluate aggregates in dependency order"]
  H -- no --> J
  I --> J
  J --> K{"Something computed or joined: are generation and revisions unchanged?"}
  K -- changed --> L{"Attempts left?"}
  L -- yes --> C
  L -- no --> X4["409 VERSION_CONFLICT"]
  K -- "unchanged or nothing computed" --> M["Check credential and deadline, render, record"]
  M --> Z2["Return answer"]
```

### 3.1 Before execution (`run.do`, `run.plan`)

1. **Validation.** A draining server refuses (`SHUTTING_DOWN`). The query must
   be non-empty and at most `limits.max_query_bytes`. `cache` must be one of
   `normal`, `bypass`, `refresh`, `only`; `bypass` and `refresh` need the
   operator role. `response_format`, `namespace`, `conversation_id`,
   `context_ref` and `ttl_s` are checked.
2. **Scope.** The namespace must be granted to the credential. The scope id is
   derived (section 5) and the per-process scope state is found or created
   (bounded by `resources.max_namespaces`).
3. **Rate limit.** If `limits.tenant_rate_per_s` is set, a token bucket of the
   scope decides (`RATE_LIMITED`). The bucket is kept in the store and shared
   by every server, or in the process, depending on `limits.enforcement`
   (section 12).
4. **Deadline.** `server.request_timeout_ms`, shortened by `deadline_ms`.
5. **Plan.** A question without `conversation_id` and `context_ref` is looked
   up in the scope's plan memo by its exact text; a hit costs no planning.
   Otherwise the built-in rules parse it. If no rule applies and an engine is
   configured, a short question is answered in one step and a longer compound
   one is sent to the engine for a plan, which is validated against the
   question and discarded if it invents or drops a condition
   (`planner.ValidateModelPlan`). If a condition is missing, the request ends
   with one clarifying question and nothing is computed or stored.
   The plan memo holds at most `limits.plan_memo_entries` plans per scope and
   is emptied when full.

### 3.2 One attempt (`run.execute`)

1. **View.** `rowsFor` reads the namespace **generation** and the current
   revision of every source the plan reads, in one store round trip
   (`Store.View`). A source the store has no revision for is taken from the
   catalog at revision 1. With `storage.read_consistency: bounded`, a view
   confirmed less than `storage.bounded_staleness_ms` ago may be used instead
   (normal cache mode only). If the store cannot be read: a plan that reads
   sources is refused; a plan that reads none is computed around the cache.
2. **Leaf keys.** The key of every cacheable leaf is derived from the plan and
   the revisions just read (section 5). Keys of a memoized plan are kept per
   set of source revisions and content digests, model revision and generation
   fingerprint, so they are derived
   once per change, not once per request. If an engine is configured but the
   model build cannot be identified (its model listing cannot be read and no
   earlier answer is known), model-bound nodes get no key: they are not
   eligible, not looked up and not stored, the response carries a note saying
   so, and `cache: only` fails with `CACHE_INCOMPLETE`.
3. **Assembled-answer shortcut.** If an identical earlier request left its
   assembled answer (section 9), each entry behind it is looked up again. If
   every lookup returns the very same entry object and its generation is the
   current one, the kept answer is returned.
4. **Batched exact lookup.** All leaf keys go to the store in one call (the
   local tier first, when there is one). A returned entry of another
   generation is not used (`generation_changed`).
5. **Similar candidates** (normal cache mode, `semantic.enabled`). For leaves
   that missed and whose operation is eligible (`doc_evidence`,
   `llm_answer`), the texts are first rewritten with the declared synonyms,
   if any, then embedded in one call,
   and the candidate index is searched inside the partition of the scope and
   exact-match binding. A candidate is reused only if it passes four stages,
   listed on the node as `checks`: **similarity** (at or above
   `semantic.min_similarity`), **conditions** (its condition signature equals
   the request's, `semantic.require_condition_check`, on by default),
   **context** (the stored entry, still existing and of the current
   generation, records the same operation, schema, arguments, source
   revisions and content digests, model build, generation fingerprint and
   context document as the request; an index item failing this is removed
   from the index) and **content** (the value still has its published digest
   and passes the operation's result checks against the rows read for this
   request). Otherwise the reason is recorded on the node. See
   [decision 0003](decisions/0003-same-computation-vs-similar-wording.md) and
   [decision 0015](decisions/0015-detected-changes-and-staged-reuse-checks.md).
6. **Sampled re-verification** (only for requests selected by
   `observability.verify_sample_rate`, section 13): the deterministic results
   reused in steps 4 and 5 are computed again and compared.
7. **Computation.** If anything is still missing: `cache: only` fails here.
   Otherwise the request passes the concurrency gate (per tenant and per
   server) and computes the missing leaves, at most `planner.max_parallel` at
   a time. For each leaf (`computeLeaf`):
   - a computation of the same scope and key already running in this process
     is joined instead of repeated. If the request leading it is cancelled or
     runs out of time, a joiner whose own deadline still holds computes the
     result itself; any other failure of the leader is reported to each
     joiner as its own error. With the in-process store the key is looked up
     once more before computing, in case a concurrent request just stored it
     (`just_stored`);
   - with a shared store, ownership of the computation is taken with a lease
     and renewed every third of the lease time while the computation runs,
     for at most `server.request_timeout_ms`. If another server holds it,
     this one waits, re-reading the key, and joins the published result
     (`other_server`) or takes over when the lease has expired. If neither
     happens within `limits.wait_for_leader_ms`, it computes the result
     itself and answers without storing it (`owner_slow`, `stored: false`),
     so the owner's result is the only one written;
   - the leaf runs (retried up to `limits.leaf_retries` times for retryable
     errors) and its result is validated: type, non-negative amount, currency,
     quotes present verbatim in the document revision that was read. A result
     that fails validation is an error; it is neither returned nor stored;
   - a cancelled request publishes nothing; an entry larger than
     `storage.max_entry_bytes` is returned but not stored;
   - the entry is **published conditionally**: the store writes it only if the
     generation, every source revision and the lease are still the ones the
     computation started from, and the namespace budget allows it. A refusal
     because the generation or a source moved marks the attempt stale.
8. **Assembly.** Aggregates are evaluated in dependency order from the leaf
   values. A `synthesize` node is looked up by a key over the content digests
   of its inputs, generated by the engine if missing, and published on
   condition that those inputs still exist unchanged.
9. **Final re-check.** If the attempt computed or joined anything, the
   generation and source revisions are read again from the store (never from
   a bounded view). Any difference marks the attempt stale.

A stale attempt is thrown away and `execute` runs again on the new view, up to
`planner.max_replans` times (default 1); `work.replans` counts it. After that
the request fails with `VERSION_CONFLICT`. Results stored under keys of the
old revisions cannot be found by the new attempt, because the keys differ.

### 3.3 After execution

Before the answer is released the credential is asked again whether it is
still valid (`CREDENTIAL_REVOKED`) and the deadline is checked. `respond`
renders the answer, optionally keeps the assembled answer, and saves the
conversation state. `finish` records statistics, the request record and, for
slow requests, a slow-log entry.

## 4. Sources, revisions and generations

A **source** is a versioned input: a price row `price/<region>/<service>` or a
document `doc/<id>` (`internal/source`). Revision 1 of every source comes from
the catalog file; later revisions live in the store, per scope. Each row has
its own revision, so a change invalidates only what read that row
(`TestT07CoupledDiscountAndRowLevelInvalidation`).

A **generation** (called epoch in the code) is a counter per scope. Entries
record the generation they were written in and are ignored under any other.
Incrementing it invalidates the whole namespace in one step.

| Action | Route | Effect |
|---|---|---|
| Write a source | `PUT /admin/v1/sources/{id}` | New revision. Keys derived from older revisions no longer match. Entries computed from the source, and entries built on those, are deleted. Content equal to the row in force (compared after decoding) is not a change: the revision and every entry are kept, and the answer says `"unchanged": true`. |
| Edit the catalog file | (watched every `catalog.watch_interval_s`) | The file is put in force without a restart. Every row has a content digest that is part of every key, so entries computed from an edited row stop being found at once, although its revision stays 1. In namespaces where the catalog row was in force, entries computed from the old content are deleted. Changed names or aliases drop memoized plans. A file that cannot be parsed is not used; the `catalog` dependency is reported degraded until a good file returns. |
| Invalidate one source | preview, then apply | The source gets a new revision with unchanged data; affected entries are deleted. Applied only if generation and revision are those of the preview. |
| Invalidate the namespace | preview with `*`, then apply | Generation incremented first, then older entries deleted in batches. The applying server drops its local tier and candidate index of the scope; other servers stop using their copies because the generation no longer matches. |

See [decision 0004](decisions/0004-row-level-source-revisions.md).

## 5. Key derivation

All keys are SHA-256 digests (or HMAC-SHA-256, for the scope) of a canonical
encoding (`internal/canon`): every value carries a one-byte type tag, variable
sizes carry a length prefix, map keys are sorted, lists keep their order,
whole-number floats encode as integers.

```mermaid
flowchart LR
  subgraph scope [Scope id]
    S1[server secret] --> SH["HMAC-SHA-256, first 40 hex chars"]
    S2["tenant, access group, auth.policy_epoch, namespace"] --> SH
  end
  subgraph key [Entry key]
    K1[scope id] --> KH["SHA-256, 64 hex chars"]
    K2["operation name and version, data schema version"] --> KH
    K3["normalized arguments"] --> KH
    K4["context document id, for llm_answer with context_ref"] --> KH
    K5["source ids with the revisions and content digests read"] --> KH
    K6["content digests of dependencies, for synthesize"] --> KH
    K7["model revision and generation fingerprint, for model-bound operations"] --> KH
  end
  SH --> K1
```

- **Scope id** - `cache.ScopeID`. Tenant and access group come from the
  credential record. Without the server secret a scope id can be neither
  computed nor guessed. Raising `auth.policy_epoch` moves every scope to a new
  id, cutting it off from everything stored before.
- **Entry key** - `cache.EntryKey`. Arguments are the normalized conditions,
  for example `{service: alpha, region: seoul, count: 1, minutes: 6000}`.
- **Not in a key**: the wording of the question, the request id, the caller's
  id or role, the position of the node in its plan, the label, the language,
  the response format, the time.

Normalization happens before keys exist: text is folded (`canon.Fold`),
aliases resolve to catalog ids, durations become minutes, plan arguments are
coerced to their registered types, identical nodes of one plan are merged. See
[decision 0002](decisions/0002-keys-from-meaning-not-wording.md).

The candidate index uses a second identity, the **binding**
(`bindingOf` in `ask.go`): a hash over operation name and version, the
arguments other than the free text, source ids and revisions, model and prompt
revision, context document, index layout version, and the identity of the
vector space: the embedding model together with a digest of the declared
synonyms (`embedIdentity`). A partition is named by scope id and binding, so
a search cannot see anything that differs in any of these; changing the
declared synonyms starts new partitions.

## 6. Data model

One stored result is a `store.Entry`. Entries are immutable once published.

| Field (JSON name in the store) | Meaning |
|---|---|
| `key` | Entry key (section 5). |
| `ns` | Namespace name, for display. |
| `op`, `op_version` | Operation and its version. |
| `schema`, `policy` | Data schema and verification policy versions the entry was written under. |
| `label`, `args` | Display label and normalized arguments. |
| `text` | The free text a similar question is compared with (topic or question); empty for operations not found by similarity. |
| `context` | The context document a model answer was asked with (`context_ref`), so that a rebuilt candidate index places the entry in the partition the live path uses. |
| `value` | The structured result (`graph.Value`: kind, label, amount, currency, text, quotes, fields, items). |
| `digest` | Content digest of the value. |
| `sources` | Source ids with the revisions and content digests the result was computed from. |
| `deps` | For results built from other results: their keys and content digests. |
| `created_ms`, `expires_ms` | Creation time and absolute expiry. Reading an entry never extends it. |
| `epoch` | Generation of the namespace at publication. |
| `cost_ns`, `size` | Time the computation took and stored size; inputs to eviction. |
| `state` | `ready`. Only ready, unexpired entries are returned by the store. |
| `model`, `prompt` | Model revision and generation fingerprint (`<prompt_revision>+<digest>` over prompts, request layouts, `max_tokens` and engine settings), for model-bound results. |
| `emb`, `emb_model`, `index_version` | Embedding vector of `text`, the model that produced it and the index layout version, when the entry was embedded. |

Lifetime: the shortest of `storage.default_ttl_s`, a per-operation limit (none
is set in this version) and the request's `ttl_s`. A result built from other
results never outlives any of them.

Besides entries the store keeps, per scope: source rows, the generation,
leases of computations in progress, and short-lived blobs (conversation state
`conv`, request records `trace`, invalidation plans `invalidation`).

## 7. Stores

`store.Store` is the contract; `TestStoreContract` runs the same assertions
against both implementations.

**In-process store** (`memory.go`). Maps guarded by a lock per scope, plus a
lock-free mirror of the generation and source rows for the fast path. Removing
an entry marks the object as retired, so anything still holding a pointer can
see it. When a namespace or the process-wide budget (`resources.cache_memory`)
is full, publishing first evicts expired entries and then the least valuable
ones of the namespace, where value is expected reuses before expiry times
computation cost per stored byte (`store.Value`). Nothing survives a restart.

**Remote store** (`remote.go`, `storage.backend: remote`). An external
key-value server that speaks RESP2 and supports server-side scripts, sorted
sets and an append-only file. The address is given as a `resp://` or
`resps://` (TLS) URL in `storage.url_file`. Results are shared by all
SpliceCache processes that use the same store server, prefix and scope
secret, and survive restarts according to the persistence settings of that
server.

The client (`remoteconn.go`) works against a single store server and against
a store cluster that partitions keys into 16,384 slots. On first use it asks
the configured server for its slot table; a server that is not part of a
cluster answers with an error and is then used as the only node. In a
cluster every command is sent to the node that owns the slot of its routing
key (CRC16 of the hash tag, modulo 16,384), with one connection pool per
node. A redirection to a new owner updates that slot and refreshes the table
in the background; a temporary redirection during a slot migration is
followed for that command only; a cluster that asks to try again is retried
after a short pause, at most five hops per operation. A cluster has one
database only, so the URL must not name another.

### Remote store key layout

Every key of a scope contains the scope id as a hash tag, so all keys of one
scope are placed together. `<p>` is `storage.prefix` (default `sc:v1`),
`<s>` the scope id.

| Key | Type | Content |
|---|---|---|
| `<p>:{<s>}:entry:<key>` | string | The entry as JSON, with an absolute expiry (`PXAT`). |
| `<p>:{<s>}:source:<id>` | hash | `rev`, `data`: current revision and payload of a source. |
| `<p>:{<s>}:epoch` | string | Generation; absent means 1. |
| `<p>:{<s>}:rev:<source id>` | set | Keys of entries computed from the source. |
| `<p>:{<s>}:parent:<key>` | set | Keys of entries built from the entry. |
| `<p>:{<s>}:lease:<key>` | string | `<owner>:<token>` of a computation in progress, expiring after `storage.lease_ttl_ms`. |
| `<p>:{<s>}:leaseseq` | string | Counter the fencing tokens are taken from. |
| `<p>:{<s>}:exp` | sorted set | Entry keys by expiry time. |
| `<p>:{<s>}:val` | sorted set | Entry keys by eviction priority (computation cost per stored byte). |
| `<p>:{<s>}:size` | hash | Stored size per entry key. |
| `<p>:{<s>}:refs` | hash | Per entry key, the source ids and dependency keys it is registered under. |
| `<p>:{<s>}:usage` | hash | `bytes`, `entries` of the scope. |
| `<p>:{<s>}:conv:<id>`, `...:trace:<id>`, `...:invalidation:<id>` | string | Blobs with a time limit. |
| `<p>:scopes` | set | Scope ids that have been used (not hash-tagged). |
| `<p>:{tenant:<digest>}:admit` | sorted set | Shared concurrency allowance of a tenant: one member per computing request, scored by the time its slot lapses. `<digest>` is a keyed hash of the tenant name. |
| `<p>:{scope:<s>}:rate` | hash | Shared token bucket of a scope: `tokens`, `at`. |

### What each atomic script guarantees

The scripts are executed by digest (the source is sent only when the store
server does not know it). Each is one atomic step inside the store server.
Each declares exactly one key - the scope's key prefix, or the limit key -
and touches only keys that share its hash tag, which is what lets a cluster
route it to one node.

| Script | Guarantee |
|---|---|
| publish | The entry is written only if, at that instant, the generation equals the one the computation read, every source is at the revision it read, the lease is still held with the same token (when a lease was taken), every dependency exists with the recorded digest, and the byte and entry budgets have room. It returns the first violated condition (`epoch_changed`, `source_changed`, `lease_lost`, `dependency_gone`) and writes nothing. When the namespace is at its budget it makes room by removing the least valuable entries, at most 32 for the byte budget and at most 4 for the entry budget, but only after checking that this would be enough; if it would not, it removes nothing and returns `capacity`. On success the entry, its expiry, its size, its references and the usage counters change together, and the expiry is lowered to the earliest expiry of its dependencies. |
| remove | An entry disappears together with every reference to it and its share of the usage counters. It works for entries the store server has already expired, because the references are kept beside the entry. |
| sweep | At most 200 expired entries per call are cleaned up, then, if the scope is over its byte budget, at most 200 entries with the lowest priority are evicted. The caller repeats it at most 50 times per scope and pass. |
| set source | The revision only moves forward: one above the higher of the stored revision and the catalog's. |
| bump generation | The generation is incremented and returned. |
| acquire lease | Ownership is granted when no other owner holds an unexpired lease; every grant gets a larger token than any before it. |
| renew lease | The expiry of a lease is extended only for the owner and token that hold it; the token does not change. |
| release lease | A lease is deleted only by the owner and token that hold it. |
| admit | A request gets one of the tenant's `limits.tenant_concurrent` slots only if, after holders whose time has lapsed are dropped, fewer than the limit remain. A holder that never gives its slot back loses it at its request deadline. |
| take | One token is removed from the scope's bucket, refilled at `limits.tenant_rate_per_s` up to the burst; an empty bucket refuses. |

No operation walks the key space of the store server: cleanup pages through
the scope's own sorted sets and sets. See
[decision 0008](decisions/0008-remote-store-layout-and-atomic-publish.md).

### Local tier and read consistency

With a shared store each process keeps a bounded in-process copy of entries it
has read or written (`cache.Tier`, `storage.local_tier_bytes`). Copies are
safe by construction: entries are immutable, their keys name every revision
they depend on, and the generation is compared on every use.

`storage.read_consistency` decides how the view is read:

| Value | View of generation and revisions | Cost | Staleness |
|---|---|---|---|
| `strict` (default) | read from the store on every request | at least one store round trip per request | none |
| `bounded` | a view confirmed within `storage.bounded_staleness_ms` (default 100) may be reused | repeated questions can be answered without the store | a change made through another server can go unnoticed for up to that long |

Publishing and the final re-check always use the store. See
[decision 0009](decisions/0009-local-tier-and-read-consistency.md).

## 8. Scopes and roles

- **Credential** - a line of the credentials file: id, role, tenant, access
  group, namespaces, and the SHA-256 digest of the token. The file is watched
  and re-read when it changes; a removed or changed credential stops being
  valid, including for requests in flight (checked again right before the
  answer is released).
- **Scope** - (tenant, access group, policy epoch, namespace), reduced to an
  id by a keyed hash. Entries, sources, generation, leases, conversation
  state, request records, invalidation plans, candidate-index partitions,
  statistics and slow-log entries are all held per scope
  (`TestT11Isolation`).
- **Roles** - `reader` < `operator` < `admin`. The role decides which routes
  and cache modes are allowed; it is not part of any key, so callers of
  different roles in the same scope share results. The route table is in
  `api/openapi.yaml`.
- **Engine-side isolation** - with `inference.isolate_by_scope` (default on),
  each model call carries a salt derived from the server secret, the scope id,
  the model revision and the generation fingerprint, so that an engine that honours
  it does not reuse prompt prefixes across scopes.

## 9. Kinds of reuse and how each is reported

| Kind | What is reused | Where it shows |
|---|---|---|
| Stored result reuse | A published entry, found by exact key or as a similar candidate that passed the condition check | Node `action: reuse` with `reason: exact` or `semantic`; `cache.reused`; `splicecache_nodes_total{action="reuse_exact"}` / `{action="reuse_semantic"}` |
| Joining a computation in progress | The result of a computation of the same key that another request of this process, or another server, is running | Node `action: join` with `reason: in_flight`, `just_stored` or `other_server`; `cache.joined`; `splicecache_nodes_total{action="join"}`; a `progress` event when streaming |
| Engine-side prefix reuse | Prompt-prefix computation inside the model engine, as reported by the engine | `model_cache.status` and `model_cache.cached_tokens`; `splicecache_model_cached_tokens_total`; `inference.prefix_reuse` in `/v1/info` |
| Assembled answer reuse | The combined and rendered answer of an identical earlier request | `cache.response_reused: true`; `work` is all zero |

`cache.status` summarises the first kind only: `full` when every eligible
result was reused, `partial` when some were, `miss` when none was, `bypass`
when nothing was eligible, the mode was `bypass` or the store was down. A
result obtained by joining is neither reused nor computed by the request.

`model_cache.status` never reports a guess: `unknown` means the engine
returned no reused-token figure, and `cached_tokens` is then null, not zero.

### Assembled answer reuse

When a request in normal mode was answered entirely from stored results
(`cache.status: full`), its plan is memoized, none of its aggregates is itself
cacheable, and it used no conversation, no explicit response format and
produced no notes, the executor keeps the assembled answer on the plan
(`hitMemo` in `core.go`): the answer text, the data, the node reports, the
exact entry objects it was built from, and the encoded JSON body.

The next identical request still reads the view and derives or re-uses the
keys, then looks each entry up again (step 3 of section 3.2). Only if every
lookup returns the same entry object, of the current generation, is the kept
answer returned; arithmetic, rendering and JSON encoding are skipped. Any
difference falls through to the normal path. `storage.response_cache: false`
turns this off. With a shared store the shortcut depends on the local tier,
because only the tier returns the same object twice.
See [decision 0010](decisions/0010-assembled-answer-reuse-and-fast-path.md)
and `TestAssembledAnswerIsReusedOnlyWhileItsEntriesStand`.

## 10. The per-thread fast path

`Local.AppendAnswer` (`internal/core/local.go`) answers a plain question (no
options) without entering `Service.Ask`, when memory alone can answer it. It
is used by the I/O threads of the RESP listener on Linux for
`SPLICE.ASK "question"` with exactly one argument. A `Local` belongs to one
thread: it remembers plans per thread, takes request ids in blocks of 256, and
gathers statistics that are applied to the shared counters once per batch.

It declines, changing nothing, and the caller falls back to `Service.Ask`,
unless all of the following hold:

1. The server is not draining; the query is non-empty and within
   `limits.max_query_bytes`; `storage.response_cache` is on; no tenant rate
   limit is configured (rate limiting is done by the full path); the request
   is not one of those left to the full path for sampled re-verification.
2. The credential's default namespace is allowed and its scope resolves.
3. A memoized plan exists for exactly this question text in this scope, with a
   kept assembled answer and kept keys, made under the configuration object
   currently in force.
4. If an engine is configured: the model revision is known, was confirmed less
   than 60 seconds ago, and it and the generation fingerprint are the ones the keys
   were derived from.

**Checked on every request:**

- the current **generation** of the scope;
- the current **revision of every source** the plan reads, compared with the
  revisions the kept keys were derived from. With the in-process store both
  are read lock-free from the store itself. With a shared store they are taken
  from the last confirmed view, and only if `storage.read_consistency` is
  `bounded` and that view is younger than `storage.bounded_staleness_ms`;
  with `strict` the fast path always declines;
- **each entry** behind the answer: not marked as removed (the in-process
  store marks an entry object when it removes it), not expired (absolute
  deadline against the clock), and of the current generation;
- that the **credential** is still valid.

**Skipped**, because it cannot have changed if the checks pass: deriving keys
that are a pure function of the unchanged plan and revisions; combining and
rendering an answer that is a pure function of the unchanged entries; encoding
it again. Also skipped as bookkeeping: arming a deadline (nothing here can
block), the in-flight gauge, the slow log, and building the request record,
which is produced lazily if somebody asks for the explanation.

The answer is byte-for-byte the kept body between a fresh request id and a
fresh `elapsed_ms`. `TestLocalFastPathMatchesFullPath` checks that the fast
path gives the same answer as the full path and declines after a source
change, an eviction, a namespace invalidation, an expiry, and for another
scope.

## 11. The RESP listener

`resp.event_loop: auto` (default) serves the RESP listener on Linux with a
small set of I/O threads (`internal/api/evloop_linux.go`); elsewhere, with
`off`, or with `resp.tls: true` (the I/O threads work on plain sockets only),
each connection has its own goroutine (`respsrv.go`). Commands, replies and
errors are identical.

```mermaid
flowchart LR
  AC[accept goroutine]
  subgraph T1 ["I/O thread: one OS thread, one epoll instance"]
    RD[read ready connections] --> PC[parse commands]
    PC -- "PING, AUTH, QUIT" --> WR[append reply]
    PC -- "SPLICE.ASK question, answerable from memory" --> FP[Local.AppendAnswer] --> WR
    WR --> FL[write]
  end
  AC -- "new connection to the least loaded active thread" --> RD
  PC -- "anything that may wait" --> G["goroutine: Service.Ask, Stats, Explain"]
  G -- "reply queued, thread woken through a pipe" --> WR
```

- **Threads.** `resp.io_threads`, or half the usable CPUs (1 to 16). Each is
  locked to an OS thread and owns an epoll instance, a wake-up pipe, its
  connections and one `core.Local`.
- **Connection distribution.** A new connection goes to the active thread with
  the fewest connections; a further thread is brought into use only when that
  one already has 12. A few connections are thus served by one thread that
  stays busy; many are spread over all.
- **On the thread.** Complete commands in the read buffer are handled in
  order. `PING`, `AUTH`, `QUIT` and errors are answered in place. A plain
  `SPLICE.ASK` is offered to the fast path. Replies to a pipelined batch leave
  in one write. Statistics gathered by the thread are flushed after each pass
  over the ready connections.
- **Hand-off.** Any `SPLICE.*` command the fast path declined runs on a
  goroutine. The connection is parked: the thread stops reading it, so replies
  stay in order, and other connections of the thread are not delayed. When the
  goroutine finishes it queues the reply and wakes the thread, which then
  processes the commands that arrived behind the slow one.
- **Back-pressure and cleanup.** A reply that cannot be written at once waits
  for writability. A client that sends commands without reading replies is
  not read from once 1 MiB of output is waiting for it (`maxPendingOut`), or
  while complete commands it already sent remain unprocessed; reading
  resumes when the output has drained, and every command still gets its
  reply (`TestRESPBackPressure`). Idle connections are closed after
  `resources.idle_timeout_s`. When a connection fails, the command running
  for it is cancelled. On shutdown idle connections are closed at once and commands
  in progress get the grace period.

See [decision 0011](decisions/0011-resp-listener-event-loop.md).

## 12. Limits and degraded behaviour

Resource limits are described in
[decision 0013](decisions/0013-resource-limits.md). Two of them are counted
per tenant and can be shared by all servers that use one store:
`limits.tenant_concurrent` (computations of a tenant running at once) and
`limits.tenant_rate_per_s` (requests per scope). `limits.enforcement`
decides where they are counted: `server` (each server on its own), `cluster`
(in the store) or `auto` (default: in the store with the remote store, per
server with the in-process store). The store keys are named with a keyed
digest of the tenant, not its name.

When a dependency fails the server keeps running and narrows what it answers:

| Failure | Behaviour | Visible as |
|---|---|---|
| Result store unreachable | A question whose plan reads versioned sources is refused with `503 STORE_UNAVAILABLE`, because the revision of a source cannot be confirmed. A question that reads none is computed without the cache and nothing is stored. Nothing unverified is served. | `degraded: ["store"]` in the response; `/readyz` 503; `status: degraded` in `/v1/info`; `splicecache_store_errors_total`; `TestStoreOutageIsDegradedNotWrong` |
| Embedding service unreachable or slow (`semantic.timeout_ms`) | Exact keys only; no similar candidates for this request. | `degraded: ["embedding"]`; `splicecache_engine_calls_total{kind="embedding",outcome="error"}` |
| Model engine unreachable | Results that are already stored are served. A node that needs the engine fails with `503 ENGINE_UNAVAILABLE` after its retries. Questions the built-in rules answer without a model are unaffected. | `splicecache_engine_calls_total{kind="generate",outcome="error"}`; `degraded` in `/v1/info` |
| Model build cannot be identified (the engine's model listing cannot be read and no earlier answer is known) | Results that depend on the model are neither reused nor stored until the build is known; the engine is still called for them. `cache: only` fails with `CACHE_INCOMPLETE`. | a note in the response; `TestUnidentifiedModelBuildIsNeverCached` |
| Results cannot be written to the store (lease or publish calls fail) while reads work | Answers are still returned; computed results are not stored. | `store_writes` in `degraded` of `/readyz` and `/v1/info`; `splicecache_store_errors_total{op="publish"}` / `{op="lease"}` |
| Another server owns a computation and stops (it no longer renews its lease) | Wait, and take over when the lease expires. | `TestT10OwnerFailureIsTakenOver` |
| Another server owns a computation and is slow | After `limits.wait_for_leader_ms` the waiting server computes the result itself and answers without storing it. An owner stops renewing after `server.request_timeout_ms`, so ownership cannot be held longer than a request may run. | node `reason: owner_slow`, `stored: false`; `splicecache_nodes_total{action="compute_unowned"}`; `TestSlowOwnerDoesNotFailOthers` |
| The store cannot count shared tenant limits | The server falls back to its own per-process counting for that request instead of refusing. | `splicecache_store_errors_total{op="limits"}` |
| Namespace budget full | The store makes room by evicting its least valuable entries; if that is not enough the result is returned but not stored (`stored: false`). | `splicecache_publish_refused_total{reason="capacity"}` |
| Server shutting down | New questions refused with `503 SHUTTING_DOWN`; work in progress finishes within the grace period. | `/readyz` 503 |

A dependency is marked degraded on the first failure and cleared on the next
success; both transitions are logged once.

## 13. Observability

| Facility | Content | Where |
|---|---|---|
| Metrics | Counters by small closed label sets, a latency histogram and gauges, in the plain-text exposition format (`text/plain; version=0.0.4`) | `GET /metrics` on the diagnostics listener |
| Statistics | Per namespace and, for operators, per server: requests, errors (every refused or failed request) and server errors (5xx), eligible / reused / computed / joined results, reuse rate, percentiles, for the last 15 minutes in 10-second steps and since start; stored bytes and entries; leaf executions | `GET /v1/stats`, `SPLICE.STATS` |
| Request records | Per request: interface, hash of the question, planner, status, cache and work counters, node reports with reuse and rejection reasons, stage timings | `GET /v1/requests/{id}/explain`, `SPLICE.EXPLAIN` |
| Slow log | Requests slower than `observability.slowlog_ms`, with the slowest stage | `GET /v1/slowlog` |
| Audit trail | `auth.failure`, `source.update`, `invalidation.apply`, `index.rebuild`, `config.reload`, `config.reload.rejected`, `shutdown`, as JSON lines | `observability.audit_file`, or standard error |
| Process log | Start-up summary, readiness, dependency degraded / recovered, errors; text or JSON (`observability.log_format`) | standard error |
| Doctor | Checks of configuration, secrets, store, embedding, engine and prefix reuse on the running server | `POST /admin/v1/doctor`, `splicecache-cli doctor` |

Metric names: `splicecache_requests_total{interface,status}`,
`splicecache_nodes_total{action}`, `splicecache_reuse_rejected_total{reason}`,
`splicecache_reuse_verified_total{kind,outcome}`,
`splicecache_store_errors_total{op}`,
`splicecache_publish_refused_total{reason}`,
`splicecache_engine_calls_total{kind,outcome}`,
`splicecache_entries_removed_total{cause}`,
`splicecache_auth_failures_total{interface}`,
`splicecache_model_cached_tokens_total`,
`splicecache_model_prompt_tokens_total`,
`splicecache_request_duration_seconds` (histogram), and the gauges
`splicecache_in_flight`, `splicecache_queued`, `splicecache_uptime_seconds`,
`splicecache_flights`, `splicecache_scopes`, `splicecache_index_vectors`,
`splicecache_degraded`, `splicecache_cache_bytes` (in-process store) or
`splicecache_local_tier_bytes` (shared store).

**Privacy of records.** Request records, the slow log, metrics and the audit
trail do not contain the question text. A record holds the first 16
hexadecimal characters of the SHA-256 of the folded question. The text is
added only with `observability.log_raw_queries: true`.

**Request records across servers.** Each process keeps the last
`limits.trace_buffer_size` records in memory. With a shared store they are
also written to the store for `observability.trace_ttl_s` seconds by a
background writer; this is best effort (a full queue drops records) and never
delays a request.

### Sampled re-verification of reused results

`observability.verify_sample_rate: N` (default 0, off; reloadable) is a
standing check that reuse returns what a fresh computation would return
(`verifyReused` in `ask.go`, `TestSampledVerificationCatchesAWrongStoredResult`).

- **Selection.** One server-wide counter is advanced once by every request
  that could be sampled, whether it is answered on the per-thread fast path
  or reaches `run.execute`; every N-th tick selects that request. A selected
  request does not take the assembled-answer shortcut.
- **What is compared.** After the exact lookup and the candidate search, each
  leaf the request reused - by exact key or as a similar candidate - whose
  operation is not bound to a model is computed again. The content digest of
  the new value is compared with the digest recorded on the entry and with
  the digest of the stored value itself.
- **Match.** `splicecache_reuse_verified_total{kind="exact"|"semantic",outcome="match"}`.
- **Mismatch.** `splicecache_reuse_verified_total{kind=...,outcome="mismatch"}`
  and `splicecache_reuse_rejected_total{reason="verification_mismatch"}` are
  incremented and an ERROR line is logged. The freshly computed value is used
  for the answer and the node is reported as `action: compute`,
  `reason: verification_mismatch`. For a result reused by exact key the
  stored entry is wrong for its own key and is deleted. For a result reused
  as a similar candidate the entry is kept: it is right for the question it
  was stored for, and only its reuse for this question is refused. The fresh
  value is not stored by this request.
- **The per-thread fast path cooperates** through the same counter: it
  advances it for each request it sees, and when the tick it takes is a
  selected one it declines the request and records that a sample is owed.
  The request then goes through `run.execute`, which pays the owed sample
  before counting anything else, so that very request is verified. The rate
  is one in N over both paths (`TestSamplingRateHoldsAcrossBothPaths`).

Not covered by the sample: model-bound results (a model call is not
reproducible bit for bit) and stored `synthesize` results.

## 14. Versions

`internal/version/version.go` is the one place version numbers are declared.
The release version (0.1.0) changes with every release. The contract versions
change only when their contract does: HTTP API `v1`, configuration schema 1,
data schema 1 (part of every entry key; default key prefix `sc:v1`), plan
contract 1, policy 1, index layout 1 (part of every candidate-index binding).
See [decision 0014](decisions/0014-versioned-contracts.md) and
[`operations/versioning.md`](operations/versioning.md).

## 15. Limits of this version

### What the acceptance record says was not run or not shown

From [`evidence/acceptance.md`](evidence/acceptance.md), dated 2026-12-17:

- **Model engine: nothing was run against a real engine.** Engine-side prefix
  reuse (T12, F10) is implemented and was exercised only against a scripted
  stand-in. Model-bound results and token accounting (T13), model-written
  plans (F01) and model-based evidence extraction (T04) were likewise checked
  against the stand-in only. Because F10 has no real-environment evidence,
  this build is not a completed `full` release; demo and standard modes are
  the verified scope.
- **Embedding service: not run.** The similarity mechanism (T06, F04) was
  verified with the built-in lexical embedder, which recognises re-wording,
  not synonyms. Synonym-level matching was not demonstrated.
- **Platforms.** Executed on Linux x86-64 only. Windows and macOS binaries
  cross-compile; none was executed. PowerShell and launchd scripts were not
  run.
- **Durability.** Verified for an orderly restart and for a hard kill of the
  store server process with `appendfsync everysec` (0 of 60 entries lost). A
  host crash or power loss was not tested and can lose about the last second.
- **Not executed on the host:** the container image build and
  `docker compose`, Helm install and any Kubernetes behaviour (only
  `helm lint`, `helm template` and `kubectl kustomize` ran), the GitHub
  Actions workflows.
- **No latency saving was observed** in the mixed-load measurement
  (`bench/results/mixed-load.md`): at full overlap 38 computations ran instead
  of 3,947, but the demo computation is integer arithmetic, so request time
  was HTTP handling; with no overlap the normal path was slightly slower at
  the median (0.314 ms against 0.293 ms) because it also stores what it
  computes. Savings with an expensive computation such as a model call were
  not measured.
- **Lookup throughput** (`bench/results/lookup-throughput.md`) was measured
  for the RESP2 listener on Linux with the in-process store, for a repeated
  question whose results are all stored, with the load generator on the same
  machine: about 93,000 requests per second on one connection, up to about
  1.4 million without pipelining and about 6 million with batches of 16. The
  figures do not apply to: the HTTP interface; the first time a question is
  asked; a remote store with `read_consistency: strict`, where every request
  costs a store round trip; platforms other than Linux.

### What the code shows

- **Built-in rules cover two families of questions**: prices of catalog
  services (region, count, duration; sum, each, comparison, ranking,
  subtraction, exclusion, threshold discount, follow-ups) and evidence from
  registered documents, in Korean and English. Anything else needs a model
  engine; without one it is refused with `UNSUPPORTED_QUERY`.
- **The condition signature is rule-based and strict** (`internal/verify`):
  fixed cue lists for aspect, direction, time and negation, plus the
  requirement that the remaining content words are the same
  (`wording_differs` otherwise). It refuses valid reuses, in particular a
  re-wording that swaps a content word for another, whatever embedder is
  used, unless the two words were declared synonyms in the policy file.
  Nothing is inferred; see
  [decision 0003](decisions/0003-same-computation-vs-similar-wording.md).
- **The candidate index is in process memory**, searched linearly inside a
  partition of at most 20,000 vectors, and rebuilt from the store per scope on
  first use after a restart.
- **Store cluster support covers slot routing and redirection only.** The
  client talks to the nodes that own slots; it does not read from replicas,
  and it learns the topology from the one configured address (and, after
  that, from the nodes it already knows). One scope lives on one node, so a
  very large scope is not spread.
- **Making room in the remote store is bounded.** When a namespace is at its
  budget, the publish script removes at most 32 of the least valuable entries
  for the byte budget and at most 4 for the entry budget. It first checks
  whether removing them would be enough; if not, it removes nothing and the
  new entry is not stored (`capacity`). Eviction priority there is
  fixed at publish time (computation cost per stored byte); the in-process
  store also weighs observed reuse.
- **Sampled re-verification** covers deterministic results only (section
  13): model-bound results and stored `synthesize` results are not
  recomputed.
- **Server-wide limits are per process.** `limits.max_concurrent`,
  `limits.queue_limit` and `resources.max_namespaces` are counted by each
  server on its own. Tenant concurrency and rate can be shared through the
  store (`limits.enforcement`); when the store cannot count, a server falls
  back to its own counting for that request.
- **The model revision** is read from the engine's model listing and kept for
  60 seconds; a build that changes within that time is noticed up to a minute
  late. While the listing cannot be read and no earlier value is known,
  model-bound results are not cached at all.
- **YAML subset.** Configuration and catalog files are read by a parser for a
  subset of YAML: no anchors, aliases or tags, and one document per file.
- **TLS** uses one server certificate for the API listener, the diagnostics
  listener (`server.admin_tls`) and the RESP2 listener (`resp.tls`). With
  `resp.tls` the RESP2 listener is served by goroutines, not by the event
  loop, so the lookup throughput measured for the event loop does not apply
  to it.
- **The server-side scripts reach the store's command table through a name
  written as character codes** (`scriptHost` in
  `internal/store/remoteconn.go`), which makes that line harder to read in a
  review.
