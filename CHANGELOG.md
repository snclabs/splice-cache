# Changelog

All notable changes to SpliceCache are recorded in this file. The format
follows the "Keep a Changelog" convention, and versions follow Semantic
Versioning as described in
[docs/operations/versioning.md](docs/operations/versioning.md). While the
major version is 0, a minor release may contain incompatible changes; they
are listed here.

## [Unreleased]

Upgrade note: entry keys now include the content digest of every source row
and, for model-written results, the generation fingerprint. Entries written
by 0.1.0 are not found by this version and age out with their TTL; nothing
has to be migrated. No contract version changes. See
[decision 0015](docs/decisions/0015-detected-changes-and-staged-reuse-checks.md).

### Added

- Source rows carry a content digest, recorded with every source reference
  of an entry and part of every entry key and index binding. A row whose
  content changed without a new revision (an edited catalog file) no longer
  shares keys with results of its old content, including across a restart in
  front of a store that outlived the process.
- The catalog file is watched (`catalog.watch_interval_s`, default 30, `0`
  turns it off) and a changed file is put in force without a restart. Results
  computed from edited rows are removed only in namespaces where the catalog
  row was in force, and only if they were computed from the old content.
  Memoized plans are dropped when names or aliases change. A file that cannot
  be parsed leaves the catalog in force and marks the `catalog` dependency
  degraded until a good file returns. `info` reports the catalog's
  vocabulary digest, file digest and reload time.
- Model-written results are keyed by a generation fingerprint,
  `<prompt_revision>+<digest>` over prompts, request layouts, `max_tokens`
  and engine settings, instead of the bare `prompt_revision`. `info` reports
  it with a digest per component.
- Reuse by similarity passes four stages (similarity, conditions, context,
  content), listed in the node report as `checks`. The context stage compares
  the stored entry itself with the request (operation, schema, arguments,
  source revisions and digests, model build and fingerprint, context
  document); the content stage checks the value's digest and re-runs the
  operation's result checks against the rows in force. New rejection reasons:
  `context_operation`, `context_schema`, `context_arguments`,
  `context_sources`, `context_model`, `context_document`, `content_digest`,
  `content_invalid`.
- Metrics `splicecache_catalog_reloads_total{outcome}` and
  `splicecache_source_writes_total{outcome}`; removal cause
  `catalog_changed`.

### Changed

- `PUT /admin/v1/sources/{id}` with the content the source already holds
  keeps the revision and every result, and answers `"unchanged": true`.

## [0.1.0] - 2026-12-17

First version. Contract versions: HTTP API `v1`, configuration schema 1, data
schema 1 (key prefix `sc:v1`), plan contract 1, policy 1, index layout 1.

Nothing has been published: there is no release archive and no container
image. Build from source.

### Server

- Questions are turned into a plan, a graph of registered operations.
  Independent results (`service_cost`, `doc_evidence`, `llm_answer`) are
  stored one by one; totals, differences, rankings, discounts and comparisons
  are assembled for each request.
- Each result is stored under a key derived from the scope, the operation and
  its version, the normalized arguments, the revision of every source it read,
  the digests of the results it was built from, and the model and prompt
  revision for model-written results. The wording of the question is not part
  of the key.
- Built-in rules for Korean and English questions about the cost of catalog
  services and for evidence quoted verbatim from registered documents.
  Follow-up questions inside a conversation inherit only conditions that an
  earlier answer confirmed.
- A question that lacks a condition is answered with a clarifying question
  (HTTP 422 `NEEDS_CLARIFICATION`); nothing is stored for it.
- Candidates found by similarity are reused only when they reach the
  configured threshold and every answer-changing condition matches; the
  reason for a rejection is recorded. A built-in lexical embedder needs no
  service; an embedding service can be configured instead. Synonyms declared
  in the semantic policy file let equivalent words meet; nothing beyond the
  declared groups is assumed.
- Row-level invalidation: every price row and document has its own revision.
  Changing one removes only the results that read it. Invalidation by preview
  and apply, for one source or a whole namespace.
- A result computed from a source revision that changed meanwhile is not
  published; the request is evaluated again on the new revision.
- One computation per key for simultaneous requests, inside one server and
  across servers that share a store, with takeover when the owner stalls. A
  request waiting for a slow owner computes the result itself after
  `limits.wait_for_leader_ms` and answers without storing it, instead of
  failing.
- When the build of the model engine cannot be identified, results that
  depend on the model are neither reused nor stored.
- Cache modes `normal`, `only`, `bypass` and `refresh`. Response formats
  `text`, `table` and `json`. Streaming replies as server-sent events with the
  answer only in the final event.
- Three modes: `demo` (in-process store, no authentication, fictional
  catalog), `standard` (store server, authentication required) and `full`
  (standard plus a model engine whose prefix reuse is verified at startup).
- Interfaces: an HTTP JSON API (port 7410), an optional RESP2 listener for
  command-line and scripted clients (7411; `AUTH`, `PING`, `QUIT`,
  `SPLICE.ASK`, `SPLICE.STATS`, `SPLICE.EXPLAIN` only), and a diagnostics
  listener (7412) with `/livez`, `/readyz`, `/metrics` and `/admin/v1/*`.
