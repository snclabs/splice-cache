# Acceptance record — SpliceCache 0.1.0

Every row says what was run, on what, and what came out. `PASS` means the
check was executed and met its criterion. `NOT_RUN` means it was not executed
in a real environment; a check that only passed against a stand-in is
`NOT_RUN` for the real environment, and says so.

- Date: 2026-12-17 (KST)
- Host: Linux x86-64 (kernel 7.0), 20 logical CPUs, Intel Core i7-13645HX
- Toolchain: Go 1.27.5, no third-party modules (`go list -m all` lists only this module)
- Store server for the remote-store tests: a real key-value server speaking
  RESP2, started and stopped by the tests themselves
- Model engine: none available on this host. Everything that needs one is `NOT_RUN`.

## Reproduce

```bash
# unit and acceptance tests, including the remote-store ones
SPLICECACHE_TEST_STORE_SERVER=/path/to/store-server \
SPLICECACHE_TEST_STORE_URL=resp://127.0.0.1:6379/0 go test -count=1 ./...

sh scripts/build.sh && sh scripts/smoke.sh dist/host      # demo package, real binaries
SPLICECACHE_TEST_STORE_SERVER=/path/to/store-server sh scripts/e2e-standard.sh   # standard profile
SPLICECACHE_TEST_STORE_SERVER=/path/to/store-server sh scripts/e2e-two-servers.sh # two server processes
go run ./bench/respbench -addr 127.0.0.1:7411             # lookup throughput
go run ./bench/loadgen -token-file <admin token file>     # mixed load
```

A separate run of 10,000 generated cases (answers, clarifications, change
sequences, concurrency, isolation, wire inputs, request bodies, a real store
server, configuration files) finished with 0 failures: [`scenarios.md`](scenarios.md).

Logs of the runs recorded here: `go-test.log`, `smoke-linux.log`,
`e2e-standard.log`, `cross-build.log` in this directory, and
`bench/results/`.

## Acceptance tests

