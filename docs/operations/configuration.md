# Configuration reference

This page lists every configuration key of SpliceCache 0.1.0 (configuration
schema `1`) with its default, its meaning, and whether it can be changed
without a restart. A commented file with all keys is in
[configs/splicecache.example.yaml](../../configs/splicecache.example.yaml).

## Where settings come from

Highest precedence first:

1. command-line options of `splicecache-server`;
2. environment variables;
3. the configuration file (`--config FILE`, or the variable `SPLICECACHE_CONFIG`);
4. built-in defaults, which depend on the mode.

Without a file, an option or a variable that says otherwise, the server runs
in `demo` mode. An invalid configuration stops the server before it opens a
port; it never falls back to demo mode or to defaults. Every problem is
reported in one run, with the fix where one is known:

```text
splicecache-server: the configuration is invalid; nothing was started
  - server.nope: unknown key (fix: allowed here: bind, port, admin_bind, admin_port, ...)
```

The exit status is 2.

### Command-line options

| Option | Sets |
|---|---|
| `--config FILE` | the configuration file |
| `--mode MODE` | `mode` |
| `--bind ADDR` | `server.bind` |
| `--port N` | `server.port` |
| `--admin-port N` | `server.admin_port` |
| `--resp-port N` | `resp.enabled: true` and `resp.port` |
| `--catalog FILE` | `catalog.file` |
| `--runtime-dir DIR` | `server.runtime_dir` |
| `--log-format FMT` | `observability.log_format` |

### Environment variables

A variable is read as a setting only if its name is `SPLICECACHE_MODE`,
`SPLICECACHE_VERSION`, or starts with `SPLICECACHE_` and contains a double
underscore. The double underscore separates the section from the key, and the
name is lower-cased:

```sh
SPLICECACHE_SERVER__PORT=7510                 # server.port
SPLICECACHE_RESOURCES__MAX_MEMORY=512MiB      # resources.max_memory
SPLICECACHE_OBSERVABILITY__LOG_FORMAT=json    # observability.log_format
```

A variable of that form that names no existing key stops the server
(`server.nope: unknown key`). Every other `SPLICECACHE_*` variable is ignored
by the configuration loader. That covers the variables the tools read
themselves (`SPLICECACHE_CONFIG`, and for the CLI `SPLICECACHE_ADDR`,
`SPLICECACHE_ADMIN_ADDR`, `SPLICECACHE_RESP_ADDR`, `SPLICECACHE_TOKEN_FILE`) and the variables an
orchestrator injects for a service that happens to be named `splicecache`,
such as `SPLICECACHE_SERVICE_HOST` or `SPLICECACHE_PORT`.

### File format

The file is a subset of YAML: block maps and lists, flow lists, quoted and
plain scalars, literal blocks and comments. Anchors, tags and multiple
documents are rejected. Unknown keys are errors. Durations and sizes are bare
numbers; the unit is part of the key name (`_ms`, `_s`, `_bytes`). Only
`resources.max_memory` and `resources.cache_memory` take a unit suffix.

## Checking and reloading

```sh
splicecache-server check --config FILE [--profile local|compose] [--compose-profile NAME] [--json]
```

runs before anything is started. It validates the file, then, with
`--profile local`, the secret files, the catalog, and that the ports are free;
with `--profile compose`, the `compose.yaml` and `.env` next to the file:
secrets, image pins, mounted paths and published ports. It prints one line per
finding (`PASS`, `WARN`, `FAIL`) and exits with status 6 if anything failed.
With `--profile local` environment variables are applied as they would be for
the server; with `--profile compose` they are not. `--compose-profile NAME`
names the Compose profile that will be started, so that only its services are
examined; without it the configured mode decides.

Against a running server:

```sh
splicecache-cli config check     # validate the file on disk; changes nothing (operator)
splicecache-cli config reload    # apply the reloadable keys (admin)
```

```text
reloaded; applied: observability.slowlog_ms
changed but needs a restart: limits.max_concurrent
```

`config reload` reads the file again with the same options and environment
the server was started with, and reads `semantic.policy_file` again as well.
If the file or the policy file is invalid the reply is 422 `CONFIG_INVALID`
and the running configuration is kept:

```text
splicecache-cli: the configuration on disk is invalid; the running one was kept (422 CONFIG_INVALID)
  - semantic.policy_file: min_similarity must be in (0, 1]
```

Keys marked "yes" under *Reload* below are applied; other changed keys are
listed as needing a restart and left alone. The credentials file is re-read
as part of a reload, and on its own within a few seconds of changing.

## Keys

"Default" is the built-in value. Where demo mode differs from standard and
full mode, both are given. `splicecache-server init` writes a file that sets
some keys explicitly; its values are noted where they differ.

### Top level

| Key | Default | Meaning | Reload |
|---|---|---|---|
| `version` | `1` | Configuration schema. Another number stops the server: `configuration schema N is not supported by this build (expects 1)`. | no |
| `mode` | `demo` | `demo`, `standard` or `full`. Selects the defaults and what is required: outside demo mode authentication is mandatory, and full mode requires a model engine with `prefix_cache: required`. | no |

### `server`

| Key | Default | Meaning | Reload |
|---|---|---|---|
| `bind` | `127.0.0.1` | Address of the API listener. Outside demo mode, a non-loopback address without TLS produces a warning. | no |
| `port` | `7410` | Port of the HTTP API. | no |
| `admin_bind` | empty | Address of the diagnostics listener. Empty: the same as `bind`. | no |
| `admin_port` | `7412` | Port of the diagnostics listener (`/livez`, `/readyz`, `/metrics`, `/admin/v1/*`). | no |
| `max_request_bytes` | `262144` | Largest HTTP request body (413 `REQUEST_TOO_LARGE`) and largest RESP command. | no |
| `request_timeout_ms` | `60000` | Time limit of one request (504 `DEADLINE_EXCEEDED`). A request may ask for less with `deadline_ms`. Also the longest time a server keeps renewing its ownership of one computation, so a stuck computation cannot hold a result longer than this. | yes |
| `graceful_shutdown_s` | `30` | After a stop signal or `shutdown`, requests in progress get this long to finish. | no |
| `startup_wait_s` | `120` | Startup window. Until it passes, missing dependencies are re-checked every few seconds; afterwards every 30 seconds, with a warning in the log each time. The listeners are open either way and `/readyz` answers 503 until the dependencies are usable. `init --profile full` writes 600. | no |
| `tls_cert_file`, `tls_key_file` | empty | Serve the API listener over TLS (1.2 or later). Set both or neither. | no |
| `admin_tls` | `false` | Serve the diagnostics listener over TLS as well, with the same certificate. Needs the two keys above. | no |
| `runtime_dir` | empty | Demo mode: directory of the file through which the CLI of the same user finds the server and its local admin credential. Empty: `splicecache/` in the user's configuration directory. | no |

### `resp`

| Key | Default | Meaning | Reload |
|---|---|---|---|
| `enabled` | `false` | Open the RESP2 listener. It accepts `AUTH`, `PING`, `QUIT`, `SPLICE.ASK`, `SPLICE.STATS`, `SPLICE.EXPLAIN` and nothing else. | no |
| `bind` | empty | Its address. Empty: the same as `server.bind`. | no |
| `port` | `7411` | Its port. | no |
| `event_loop` | `auto` | `auto`: readiness-driven I/O threads where the platform has them (Linux); `off`: one goroutine per connection. With `tls: true` the listener always uses goroutines; the event loop serves plain sockets only. | no |
| `io_threads` | `0` | I/O threads of the event loop, 0 to 256. 0 chooses from the CPU count. | no |
| `tls` | `false` | Serve the RESP2 listener over TLS with the server certificate. Needs `server.tls_cert_file` and `server.tls_key_file`. The startup log then shows `resp_io=goroutines+tls`. | no |

### `auth`