- Roles `reader`, `operator` and `admin`. Scopes isolate tenant, access group
  and namespace under a server secret. Credentials are stored as digests and
  reloaded within seconds; a withdrawn credential stops requests in flight.
- Limits for the process (`resources.*`, with `auto` following the memory
  limit of the container or service), per request, and per tenant and
  namespace (`limits.*`, `storage.max_namespace_bytes`,
  `resources.max_entries_per_namespace`). With a shared store the tenant
  limits are counted in the store and hold across all servers
  (`limits.enforcement`).
- Configuration from a file, `SPLICECACHE_*` environment variables and
  options, validated as a whole before anything starts; `config check` and
  `config reload` for the keys that can change without a restart.
- Observability: Prometheus metrics, windowed statistics that report all
  errors and server-side errors separately, a slow log and per-request
  records without question text by default, an audit trail, and sampled
  verification of reused results (`observability.verify_sample_rate`).
- Optional TLS on each listener: the API (`server.tls_cert_file`,
  `server.tls_key_file`), diagnostics (`server.admin_tls`) and RESP2
  (`resp.tls`).
- The RESP2 listener applies back-pressure to clients that do not read their
  replies, closes idle connections and closes connections beyond the limit.
- Graceful shutdown on a signal or through the API.

### CLI

- `splicecache-cli`: `ask`, `plan`, `explain`, `ping`, `version`, `info`,
  `health`, `doctor`, `stats`, `slowlog`, `cache inspect`, `cache ttl`,
  `invalidate`, `index rebuild`, `source get`, `source set`, `config check`,
  `config reload`, `shutdown`, and `raw` for the RESP2 listener. Options
  `--tls`, `--admin-tls`, `--resp-tls` and `--ca-file` for encrypted
  listeners.
- A demo server on the same machine is found without options or credentials.
- Documented exit codes: 0 ok, 2 bad arguments or configuration, 3 permission
  denied, 4 dependency unavailable, 5 timeout, 6 validation failed.
- `splicecache-server init` generates a deployment directory with fresh
  secrets, `check` validates it before anything starts (for one Compose
  profile with `--compose-profile`), `token` issues credentials.

### Storage

- In-process store for demo mode, with a byte budget and eviction of the
  least valuable entries.
- Store server backend (`storage.backend: remote`) for persistence and for
  sharing between server processes: conditional publishing, source revisions,
  dependency links, invalidation generations, leases that are renewed while a
  computation runs, expiry and cleanup, and the same eviction of the least
  valuable entries when a namespace reaches its budget. A local tier keeps
  copies of entries already read.
- The store server may be a single server or a store cluster; the client
  finds the node that owns each scope and follows redirections.
- Read consistency `strict` or `bounded`.
- A restore procedure that does not bring back invalidated results
  ([docs/operations/backup-restore.md](docs/operations/backup-restore.md)).

### Deployment

- Static binaries for Linux, macOS and Windows on amd64 and arm64.
- A container image definition and a generated Compose file with the profiles
  `demo`, `standard` and `full`.
- A Helm chart and Kustomize manifests (demo, standard and replicated
  overlays).
- A systemd unit, a launchd agent and PowerShell scripts for Windows.
- Prometheus scrape configuration, alert rules and a Grafana dashboard.

### Tooling

- `scripts/build.sh`, `scripts/package.sh` (archives, `SHA256SUMS`, SPDX
  SBOM), `scripts/smoke.sh`, `scripts/e2e-standard.sh`,
  `scripts/set-version.sh`.
- A load generator and a lookup benchmark under `bench/`, with their results.
- CI and release workflow definitions.
- Examples for curl, Python, Java and the RESP2 listener, and a reference
  configuration.

### Known limits

Taken from the acceptance record,
[docs/evidence/acceptance.md](docs/evidence/acceptance.md).

- Model prefix reuse (T12, T13, F10) has never been run against a real model
  engine; it was exercised only against a scripted stand-in. This build is
  therefore not a completed "full" release. Demo and standard modes are the
  verified scope.
- Model-written plans and model-based evidence extraction were validated
  against a stand-in only.
- Reuse by resemblance is conservative. It was verified with the built-in
  lexical embedder, which recognises re-wording but not synonyms, and at a
  lowered threshold; at the default threshold few re-worded questions are
  reused unless synonyms are declared in the policy file. It was not run with
  an embedding service.
- After restoring a backup of the store the cache starts empty: the
  mandatory new generation makes the restored results unreachable.
- Everything was run on one Linux x86-64 host. The macOS and Windows binaries
  cross-compile; none was executed. The PowerShell and launchd scripts were
  not run.
- Duplicate suppression across servers was verified with two server instances
  inside one test process, not as separate OS processes or hosts.
- Durability was tested by killing the store server process. A host crash or
  power loss was not tested and can lose about the last second of writes.
- The race detector, the container image build, the Compose run, a Helm
  installation and Kubernetes behaviour were not executed on the authoring
  host; the charts and manifests were only rendered. The CI workflows have
  never run.
- The mixed-load measurement showed fewer computations but no latency saving,
  because the demo computation is trivial. Savings with an expensive
  computation such as a model call were not measured.
- Lookup throughput figures apply to the RESP listener on Linux with the
  in-process store. The HTTP interface, the first time a question is asked,
  and standard mode with `read_consistency: strict` (which costs a round trip
  to the store server per request) are slower.
