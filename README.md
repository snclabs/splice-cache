# SpliceCache

**Compute once. Reuse the parts.**

SpliceCache is a standalone cache server that breaks questions into reusable
tasks, validates shared conditions, and computes only what changed.

<p align="center"><img src="docs/images/reuse.svg" alt="Four questions split into parts; later questions reuse parts computed for earlier ones" width="900"></p>

[Website](https://snclabs.github.io/splice-cache/) · [한국어 README](README.ko.md)

A cache that stores one answer per question misses as soon as the question
changes by a word. SpliceCache stores the independent results a question is
made of. A later question that needs some of the same results reuses them and
computes only the rest, and a change to one source row removes only the
results that read that row.

- Written in Go with the standard library only: no third-party modules.
- Two static binaries, `splicecache-server` and `splicecache-cli`, for Linux,
  macOS and Windows on amd64 and arm64.
- An HTTP JSON API (port 7410), an optional RESP2 listener for command-line
  and scripted clients (7411), and a diagnostics listener (7412) with health
  checks, metrics and administration.

| Mode | Store | Authentication | For |
|---|---|---|---|
| `demo` | process memory; nothing is persisted | not required | trying it out: built-in rules and a fictional price catalog |
| `standard` | a store server | required | persistence, several server processes on one store, optional embedding service and model engine |
| `full` | a store server | required | standard plus a model engine whose prefix reuse is verified at startup |

The store server is an external key-value server that speaks RESP2 and
supports server-side scripts and an append-only file: one server or a cluster.

## Where it fits

SpliceCache pays off when many different questions are built from the same
smaller answers, and those answers depend on data that changes now and then.

| Use case | What gets reused | Why it is safe to reuse |
|---|---|---|
| **Cost and quote assistants** — prices per region, product and plan | The price of each line item for a given quantity and duration | Each result is keyed by the price row revision it read; a price change recomputes only the affected items |
| **Spend and usage Q&A** over rate cards and contracts | Per-service, per-period amounts that many questions combine differently | Totals, differences and rankings are assembled per question, never read back from another question |
| **Comparing documents** — incident reports, policies, contracts | Evidence extracted once per document and revision | Quotes are checked against the document revision they came from; editing one document invalidates only its evidence |
| **Support and internal knowledge bots** with recurring sub-questions | Answers to the same underlying sub-question asked in different words | A similar wording is only a candidate; numbers, negation, time, subject and aspect must match, plus any synonyms you declare |
| **Read-only tool calls in agents** — lookups, calculations, reports | Results per tool, arguments and source revision | Operations that change external state are excluded from reuse by design |
| **Model serving with long shared context** | The engine's computed prompt prefix for the same instructions and documents | Isolated per tenant scope and model build; reuse is shown only when the engine reports it *(not yet verified on a real engine)* |

What works today without extra code: the built-in rules answer pricing
questions over the catalog (`service_cost`) and compare evidence across
registered documents (`doc_evidence`); free-form questions and splitting them
into sub-questions need a configured model engine (`llm_answer`, model-written
plans). Other domains are added as registered operations with their own
executors and checks.

It is **not** the right tool for one-off or creative generation where no part
repeats, for data whose freshness cannot be versioned, for actions with side
effects, or as a general-purpose key-value store.

## Status

Version 0.1.0. No release, archive or container image has been published:
build from source. Publishing is the repository owner's decision.

This table summarises [docs/evidence/acceptance.md](docs/evidence/acceptance.md),
which lists every check with what was run and what came out. Everything was
run on one Linux x86-64 host.

| Area | Result |
|---|---|
| Demo mode with the real binaries: start, questions, shutdown, restart, port conflict (T01) | Verified on Linux x86-64, and by the smoke jobs on Linux, macOS and Windows runners (Windows PowerShell 5.1 and PowerShell 7) |
| Same answer and same permissions over HTTP, RESP2 and the CLI (T02) | Verified |
| Partial reuse across requests (T03); no condition leaks between questions, a clarifying question where needed (T05) | Verified |
| Evidence per document (T04) | Verified with the built-in extractor. **Not run** with model-based extraction |
| Candidates found by similarity, then checked (T06) | Mechanism verified with the built-in lexical embedder, which recognises re-wording, not synonyms. **Not run** with an embedding service |
| Row-level invalidation (T07); a late result is not published (T08) | Verified |
| Persistence across a restart of the server and the store server (T09) | Verified against a real store server. Process kill only; a host crash or power loss was not tested |
| One computation for simultaneous requests on two servers (T10) | Verified with two server instances inside one test process, and with two server processes sharing one store server (`scripts/e2e-two-servers.sh`) |
| Isolation between tenants, access groups and namespaces (T11) | Verified |
| Model prefix reuse on a real engine (T12, T13, feature F10) | **Not run.** Implemented; exercised only against a scripted stand-in |
| Capacity limits, index rebuild, restore from a backup (T14); cancellation, streaming, reload, shutdown (T15) | Verified |
| Mixed-load measurement (T16) | Run and reported in full. No latency saving was observed in the demo workload |
| Race detector | Verified on Linux (`docs/evidence/race.log`) |
| Container image build, demo run and health check; PowerShell scripts | Verified on CI runners |
| Compose; Helm install and Kubernetes behaviour; launchd scripts | **Not run.** `helm lint`, `helm template` and `kubectl kustomize` pass |

Because prefix reuse has no real-engine evidence, this build is not a
completed "full" release. Demo and standard modes are the verified scope.

## Quick start

You need Go 1.25 or later (this was built and tested with Go 1.27.5). From a
checkout of this repository:

```sh
sh scripts/build.sh                        # writes dist/<os>-<arch>/, for example dist/linux-amd64/
export PATH="$PWD/dist/linux-amd64:$PATH"
splicecache-server --mode demo
```

The demo server listens on 127.0.0.1 only, needs no configuration, calls no
model and stores nothing on disk. Its prices are fictional. In a second
terminal:

```sh
splicecache-cli ping
splicecache-cli ask "서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 각각 얼마고 합계는?" --explain
splicecache-cli ask "서울 기준 감마랑 알파를 한 대씩 100시간 돌리면 어느 쪽이 얼마나 비싸?" --explain
splicecache-cli ask "서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?" --explain
```

Output of that run (questions A, B and C; `work`, `model` and some `entry`
lines are left out):

```text
PONG

Alpha 10,000원, Beta 20,000원이며 합계는 30,000원입니다.

request  req_2f7443c82   (0.117 ms)
cache    miss: reused 0, computed 2, joined 0 of 2 cacheable results
nodes
  n1     Alpha          compute    no_entry           demo/alpha/v1
  n2     Beta           compute    no_entry           demo/beta/v1
  out    each and total aggregate                     <- n1, n2

Gamma가 Alpha보다 20,000원 더 비쌉니다.

request  req_2f7443c83   (0.15 ms)
cache    partial: reused 1, computed 1, joined 0 of 2 cacheable results
nodes
  n1     Gamma          compute    no_entry           demo/gamma/v1
  n2     Alpha          reuse      exact              demo/alpha/v1
         entry 21dc7de67529ce8c064359ce9298d8998e4533c2b009be0cfe3daa4e911e5aac
  out    difference     aggregate                     <- n1, n2

합계는 50,000원입니다.

request  req_2f7443c84   (0.065 ms)
cache    full: reused 2, computed 0, joined 0 of 2 cacheable results
nodes
  n1     Beta           reuse      exact              demo/beta/v1
  n2     Gamma          reuse      exact              demo/gamma/v1
  out    total          aggregate                     <- n1, n2
```

Question C was never asked before, yet nothing was computed for it: Beta came
from A and Gamma from B. Only the addition ran.

More commands against the same server (use the ids your own run printed):

```sh
splicecache-cli explain REQUEST_ID         # the stored record of a past request
splicecache-cli cache inspect ENTRY_ID     # arguments, value, source revision, validity
splicecache-cli stats
splicecache-cli doctor
splicecache-cli shutdown --grace 5s
```

`splicecache-cli --help` lists every command and the exit codes.
[examples/](examples/README.md) has the same calls with curl, Python and Java,
and a small catalog of your own to load with `--catalog`.

## HTTP and RESP

```sh
curl -sS -X POST http://127.0.0.1:7410/v1/ask -H 'Content-Type: application/json' \
  -d '{"query":"서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?","explain":true}'
```

```json
{"request_id":"req_2f7443c8114","trace_id":"req_2f7443c8114","answer":"합계는 50,000원입니다.",
 "data":{"currency":"KRW","items":[{"amount":20000,"label":"Beta"},{"amount":30000,"label":"Gamma"}],"total":50000},
 "cache":{"status":"full","mode":"normal","eligible":2,"reused":2,"computed":0,"joined":0,"response_reused":true},
 "work":{...},"model_cache":{...},"nodes":[...],"elapsed_ms":0.024}
```

Request fields of `POST /v1/ask` and `POST /v1/plan`: `query` (required),
`namespace`, `conversation_id`, `context_ref`, `response_format` (`text`,
`table`, `json`), `deadline_ms`, `explain`, `stream`, `cache`, `ttl_s`.
Unknown fields are rejected. With `"stream": true` the reply is a stream of
server-sent events (`accepted`, `planned`, `progress`, then `final` or
`error`); the answer appears only in `final`. The full API is described in
[api/openapi.yaml](api/openapi.yaml).

| Listener | Routes |
|---|---|
| API, 7410 | `POST /v1/ask`, `POST /v1/plan`, `GET /v1/requests/{id}/explain`, `GET /v1/entries/{id}`, `GET /v1/info`, `GET /v1/ping`, `GET /v1/stats`, `GET /v1/slowlog` |
| Diagnostics, 7412 | `GET /livez`, `GET /readyz`, `GET /metrics` (no token), and `/admin/v1/*`: invalidation preview and apply, sources, index rebuild, doctor, sweep, config check and reload, shutdown |

The RESP2 listener is off unless enabled (`--resp-port 7411` or
`resp.enabled`). It accepts exactly six commands, `AUTH`, `PING`, `QUIT`,
`SPLICE.ASK`, `SPLICE.STATS` and `SPLICE.EXPLAIN`, and answers everything else
with an error. `splicecache-cli raw` sends one command to it:

```sh
splicecache-cli raw PING
splicecache-cli raw SPLICE.ASK "서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?"
splicecache-cli raw GET foo
```

```text
PONG
{"request_id":"req_2f7443c811",...,"answer":"합계는 50,000원입니다.",...,"cache":{"status":"full",...},...}
splicecache-cli: ERR unknown command 'GET'. This listener accepts only AUTH, PING, QUIT, SPLICE.ASK, SPLICE.STATS, SPLICE.EXPLAIN.
```

## How a question is split

`splicecache-cli plan` shows the plan without computing or storing anything:

```text
planner rules, output out, planner calls 0
  n1     service_cost       {"count":1,"minutes":6000,"region":"seoul","service":"alpha"}
  n2     service_cost       {"count":1,"minutes":6000,"region":"seoul","service":"beta"}
  out    each_and_total     {} <- n1, n2
reads   price/seoul/alpha, price/seoul/beta
nothing was computed or stored
```

- **Plan.** A question becomes a graph of registered operations. Independent
  results (`service_cost`, `doc_evidence`, `llm_answer`) are stored; totals,
  differences, rankings and comparisons are assembled for every request.
- **Key.** A result is stored under a key derived from what changes its
  meaning: scope, operation and version, normalized arguments, the revision
  and content digest of every source it read, the digests of results it was
  built from, and, for model-written results, the model build and a
  fingerprint of the prompts and generation settings. The wording is not
  part of the key, which is why "알파" in B finds what "Alpha" stored in A.
- **Invalidation.** Every price row and document has its own revision.
  `splicecache-cli source set price/seoul/alpha --file new.json` removes only
  the results that read that row: afterwards A recomputes Alpha and still
  reuses Beta, and C is untouched. `invalidate --source ID --dry-run`
  previews an invalidation; `invalidate --apply PLAN_ID` applies it.
- **Similarity only nominates.** When the exact key misses, a stored result
  with similar wording may be proposed. It is reused only if it reaches
  `semantic.min_similarity` (default 0.82) and every answer-changing
  condition (numbers, negation, time, subject, aspect, direction, remaining
  content words) matches; otherwise the reason is recorded and it is
  computed. Synonyms declared in the policy file let equivalent words meet.
- **No guessing.** A question that lacks a condition gets HTTP 422
  `NEEDS_CLARIFICATION` with a `question` to put to the user, and nothing is
  stored: `ask "Alpha 한 대를 100시간 쓰면 얼마야?"` returns "Alpha의 지역이
  없습니다. 어느 지역 기준인지 알려주세요."
- **Cache modes.** `normal`; `only` (stored results or 409); `bypass`
  (compute everything, store nothing) and `refresh` (compute and store
  again), which need the operator role.

Without a model engine the built-in rules cover costs of catalog services
(Korean and English) and evidence quoted from registered documents; other
questions are refused with 422 `UNSUPPORTED_QUERY`.

## Architecture

<p align="center"><img src="docs/images/architecture.svg" alt="Clients, listeners, the executor pipeline, result stores, engines and operator tools" width="900"></p>

Every interface goes through one executor: the question becomes a plan of
registered operations, each part gets a key derived from what it means and
from the source revisions it reads, stored parts are looked up together,
similar parts are candidates that must pass a condition check, missing parts
are computed once (joining a computation already in progress, here or on
another server), and the answer is assembled for this question. Details:
[docs/architecture.md](docs/architecture.md).

<p align="center"><img src="docs/images/invalidation.svg" alt="A changed price row invalidates only the parts and answers that read it" width="900"></p>

<p align="center"><img src="docs/images/deployment.svg" alt="Three ways to run it: a single binary, one host with Compose, Kubernetes" width="900"></p>

The diagrams are generated by `docs/images/generate.py` (Python standard library only).

## Running with a store server (standard mode) and on Kubernetes

```sh
splicecache-server init --profile standard --layout host --dir ./deploy
cd deploy
splicecache-server check --config ./splicecache.yaml --profile local
```

`init` writes the configuration, a catalog, `store.conf`, a Compose file and
freshly generated secrets (tokens, scope secret, store password) with
owner-only access, and a `NEXT-STEPS.txt`. `check` validates files,
permissions and ports before anything starts. Then start your store server
with the generated settings, and the server:

```sh
<store server> ./store.conf                # the binary of the store server you installed
splicecache-server --config ./splicecache.yaml
splicecache-cli --credentials-file secrets/admin_token doctor --strict
splicecache-cli --credentials-file secrets/reader_token ask "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?"
```

This host layout is what was run and verified; `scripts/e2e-standard.sh`
repeats it end to end (the store server binary is named by
`SPLICECACHE_TEST_STORE_SERVER`), including a restart of both processes and a
store outage. With Docker Compose, omit `--layout host`, set the images in `.env`
(none is published, and there is deliberately no default for the store
server), and run `docker compose --profile standard up -d --wait`; this route
was not executed on the authoring host. All options:
[docs/operations/deployment.md](docs/operations/deployment.md).

**Kubernetes.** A Helm chart ([deploy/helm/splicecache](deploy/helm/splicecache/README.md))
and plain manifests for Kustomize ([deploy/kubernetes](deploy/kubernetes/README.md)).
Both were rendered (`helm lint`, `helm template`, `kubectl kustomize`) and
never installed on a cluster. More than one replica requires a store server.

## Resource limits

`resources.max_memory: auto` follows the container memory limit (90% of it)
and `cpu_threads: 0` uses the CPUs the process is allowed. Each request is
limited in question size, body size, plan size and time; each tenant and
namespace in concurrency, request rate, stored bytes and stored entries;
with a store server the tenant limits hold across all servers. A namespace at
its budget removes its least valuable entries to make room; a result that
still does not fit is returned but not stored. Every limit, and the status
code or refusal reason when it is hit:
[docs/operations/resource-limits.md](docs/operations/resource-limits.md).

## Security model

- **Roles.** `reader` asks and inspects; `operator` also previews
  invalidations, runs the doctor and may bypass the cache; `admin` also
  applies invalidations, changes sources, reloads configuration and shuts
  the server down.
- **Scopes.** Tenant, access group and namespace come from the server's
  credential record, never from the request. With a server secret they form
  the scope every key is derived from, so one scope cannot read, list or
  detect what another stored.
- **Secrets are files.** The credentials file holds digests, not tokens; the
  server refuses secret files other users can read; deleting a line
  withdraws a credential within seconds, without a restart.
- **Logs.** Question text is not kept in logs or request records unless
  `observability.log_raw_queries` is set.
- `/metrics` needs no token. TLS is switched on per listener (API
  certificate, `server.admin_tls`, `resp.tls`); keep an unencrypted 7411 or
  7412 on loopback or a private network.

Details: [docs/operations/security.md](docs/operations/security.md). To report
a vulnerability see [SECURITY.md](SECURITY.md).

## Verifying model prefix reuse

In full mode results may come from a model engine that speaks the
chat-completions format, and the engine must reuse the computed prefix of a
prompt inside one scope and never across scopes. A flag is not evidence, so
`splicecache-cli doctor --strict` measures it on the live engine: a question
under a fresh isolation boundary, a second under the same boundary, and the
second again under another boundary. The reused-token counts must read zero,
positive, zero, with correct answers.

| Verdict | Meaning |
|---|---|
| `PASS` | reuse inside the boundary, none across it, answers correct |
| `UNKNOWN` | the engine reported neither per-request reused tokens nor prefix counters, so nothing could be concluded |
| `FAIL` | reuse on first use, no reuse inside a boundary, reuse across boundaries, a wrong answer, or an engine that accepts no isolation boundary |

In full mode the server is not ready until the verdict is `PASS`. **This check
has never been run against a real engine**: the probe was exercised only
against a scripted stand-in (T12, T13 and F10 are `NOT_RUN`).

## Measured lookup throughput

From [bench/results/lookup-throughput.md](bench/results/lookup-throughput.md):
`SPLICE.ASK` of a repeated question whose results are all stored, over the
RESP2 listener; every request re-validates the generation, the source
revisions and every entry behind the answer. Demo mode (in-process store),
Linux x86-64, 20 logical CPUs; load generator (`bench/respbench`) on the same
machine over loopback; 522-byte reply; 400,000 requests per run; median of 5.

| Connections | Pipeline | Requests/s | p50 (ms) | p99 (ms) |
|---:|---:|---:|---:|---:|
| 1 | 1 | 92,842 | 0.008 | 0.030 |
| 10 | 1 | 414,178 | 0.022 | 0.056 |
| 50 | 1 | 957,448 | 0.035 | 0.239 |
| 200 | 1 | 1,456,202 | 0.104 | 0.772 |
| 50 | 16 | 5,923,974 | 0.090 | 0.865 |
| 200 | 16 | 6,106,027 | 0.322 | 3.600 |

- The load generator shared the machine with the server, so the
  high-concurrency rows are also limited by the client.
- The figures apply to the RESP2 listener on Linux with the in-process store.
  They do not apply to the HTTP interface; to the first time a question is
  asked; to a store server with `read_consistency: strict`, where every
  request confirms source revisions with the store and so costs a store round
  trip; or to platforms other than Linux, where the listener uses one
  goroutine per connection.
- Over HTTP ([bench/results/mixed-load.md](bench/results/mixed-load.md);
  2,000 requests, 8 clients) the medians were 0.23 to 0.32 ms. At full
  overlap 38 computations ran instead of 3,947, with zero failures, but
  latency did not measurably improve: the demo computation is trivial, and at
  low overlap the normal path is slightly slower. Savings with an expensive
  computation such as a model call were not measured.

## Operating it

[deployment](docs/operations/deployment.md) · [configuration](docs/operations/configuration.md) ·
[resource limits](docs/operations/resource-limits.md) · [security](docs/operations/security.md) ·
[backup and restore](docs/operations/backup-restore.md) · [incident response](docs/operations/incident-response.md) ·
[offline installation](docs/operations/offline-install.md) · [versioning](docs/operations/versioning.md) ·
[monitoring](deploy/observability/README.md)

A fully commented configuration is in
[configs/splicecache.example.yaml](configs/splicecache.example.yaml).
`observability.verify_sample_rate: N` makes one in N requests recompute the
deterministic results it reused and compare them with what was stored; a
mismatch is counted (`splicecache_reuse_verified_total`), logged, and the
freshly computed value used. The release version is in `VERSION`; compatibility
between releases is decided by separate contract versions (HTTP API `v1`,
configuration schema 1, data schema 1), see
[versioning](docs/operations/versioning.md) and [CHANGELOG.md](CHANGELOG.md).

## Repository layout

`cmd/` the two commands · `internal/` the implementation · `api/` OpenAPI
description · `configs/` reference configuration · `examples/` curl, Python,
Java, RESP and a catalog · `deploy/` Compose notes, systemd, launchd, Windows
scripts, Helm chart, Kustomize manifests, monitoring · `scripts/` build,
package, smoke and end-to-end tests, version check · `bench/` load generator,
lookup benchmark and their results · `docs/` architecture, decisions,
operations guides and the acceptance record. See also
[CONTRIBUTING.md](CONTRIBUTING.md), [ROADMAP.md](ROADMAP.md) and
[CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md).

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