| Key | Default | Meaning | Reload |
|---|---|---|---|
| `required` | `false` in demo, otherwise `true` | Whether requests need a token. Cannot be `false` outside demo mode. | no |
| `credentials_file` | empty | File with one credential per line: `id role tenant group namespaces sha256:<digest>`. Required outside demo mode. Re-read within seconds of a change; a rejected file leaves the previous table in use. | file content: yes |
| `scope_secret_file` | empty | File holding the secret, at least 32 characters, that scope identifiers are derived with. Required outside demo mode; a demo server generates a random one at every start. All servers sharing a store must use the same secret. | no |
| `policy_epoch` | `1` | Generation of every scope. Raising it cuts every scope off from everything stored before: the new generation starts empty. Mandatory after restoring a backup, see [backup-restore.md](backup-restore.md). | no |

### `storage`

| Key | Default | Meaning | Reload |
|---|---|---|---|
| `backend` | `memory` in demo, otherwise `remote` | `memory`: in the process, lost on exit, not shared between processes. `remote`: the store server, an external key-value server that speaks RESP2, supports server-side scripts and an append-only file; persistent and shared. | no |
| `url_file` | empty | File holding the URL of the store server, `resp://[:password@]host:port/db` or `resps://` for TLS. With `backend: remote`, this or `url` is required. For a store cluster, give the address of any one node and leave the database number out or at 0; see "Store cluster" below. | no |
| `url` | empty | The URL inline. A URL with a password here produces a warning; prefer `url_file`. | no |
| `prefix` | `sc:v1` | Prefix of every key in the store. Must start with `sc:`. | no |
| `timeout_ms` | `250` | Time limit of one store operation. | no |
| `pool_size` | `32` | Connections to the store server kept open. | no |
| `default_ttl_s` | `3600` | Lifetime of a stored result. A request may ask for less with `ttl_s`. | yes |
| `max_entry_bytes` | `1048576` | A larger result is returned to the caller but not stored. | yes |
| `max_namespace_bytes` | `536870912` | Byte budget of one namespace. See [resource-limits.md](resource-limits.md). | yes |
| `lease_ttl_ms` | `15000` | How long one server owns a computation before another server may take it over. The owner renews its ownership every third of this time while the computation runs, for at most `server.request_timeout_ms`, so a computation longer than the lease is still stored; the lease only runs out when the owner stalls or dies. | no |
| `read_consistency` | `strict` | `strict`: every request confirms the invalidation generation and source revisions with the store. `bounded`: with the store server, a view at most `bounded_staleness_ms` old may be used instead, so a source change can go unnoticed for that long. | no |
| `bounded_staleness_ms` | `100` | Only used with `read_consistency: bounded`. | no |
| `local_tier_bytes` | `268435456` | With the store server: memory for in-process copies of entries already read. | no |
| `response_cache` | `true` | Keep the assembled answer of a fully reused request for identical later requests. It is used only while a fresh lookup returns the same valid entries. | yes |

#### Store cluster

The store may be a single server or a store cluster that partitions keys into
16384 hash slots. Nothing is configured for it: point `storage.url_file` at
any node. The server asks that node whether it belongs to a cluster, learns
which node owns which slots, sends everything belonging to one scope to the
node that owns its slot, follows the cluster's redirections, and refreshes its
table when slots move. A cluster has database 0 only; a URL with another
database number is refused (`a store cluster has database 0 only; remove the
database number from the storage URL`). `splicecache-cli doctor` reads the
durability settings of the node named in the URL only, so check the other
nodes yourself. Cluster support is covered by tests against a three-node
cluster (`TestStoreContractOnCluster`, `TestClusterRedirectionIsFollowed`,
`TestScenarioSequencesOnStoreCluster`); it was not exercised by hand for this
guide.

### `planner`

| Key | Default | Meaning | Reload |
|---|---|---|---|
| `max_depth` | `4` | Deepest plan accepted. | yes |
| `max_nodes` | `32` | Most nodes in one plan. | yes |
| `max_parallel` | `4` | Results of one request computed at the same time. | yes |
| `max_replans` | `1` | How often a request is evaluated again when a source changes underneath it, 0 to 5. After that: 409 `VERSION_CONFLICT`. | yes |

### `semantic`

