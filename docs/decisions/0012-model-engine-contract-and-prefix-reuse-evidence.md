# 0012 - Model engine contract, and evidence for engine-side prefix reuse

Status: accepted as a design. **Never run against a real model engine.**
Everything below was exercised only against a scripted stand-in inside the
tests (acceptance items T12, T13 and feature F10 are NOT_RUN).

## Context

Some results need a model: answers to questions outside the built-in rules,
evidence extraction when an engine is configured, plans for compound
questions, and the synthesis of several model answers. Requirements:

1. The planner, the verifier and the assembler must not depend on which
   engine runs.
2. A result that depends on a model must not be reused after the model or the
   prompt changed.
3. Many model engines keep the computed state of a prompt prefix and reuse it
   for the next request with the same prefix. This saves time, and it is a
   channel between callers: timing reveals whether somebody else already sent
   a prefix. Reuse must therefore stay inside one scope.
4. The server must not claim that prefix reuse is working unless that was
   observed. A configuration flag saying "prefix cache: on" is a statement of
   intent, not an observation.

## Options considered

**A. Call one engine's API directly from the executor.** Not chosen: it ties
keys, accounting and tests to one product.

**B. Ignore engine-side prefix reuse** and report nothing about it. Not
chosen: operators would have no way to tell whether a large part of the
expected saving exists, and requirement 3 would be left to chance.

**C. Trust configuration**: if the setting says prefix reuse is enabled,
report it as enabled. Not chosen (requirement 4). An engine can be started
without the feature, a proxy in between can strip the field that isolates
callers, usage figures can be absent; the flag would still say "on".

**D. A narrow engine interface; model and prompt revision in keys; an
isolation salt per scope; token accounting that distinguishes "zero" from
"not reported"; and a probe that observes reuse and isolation on the live
engine.** Chosen.

## Decision

### The interface

`engine.Engine` (`internal/engine/engine.go`):

| Method | Purpose |
|---|---|
| `Name`, `Model` | Engine kind and configured model name |
| `Revision(ctx)` | Identity of the served model build |
| `Generate(ctx, Request)` | One generation; returns text, prompt and completion token counts, and - only if the engine reported it - the number of reused prompt tokens |
| `PrefixCounters(ctx)` | Engine-wide prefix reuse counters, if the engine exposes them |
| `Isolates()` | Whether the engine accepts an isolation salt |

A `Request` separates stable material (`System`, `Prefix`: instructions and a
shared document) from what varies (`Question`), so that requests about the
same document present the same leading tokens. The adapter in this version,
`engine.Chat`, speaks the chat-completions wire format over HTTP with
temperature 0. It reads the model list to derive the revision (a hash over
the model id, its root and its creation time), sends the salt only for the
engine kind that declares it accepts one, and reads the reused-token figure
of a call from the usage details of the reply. The engine's prefix counters
(`inference.metrics_url`) are read by the probe only.

### Results are keyed by model revision and prompt revision

For model-bound operations (`llm_answer`, `synthesize`, and `doc_evidence`
when an engine is configured) the entry key and the similarity binding contain
the model revision and `inference.prompt_revision`
([0002](0002-keys-from-meaning-not-wording.md)). A new model build or a new
prompt therefore finds nothing stored under the old one. The revision is
re-read from the engine at most every 60 seconds; if a re-read fails, the
last confirmed revision stays in use until the next attempt.

**An unidentified build is never cached.** If the model listing cannot be
read and no earlier answer is known, `modelRevision` reports that the build
is not identified. Keying such results by the model's name alone could mix
the results of two builds served under one name, so model-bound nodes then
get no key at all: they are not eligible, not looked up, not offered as
similar candidates and not stored, and a stored synthesis is treated the same
way. The engine is still called and the answer returned, with a note in the
response; `cache: only` fails with `CACHE_INCOMPLETE`. Caching resumes with
the first request after the build is identified. The isolation salt in that
state is derived with a fixed placeholder for the revision.

### The isolation salt

With `inference.isolate_by_scope` (default true), every call carries

    salt = first 32 hex characters of HMAC-SHA-256(server secret,
           ["engine-salt", scope id, model revision, prompt revision])

(`engine.Salt`). It changes with the tenant, access group, namespace and
policy epoch (through the scope id), with the model build and with the prompt
revision, and a client can neither supply nor predict it.

### `unknown` instead of zero

`engine.Result.CachedTokens` is meaningful only when `CachedKnown` is true.
The response reports:

| `model_cache.status` | Meaning |
|---|---|
| `unsupported` | no engine configured |
| `disabled` | `inference.prefix_cache: off` |
| `not_invoked` | no model call was made for this request (for example, everything came from the result store) |
| `hit` | every call reported a figure and the sum is positive |
| `miss` | every call reported a figure and the sum is zero |
| `unknown` | at least one call reported no figure; `cached_tokens` is null |

A missing measurement is never turned into a number.

### The probe: 0 / positive / 0

`engine.Probe` is run by the doctor (`POST /admin/v1/doctor`) and, in `full`
mode, before the server reports ready. It builds a synthetic document of 160
lines, each holding a distinct fact, under a random tag, and sends three
requests:

| Step | Salt | Question | Expected reused tokens |
|---|---|---|---|
| first use | fresh salt 1 | about line 41 | **0** - nothing can have been computed under a fresh salt |
| same boundary | salt 1 | about line 97 | **positive** - the document prefix is shared |
| other boundary | fresh salt 2 | about line 97 | **0** - the same prefix under another salt must not be reused |

The reused-token figure of each step is taken from the reply or, if absent,
from the change of the engine's prefix counter around the call.

| Verdict | When |
|---|---|
| `PASS` | 0, positive, 0, and all three answers contain the right fact |
| `FAIL` | a call failed; the engine kind accepts no salt; the first step reported reuse; the second reported none; the third reported reuse (the salt is ignored); or an answer was wrong |
| `UNKNOWN` | no figure could be obtained for a step |

`/v1/info` reports `inference.prefix_reuse` as `verified` only after a `PASS`;
otherwise `unverified`, `failed`, `disabled` or `unsupported`. In `full` mode
(`inference.prefix_cache: required`) the readiness loop runs the strict doctor
and the server stays not ready until every required check passes.

## Consequences

Gained:

- Engines are interchangeable behind one small interface.
- A changed model or prompt cannot return an old result.
- Isolation of engine-side reuse is derived from the same scope boundary as
  everything else, and is checked by observation.
- Operators see `unknown` where the engine is silent, and `verified` only
  where reuse and isolation were seen.

Costs and limits:

- **No real engine has run this.** The interface, the salt, the accounting
  and the probe passed against a stand-in that was written to behave as
  specified. Whether a given engine reports figures in the expected fields,
  honours the salt, or behaves the same behind a proxy is not known from this
  repository. `inference.prefix_reuse` is `unverified` until the doctor has
  passed on a host with an engine.
- The probe costs three generations over a long prompt each time it runs.
- The counter fallback reads engine-wide counters; other traffic on the same
  engine during the probe can distort it.
- While the build is unidentified every model-bound result is computed again
  for every request: correctness is kept at the price of the cache for those
  results. An engine that never exposes a readable model list therefore gets
  no result caching for model-bound operations.
- A build that changes is noticed at the next revision check, up to 60
  seconds later; within that time results can still be stored under the
  previous revision.
- The salt reaches the engine only for the engine kind whose adapter declares
  `Isolates`; for the other kind the probe reports `FAIL` rather than assuming
  isolation.
- Engine calls made for planning are counted separately
  (`work.planner_calls`), and their token figures are included in
  `model_cache`.

## How it is tested

All against the scripted stand-in (`scriptedEngine` in
`internal/core/accept_test.go`, marked there as a test double):

- `TestT13ModelBoundResultsAndTokenAccounting`: first call `miss` with 0
  reused tokens; a second question on the same document `hit`; a result from
  the result store `not_invoked` with null tokens; another scope gets a
  different salt and `miss`; a changed model revision and a changed prompt
  revision are not reused; an engine that reports nothing yields `unknown`
  with null tokens.
- `TestDoctorReportsWhatItObserved`: the probe passes against a reusing,
  isolating stand-in and marks the feature ready; once the stand-in stops
  reporting, the verdict becomes `UNKNOWN` and the strict doctor fails.
- `TestUnverifiableEvidenceIsNeverStored`: a quote the engine invented is
  rejected and nothing is stored.
- `TestUnidentifiedModelBuildIsNeverCached`: while the build cannot be
  identified, model-bound results are neither reused nor stored and the
  answer says so; caching resumes once the build is known.
- `TestModelPlanIsValidatedAgainstTheQuestion`: a model-written plan that
  invents a number is discarded and planning is retried.

To obtain real evidence: on a host with a model engine, run
`splicecache-cli doctor --strict` and keep its output
(`../evidence/acceptance.md`, T12).