| ID | Result | What was executed | Evidence |
|---|---|---|---|
| T01 | **PASS** on Linux x86-64. **NOT_RUN** on Windows and macOS (binaries cross-compile for both; none was executed) | Demo package with the real binaries: start, `PONG`, Korean questions, shutdown, restart on the same port, second server on a busy port refused with a message naming the port. Also run from a directory with spaces and Korean characters in its path | `scripts/smoke.sh` (10 checks), `smoke-linux.log`; `TestPortConflictIsExplained` |
| T02 | **PASS** | Same question over HTTP and RESP2 under the same credential: same answer, same namespace refusal; commands outside the six accepted ones refused with an explicit error; unauthenticated RESP2 limited to `AUTH`/`PING`/`QUIT`; the CLI is an HTTP client of the same API | `TestT02SameAnswerOnEveryInterface` |
| T03 | **PASS** | Scenario A–D from an empty cache with the whole-answer cache off: cost function ran 2, 1, 0, 1 times; amounts 30,000 / 20,000 / 50,000 / 35,000; four independent entries stored | `TestT03PartialReuseAcrossRequests`; smoke checks 2–4 |
| T04 | **PASS** with the built-in extractor. **NOT_RUN** with model-based extraction | Evidence from two documents reused, only the third document read; quotes are verbatim passages about the cause; editing one document invalidates only its evidence | `TestT04EvidencePerDocument` |
| T05 | **PASS** | "each" vs "together", exclusion, region change, 100 h vs 150 h, subtraction direction, follow-up without context: no condition leaked, one clarifying question where needed, nothing stored for an unanswerable question | `TestT05ConditionVariants`, `TestFollowUpInheritsConfirmedConditionsOnly`, `internal/planner` tests |
| T06 | **PASS** for the mechanism with the built-in lexical embedder. **NOT_RUN** with an embedding service | Exact key differs; a re-worded question is found by similarity and reused; "cause" vs "effect", another Latin-named subject and another Korean subject word are rejected with the reason recorded; a candidate never crosses documents. The test lowers `semantic.min_similarity` to 0.55, because the built-in embedder scores this re-wording below the default 0.82; it recognises re-wording, not synonyms, so this does not demonstrate synonym-level matching. The condition check also requires the remaining content words to match, so it refuses synonym-level re-wording by design | `TestT06SemanticCandidatesAreVerified`, `TestSimilarWordingWithAnotherSubjectIsNotReused` |
| T07 | **PASS** | Discounted total 27,000, later single request 10,000 from cache; one price row changed to 120: A 32,000, B difference 18,000, C 50,000 untouched, the unrelated service never recomputed | `TestT07CoupledDiscountAndRowLevelInvalidation` |
| T08 | **PASS** | A computation held while its source row changed: late publish refused (`source_changed`), answer re-evaluated on the new revision, unrelated entries still hit, preview issued before the change refused (`PLAN_STALE`) | `TestT08LateResultIsNotPublished`, `TestInvalidationPreviewThenApply` |
| T09 | **PASS** against a real store server | Two entries with different lifetimes; application and store both stopped and started: valid entry hit with an unchanged deadline, entry that expired during the outage missed. Hard kill of the store (`appendfsync everysec`): 0 of 60 entries lost. This was a process kill; a host crash or power loss was not tested and can lose about the last second | `TestT09RestartKeepsValidEntries`, `TestT09CrashLossIsReported`, `e2e-standard.log` |
| T10 | **PASS** against a real store server: two server instances in one test process, and two separate server processes | In-process: 20 simultaneous requests for one key across two servers: 1 computation, 19 joined; owner stopped: the other server took over after roughly the lease time (lease 400 ms) and the stopped owner's late result was refused (`lease_lost`); owner alive but slow: the waiting server answered without storing. Two OS processes: 20 simultaneous requests over both computed the result once, and a price changed through one was seen by the other (`scripts/e2e-two-servers.sh`, `e2e-two-servers.log`) | `TestT10TwoServersComputeOnce`, `TestT10OwnerFailureIsTakenOver`, `TestSlowOwnerDoesNotFailOthers`, `TestT10ConcurrentRequestsComputeOnce`, `scripts/e2e-two-servers.sh` |
| T11 | **PASS** | Other tenant, other access group, ungranted namespace, credential withdrawn mid-request, fabricated evidence: no result, candidate, statistic, explanation or entry crossed a scope; the unverifiable result was not stored | `TestT11Isolation`, `TestUnverifiableEvidenceIsNeverStored`, `TestStoreContract` |
| T12 | **NOT_RUN** | Needs a real model engine with prefix reuse. The probe (first use, same boundary, other boundary: reused tokens 0, positive, 0) is implemented and exercised only against a scripted stand-in. Run on a host with an engine: `splicecache-cli doctor --strict` | — |
| T13 | **NOT_RUN** for a real engine | Against the scripted stand-in only: a changed model revision or prompt revision is not reused; missing reused-token figures are reported as `unknown`, never as zero | `TestT13ModelBoundResultsAndTokenAccounting`, `TestDoctorReportsWhatItObserved` |
| T14 | **PASS** | Entry and byte budgets held; candidate index dropped and rebuilt with answers unchanged; store backup restored into a new volume: an invalidated result did not come back after the documented new-generation step | `TestT14CapacityLimits`, `TestT06SemanticCandidatesAreVerified` (rebuild), `TestT14RestoreDoesNotResurrectInvalidatedEntries` |
| T15 | **PASS** | Cancellation and timeout stored nothing; stream events in order with the answer only in `final`; error stream ends with `error`; invalid configuration on disk left the running one unchanged; withdrawn credential stopped working; shutdown refused new work and closed the listener | `TestT15CancellationStoresNothing`, `TestT15StreamingReloadAndShutdown` |
| T16 | **PASS** for the measurement being run and reported in full. No latency saving was observed | Five overlap levels, bypass against normal, five repetitions each, zero failures. Computations fell from 3,947 to 38 at full overlap; latency did not improve because the demo computation is trivial, and the normal path is slightly slower with no overlap | `bench/results/mixed-load.md` |

Also verified, beyond the numbered tests:

- A stored result that no longer matches its recomputation is detected by
  sampled verification, removed and never returned
  (`TestSampledVerificationCatchesAWrongStoredResult`).
- The per-thread fast path returns the same answer as the full path and
  declines after a source change, eviction, namespace invalidation or expiry
  (`TestLocalFastPathMatchesFullPath`).
- The standard profile end to end with the real binaries: generate, check,
  start, doctor, ask, stop both, start both, reuse, store outage, recovery
  (`scripts/e2e-standard.sh`, 12 checks).
- Generated deployment directories are accepted by the server, keep existing
  files, and are checked before start (`internal/scaffold` tests).
- Sampled verification keeps its rate of one in N whether requests are
  answered on the fast path or the full path
  (`TestSamplingRateHoldsAcrossBothPaths`).
- A request that joined a computation is not failed by the leading request
  being cancelled (`TestJoinerSurvivesACancelledLeader`).
- Ownership of a computation is renewed while it runs, so a computation longer
  than the lease is still stored (`TestLeaseIsRenewedDuringALongComputation`,
  real store server).
- A namespace at its budget on the remote store makes room for new results
  instead of refusing them (`TestRemoteStoreMakesRoomWithinItsBudget`, real
  store server; `TestStoreContract`).

## Features

| ID | Status | Source |
|---|---|---|
| F01 decomposition | Verified for the built-in rules (Korean and English). Model-written plans: validated against a stand-in only | `internal/planner` |
| F02 per-result caching | Verified | `internal/core`, `internal/cache` |
| F03 reuse across requests | Verified | `internal/core` |
| F04 semantic candidates | Mechanism verified with the built-in embedder; embedding service `NOT_RUN` | `internal/semantic`, `internal/verify` |
| F05 recompute only what missed | Verified, including duplicate suppression in and across servers | `internal/core`, `internal/cache` |
| F06 reassembly | Verified | `internal/compose` |
| F07 expiry and cleanup | Verified on both stores | `internal/store` |
| F08 dependency and consistency checks | Verified | `internal/core`, `internal/store` |
| F09 persistence and recovery | Verified against a real store server and a three-node store cluster | `internal/store/remote.go` |
| F10 model prefix reuse | **NOT_RUN** (`unverified`): implemented, never executed against a real engine | `internal/engine` |