| Key | Default | Meaning | Reload |
|---|---|---|---|
| `enabled` | `true` | Look for stored results by resemblance when the exact key misses. | no |
| `embedder` | `builtin` in demo, otherwise `http` | `builtin`: lexical, needs no service, recognises re-worded text but not synonyms. `http`: calls an embedding service. `init` writes `builtin` for the standard profile. | no |
| `embeddings_url` | empty | URL of the embedding service; required with `embedder: http`. The server posts `{"model", "input"}` and reads `data[].embedding`. | no |
| `embedding_model` | `splicecache-embed` | Model name sent to the service. | no |
| `api_key_file` | empty | File holding a bearer key for the service. | no |
| `top_k` | `8` | Candidates examined per missed result. | yes |
| `min_similarity` | `0.82` | Lowest similarity a candidate may have, in (0, 1]. | yes |
| `policy_file` | empty | The semantic policy file: `min_similarity`, `top_k`, `require_condition_check` and declared `synonyms`, together with a record of what they were tuned on. Overrides the three keys here. See "The semantic policy file" below. | see below |
| `require_condition_check` | `true` | Reuse a candidate only if every answer-changing condition matches: numbers, negation, aspect, names, time, direction, and the remaining content words of the two wordings. A candidate that differs is rejected with the reason recorded (`aspect_differs`, `subject_differs`, `wording_differs` and so on). | no |
| `timeout_ms` | `3000` | Time limit of one call to the embedding service. If it fails, the request continues with exact keys only and reports `embedding` as degraded. | no |

With the built-in embedder and the default threshold, expect few matches: the
acceptance test for re-worded questions (T06) lowers `min_similarity` to 0.55.
Choose the threshold on your own data and freeze it in the policy file.
Reuse by resemblance is deliberately conservative; declared synonyms are the
way to let equivalent wordings meet.

#### The semantic policy file

`splicecache-server init` writes `semantic-policy.yaml` and points
`semantic.policy_file` at it:

```yaml
version: 1
min_similarity: 0.82
top_k: 8
require_condition_check: true
synonyms: []
# synonyms:
#   - [연결, 접속, connection]
#   - [길어진, 늘어난, 증가한]
tuned_on: "not tuned yet - built-in starting value"
frozen_at: ""
```

| Key | Meaning |
|---|---|
| `min_similarity`, `top_k`, `require_condition_check` | Override the keys of the same name in the `semantic` section. Read at start and again on `config reload`. |
| `synonyms` | Groups of words your domain treats as the same. Every word of a group is rewritten to the group's first word before a text is embedded and before the condition check, so declared equivalents meet. Nothing is assumed beyond the declared groups. A group lists at least two words, each a single word, and a word may be in one group only. |
| `version`, `tuned_on`, `frozen_at` | A record for people: what the values were tuned on, and when they were frozen. Other keys are errors. |

Observed with the two groups `[연결, 접속]` and `[길어진, 늘어난, 증가한]` at
the default threshold: after "…Alpha 연결 대기가 길어진 원인을 알려줘" was
stored, "…Alpha 접속 대기가 늘어난 원인을 알려줘" was reused by resemblance
(`reuse semantic`, similarity 1), while "…접속 대기가 줄어든 원인…" was
rejected with `direction_differs`. Without the groups the second question was
computed again.

Things to know about synonyms in 0.1.0:

- The synonym set is part of the identity of the candidate index. Changing it
  starts a fresh candidate space; `splicecache-cli index rebuild --scope
  current` re-embeds the stored entries of a namespace into it.
- `config reload` applies a changed list (it is reported as
  `semantic.synonyms` among the applied settings); rebuild the index afterwards
  so stored entries meet the new list.
- An invalid list is refused as a whole, at start and on reload, and the
  running settings stay as they were: a group with fewer than two words
  (`synonym group 1 needs at least two words`) or a word that appears in two
  groups (`"접속" appears in two synonym groups`).

### `inference`

