# Scenario run — 10,000 generated cases

Every case is generated from a structured description, written out as a
question (or a request, a wire input, a configuration file), and checked
against an expectation that is computed from the structured description
directly — for prices, by an independent price table, never by the planner.
Generators are seeded, so any failure reproduces with the same seed.

- Date: 2026-12-17 (KST); host and toolchain as in [`acceptance.md`](acceptance.md)
- Command (store server needed for category I):

```bash
SPLICECACHE_TEST_STORE_SERVER=/path/to/store-server \
SPLICECACHE_TEST_STORE_URL=resp://127.0.0.1:6379/0 \
go test -count=1 -run TestScenario -v ./internal/...
```

- Scale: `SPLICECACHE_SCENARIO_SCALE=N` multiplies the server-side
  categories (A–E, I).

| Category | Cases | Failures | What each case does | Test |
|---|---:|---:|---|---|
| A answers | 3,000 | 0 | One generated question (Korean and English; 1–3 services; per-item or shared counts and durations in hours, minutes, days, weeks, decimals and words; per-item regions; sum, each and total, compare, rank in both directions, subtraction with direction, threshold discounts). The answer must equal the price table. | `TestScenarioAnswersMatchTheOracle` |
| B clarifications | 1,000 | 0 | A question that cannot be answered without guessing (missing region or duration, unknown region, shared quantity, unfixed duration, mismatched counts, follow-up without context, incomplete discount, no applicable rule). Exactly the expected refusal, one clarifying question, nothing stored. | `TestScenarioClarificationsStoreNothing` |
| C sequences | 2,000 | 0 | One step of a random sequence of questions, repeats, price changes, previewed invalidations, namespace invalidations, clock jumps past deadlines, sweeps and forced recomputation. Every answer — including 364 answers from the per-thread fast path — must equal the price table at that moment; 249 unchanged repeats had to compute nothing. | `TestScenarioSequencesStayCorrect` |
| D concurrency | 1,000 | 0 | One of 50 simultaneous requests drawn from 8 overlapping questions. Each answer must be right, and each batch must compute every distinct result exactly once. | `TestScenarioConcurrencyComputesEachResultOnce` |
| E isolation | 500 | 0 | A question or price change by one of four tenants / access groups, each with its own prices. Each must see only its own. | `TestScenarioTenantsStayIsolated` |
| G wire inputs | 1,000 | 0 | A valid RESP2 command with binary arguments (must round-trip exactly), a truncated one (must wait for more input) or garbage (must not crash or over-consume). | `TestScenarioWireInputs` |
| H request bodies | 500 | 0 | A request body (random JSON fields and types, malformed JSON, random bytes, oversized, wrong or missing credential) to `/v1/ask` or `/v1/plan`. Every reply must be a documented status; every failure a structured error. | `TestScenarioRequestBodies` |
| I remote sequences | 500 | 0 | Category C against a real store server. | `TestScenarioSequencesOnRemoteStore` |
| J configurations | 500 | 0 | A mutated configuration file (values, dropped, duplicated or re-indented lines, unknown keys, tabs, anchors, second documents, truncation). It must load and validate, or be refused with findings; never crash. 32 loaded, 468 refused. | `TestScenarioMutatedConfigurations` |
| **Total** | **10,000** | **0** | | |
| K cluster sequences (extra) | 500 | 0 | Category C against a three-node store cluster, then a second server on the same cluster must give the same answer. | `TestScenarioSequencesOnStoreCluster` |

## The checks can fail

`TestScenarioHarnessCatchesWrongAnswers` runs 1,000 generated questions
against a price table shifted by uneven amounts. The checks reported a wrong
answer in 756 of 758 comparable cases (the other two are tiny durations where
the shift rounds away), and every question family was generated at least 75
times. A harness that passed everything would fail this test.

## Additional run

At five times the scale (`SPLICECACHE_SCENARIO_SCALE=5`), the server-side
categories ran 40,000 cases (A 15,000, B 5,000, C 10,000, D 5,000, E 2,500,
I 2,500) with 0 failures.

## Found while preparing this run

The concurrency category is designed to catch a result computed twice: a
request that missed the store, then became the leader of the computation just
after another request had stored the same result, would compute it again.
That window was closed before the run (the leader looks the result up once
more before computing); the run then found no duplicate computation.

## Under the race detector

The same 10,000 cases (and category K) also ran under Go's race detector
with no race reported; see [`acceptance.md`](acceptance.md#concurrency-safety).

## What this does not cover

Model engines, embedding services, other operating systems and container
platforms are outside this run; see the "Not executed" table in
[`acceptance.md`](acceptance.md).