Because F10 has no real-environment evidence, this build is not a completed
"full" release. Demo and standard modes are the verified scope.

## Lookup throughput

Measured with `go run ./bench/respbench` against a demo server on the same
machine (median of 5 runs, 522-byte reply). Full table and conditions:
`bench/results/lookup-throughput.md`.

| Connections | Pipeline | Requests/s | p50 (ms) | p99 (ms) |
|---:|---:|---:|---:|---:|
| 1 | 1 | 92,842 | 0.008 | 0.030 |
| 10 | 1 | 414,178 | 0.022 | 0.056 |
| 50 | 1 | 957,448 | 0.035 | 0.239 |
| 200 | 1 | 1,456,202 | 0.104 | 0.772 |
| 50 | 16 | 5,923,974 | 0.090 | 0.865 |
| 200 | 16 | 6,106,027 | 0.322 | 3.600 |

What this does and does not show:

- The request is a repeated question whose results are all stored; the server
  re-validates them on every request and returns the assembled answer.
- In-process, one verified lookup takes about 0.3 µs on one core
  (`BenchmarkLocalLookup`).
- It applies to the RESP2 listener on Linux with the in-process store. It does
  not apply to: the HTTP interface; the first time a question is asked; a
  remote store with `read_consistency: strict`, where every request confirms
  source revisions with the store and so costs a store round trip; platforms
  other than Linux, where the listener uses one goroutine per connection.
- The load generator shared the machine with the server.

## Concurrency safety

The whole suite, including the 10,000 scenario cases and the tests against a
real store server and a three-node store cluster, ran under Go's race
detector with no race reported (`race.log`). The detector was confirmed to
work with the same toolchain by a deliberately racy test, which it caught.

```bash
CC="zig cc" CGO_ENABLED=1 go test -race ./...    # any C compiler works; Zig 0.17.1 was used here
```

## Limits and settings covered by tests

| Limit or setting | Test |
|---|---|
| `limits.max_concurrent`, `limits.queue_limit` | `TestServerQueueLimit` |
| `limits.tenant_concurrent` on one server and shared through the store | `TestTenantConcurrencyOnOneServer`, `TestTenantLimitsAreSharedAcrossServers` |
| `limits.tenant_rate_per_s`, `limits.tenant_burst`, shared through the store | `TestLimitsAndValidation`, `TestTenantLimitsAreSharedAcrossServers` |
| `resources.max_namespaces` | `TestNamespaceLimit` |
| `resources.max_connections`, `resources.idle_timeout_s` (RESP2 listener) | `TestRESPIdleTimeoutAndConnectionLimit` |
| Output back-pressure on the RESP2 listener | `TestRESPBackPressure` |
| `resources.max_memory: auto` (container and service control groups) | `TestContainerMemoryDetection`, `TestApplyResources` |
| `storage.read_consistency` (strict and bounded) | `TestReadConsistency` |
| `resp.tls`, `server.admin_tls` | `TestRESPOverTLS`, configuration tests |
| Slow owner of a computation, lease renewal and its cap | `TestSlowOwnerDoesNotFailOthers`, `TestLeaseIsRenewedDuringALongComputation` |
| Unidentified model build | `TestUnidentifiedModelBuildIsNeverCached` |
| Store cluster: routing, redirection, contract, scenario | `TestStoreContractOnCluster`, `TestClusterRedirectionIsFollowed`, `TestScenarioSequencesOnStoreCluster` |
| Declared synonyms | `TestDeclaredSynonymsAllowEquivalentWording`, `TestSynonymsRewrite`, `TestSynonymsInPolicyFile` |

## Not executed on this host

| Item | Why | How to run it |
|---|---|---|
| Container image build, `docker compose up` | Docker not installed | CI jobs; `docker build .` |
| Helm install, Kubernetes behaviour | No cluster was touched; only `helm lint`, `helm template` and `kubectl kustomize` ran | `helm install` on a test cluster, then `helm test` |
| Windows and macOS execution, PowerShell and launchd scripts | No such host | CI smoke jobs |
| GitHub Actions workflows | Never run | First push |
| Model engine tests (T12, T13, F10), GPU measurements | No engine installed | `splicecache-cli doctor --strict` on a host with an engine; workflow `gpu-acceptance` |
| Embedding-service matching (T06 real part) | No embedding service | Configure `semantic.embedder: http`, rerun the T06 questions |
| Measurements that need a model (cost, tokens, prefix reuse) | No engine | — |