| Key | Default | Meaning | Reload |
|---|---|---|---|
| `engine` | `none`; `vllm` in full mode | Kind of model engine: `none`, `vllm` or `openai`. Both kinds are called in the chat-completions format. Only `vllm` is sent an isolation salt, which verified prefix reuse needs. | no |
| `base_url` | empty | Base URL of the engine, for example `http://127.0.0.1:8000/v1`. Required with an engine. | no |
| `model` | empty | Model name. Required with an engine. | no |
| `api_key_file` | empty | File holding a bearer key for the engine. | no |
| `metrics_url` | empty | The engine's metrics page, used for prefix counters when replies carry no reused-token figures. | no |
| `prefix_cache` | `off`; `required` in full mode | `off`, `optional` or `required`. Full mode accepts only `required`: the server is not ready until reuse was observed on the live engine. | no |
| `isolate_by_scope` | `true` | Send a per-scope salt with every engine call so computed prefixes are never reused across scopes. | no |
| `timeout_ms` | `60000` | Time limit of one engine call (503 `ENGINE_UNAVAILABLE`). | no |
| `max_tokens` | `512` | Longest generated answer. | no |
| `prompt_revision` | `p1` | The readable label of the generation fingerprint that keys every model-written result: `<prompt_revision>+<digest>`, where the digest covers the prompts and request layouts of `doc_evidence`, `llm_answer` and `synthesize`, `max_tokens`, and the engine adapter's settings (wire format, kind, model name, temperature). A change to any of them stops reuse of earlier model results without touching the label; change the label to force it for another reason. `info` shows the fingerprint and a digest per component. | no |

If the engine's model listing cannot be read and no earlier answer is known,
the server cannot tell which model build it is talking to. Results that
depend on the model are then neither reused nor stored, the response carries
the note "the model build could not be identified; results that depend on the
model were neither reused nor stored", and a request with `cache: only` gets
409 `CACHE_INCOMPLETE`.

Nothing in this section has been exercised against a real engine; see
[docs/evidence/acceptance.md](../evidence/acceptance.md).

### `catalog`

| Key | Default | Meaning | Reload |
|---|---|---|---|
| `file` | empty | Catalog of regions, services, prices and documents. Empty: the built-in demonstration catalog with fictional prices. Format: [examples/catalog/catalog.example.yaml](../../examples/catalog/catalog.example.yaml). | no |
| `watch_interval_s` | `30` | How often `file` is checked for changes; `0` turns the check off. A file whose content changed is parsed and put in force without a restart: results computed from an edited row stop being found at once (keys carry the content digest of every row they read) and are deleted in namespaces where the catalog row was in force; plans memoized with the old names are dropped if names or aliases changed. A file that cannot be read or parsed leaves the catalog in force unchanged and marks the `catalog` dependency degraded. Only used when `file` is set. | no |

### `limits`

| Key | Default | Meaning | Reload |
|---|---|---|---|
| `max_concurrent` | `256` | Computations running at once on this server. | no |
| `queue_limit` | `1024` | Computations allowed to wait for a slot; beyond it 429 `SERVER_BUSY`. | yes |
| `tenant_concurrent` | `64` | Computations one tenant may run at once; beyond it 429 `TENANT_BUSY`. 0 removes the limit. Counted per server or across all servers sharing a store, see `enforcement`. | yes |
| `tenant_rate_per_s` | `0` | Requests per second for one namespace; beyond it 429 `RATE_LIMITED`. 0 disables rate limiting. Counted like `tenant_concurrent`. | yes |
| `tenant_burst` | `0` | Burst allowance of the rate limit. A value below the rate counts as the rate. | yes |
| `enforcement` | `auto` | Where the tenant limits above are counted. `server`: each server counts on its own. `cluster`: counted in the store and shared by every server that uses it. `auto`: `cluster` with `storage.backend: remote`, `server` with the in-process store. With `cluster`, tenant names reach the store only as keyed digests; if the store cannot count, the server falls back to its own count and increments `splicecache_store_errors_total{op="limits"}`. `cluster` with the in-process store produces a warning. | yes |
| `max_query_bytes` | `8192` | Longest question (413 `QUERY_TOO_LARGE`). | yes |
| `conversation_ttl_s` | `1800` | How long the confirmed conditions of a conversation (`conversation_id`) are remembered. | no |
| `preview_ttl_s` | `120` | How long an invalidation preview may be applied. | no |
| `leaf_retries` | `1` | Retries of one computation after a retryable failure. | yes |
| `wait_for_leader_ms` | `10000` | How long to wait for a result another server is computing. After that the request computes the result itself and answers without storing it (node reason `owner_slow`, `"stored": false`). | yes |
| `plan_memo_entries` | `65536` | Prepared plans remembered per namespace; the memo is emptied when it is full. | no |
| `trace_buffer_size` | `8192` | Request records kept in memory for `explain`. | no |
| `slowlog_buffer_size` | `128` | Slow requests kept for `slowlog`. | no |

### `resources`

| Key | Default | Meaning | Reload |
|---|---|---|---|
| `max_memory` | `auto` | Soft memory limit of the process. `auto`: 90% of the tightest memory limit found on the process's control group or any of its ancestors (a container limit, or one set by a service manager); no cap if there is none. Or a size (`512MiB`, `2GiB`, plain bytes); `"0"` removes the cap. | no |
| `cache_memory` | `auto` | Byte budget of the in-process store across all namespaces. `auto`: half of the memory limit. | no |
| `cpu_threads` | `0` | Scheduler threads, 0 to 4096. 0 uses every CPU the process is allowed. | no |
| `max_connections` | `10000` | Open connections of the API listener, and separately of the RESP listener. Beyond it the API listener leaves new connections waiting; the RESP listener closes them at once. | no |
| `max_entries_per_namespace` | `0` | Entry budget of one namespace. 0: unlimited. | yes |
| `max_namespaces` | `10000` | Namespaces one server tracks; beyond it 429 `NAMESPACE_LIMIT`. | yes |
| `read_timeout_ms` | `30000` | Time limit for reading one HTTP request. | no |
| `write_timeout_ms` | `120000` | Time limit for writing one reply. | no |
| `idle_timeout_s` | `120` | Idle connections are closed after this long, on the HTTP listeners and on the RESP listener. | no |
| `max_header_bytes` | `16384` | Largest HTTP request header. | no |

How `auto` resolves on each platform is described in
[resource-limits.md](resource-limits.md).

### `observability`

| Key | Default | Meaning | Reload |
|---|---|---|---|
| `metrics` | `true` | Serve Prometheus metrics at `/metrics` on the diagnostics listener. | no |
| `log_raw_queries` | `false` | Keep the question text in request records. Off, a record holds a hash of the question only. | yes |
| `log_format` | `text` | `text` or `json`. `init` writes `json` outside the demo profile. | no |
| `trace_ttl_s` | `900` | With the store server: how long the record behind `explain <request_id>` is kept in the store. | yes |
| `slowlog_ms` | `250` | Requests at least this slow are listed by `slowlog`. 0 turns the slow log off. | yes |
| `verify_sample_rate` | `0` | Standing check against wrong reuse. With N above 0, one in N requests recomputes the deterministic stored results it reused, whether by exact key or by resemblance (model-written results are skipped), and compares digests. A match is counted. A mismatch is counted and logged at error level, the freshly computed value is used for the answer, and the node is reported as `compute` with reason `verification_mismatch`. An entry reused by exact key that mismatches is removed; one reused by resemblance is kept, because it is right for the question it was stored for. Sampled requests skip the assembled-answer shortcut. 0 turns the check off. | yes |
| `audit_file` | empty | Append audit events to this file (created with owner-only access). Empty: audit events go to the server log on standard error. | no |

`verify_sample_rate` is observed through
`splicecache_reuse_verified_total{kind="exact"|"semantic",outcome="match"|"mismatch"}`;
a mismatch also increments
`splicecache_reuse_rejected_total{reason="verification_mismatch"}`.

## The credentials file

```text
# id role tenant group namespaces sha256:<digest of the token>
admin admin default default * sha256:<64 hex characters>
app reader default default default sha256:<64 hex characters>
```

`role` is `reader`, `operator` or `admin`. `namespaces` is a comma-separated
list, or `*` for any; the first one is the default namespace of the
credential. Add a line with:

```sh
splicecache-server token --id NAME --role reader --tenant TENANT --group GROUP \
  --namespaces NS --credentials-file secrets/splicecache_auth --out secrets/NAME.token
```

The token is written once to the `--out` file (or printed with `--print`);
only its digest goes into the credentials file. To rotate a credential remove
its line, then add it again. See [security.md](security.md).
