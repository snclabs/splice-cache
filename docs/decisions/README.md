# Decision records

Each record states one choice made in SpliceCache 0.1.0: the requirement
behind it, the alternatives that were weighed and why they were not taken,
what was decided, what it costs, and which tests hold it in place. The
reasoning is derived from the code, its comments and its tests. The system as
a whole is described in [`../architecture.md`](../architecture.md).

Format of every record: **Context**, **Options considered**, **Decision**,
**Consequences** (including costs), **How it is tested**.

| No. | Decision | In one sentence |
|---|---|---|
| [0001](0001-go-standard-library-only.md) | Go with the standard library only | One static binary per target and no third-party modules; the YAML subset parser, RESP2 codec, store client and metrics output are written here. |
| [0002](0002-keys-from-meaning-not-wording.md) | Keys are derived from meaning, not from wording | Questions are normalized into typed conditions and keys are hashes of a canonical, type-tagged encoding of everything that identifies a computation. |
| [0003](0003-same-computation-vs-similar-wording.md) | Same computation or merely similar wording | Exact key first; similarity only nominates candidates inside a partition; a condition signature, including the content words, must match; equivalence of words is declared, never inferred; every rejection is recorded. |
| [0004](0004-row-level-source-revisions.md) | Row-level source revisions | Each source row has a revision that is part of every key that read it; publishing is conditional on it; a generation counter invalidates a whole namespace. |
| [0005](0005-coupled-conditions-stay-in-the-aggregate.md) | Coupled conditions stay in the aggregate | A condition on a combination (a discount on a total) is evaluated per request and never pushed into the stored parts. |
| [0006](0006-clarify-instead-of-guess.md) | Clarify instead of guessing | A missing or ambiguous condition yields one clarifying question and nothing is stored; the only assumption, a count of one, is reported. |
| [0007](0007-duplicate-suppression-and-leases.md) | One computation per key | In-process flights and store leases with fencing tokens, renewed while the computation runs; a late owner's result is refused; a waiter behind a slow owner answers without storing. |
| [0008](0008-remote-store-layout-and-atomic-publish.md) | Remote store layout and atomic publish | Hash-tagged keys per scope, explicit index structures, and one server-side script per state change; one scope is one slot, so the same layout works on a single store server and on a store cluster. |
| [0009](0009-local-tier-and-read-consistency.md) | Local tier and read consistency | Local copies of entries are safe by construction; the view of revisions is read strictly by default or within a bound on request. |
| [0010](0010-assembled-answer-reuse-and-fast-path.md) | Assembled answer reuse and the fast path | The assembled answer of an identical question is reused only after re-validating the entries behind it; statistics are batched per I/O thread; sampled re-verification bypasses the shortcut. |
| [0011](0011-resp-listener-event-loop.md) | RESP2 listener event loop | I/O threads with an event loop on Linux answer lookups in place and hand off anything that may wait. |
| [0012](0012-model-engine-contract-and-prefix-reuse-evidence.md) | Model engine contract and prefix-reuse evidence | A narrow engine interface, results keyed by model and prompt revision, a per-scope isolation salt, `unknown` instead of zero, and a probe that observes reuse. Not run against a real engine. |
| [0013](0013-resource-limits.md) | Resource limits | Limits for the process, the namespace, the tenant and the request, each refused with its own error code; tenant limits can be counted in the store and shared by all servers. |
| [0014](0014-versioned-contracts.md) | Versioned contracts | The release version is separate from the API, configuration, data schema, plan, policy and index versions. |
| [0015](0015-detected-changes-and-staged-reuse-checks.md) | Detected changes and staged reuse checks | Source rows carry a content digest that is part of every key; the catalog file is watched and reloaded; unchanged source writes change nothing; model results are keyed by a generation fingerprint; reuse by similarity passes similarity, condition, context and content stages. |

## What is verified and what is not

The records cite tests by name. Whether a test ran in a real environment or
against a stand-in is recorded in
[`../evidence/acceptance.md`](../evidence/acceptance.md). In short, for
0.1.0: everything that needs a model engine (0012, and the model-bound parts
of 0003 and 0006) ran against a scripted stand-in only; similarity matching
(0003) ran with the built-in lexical embedder only; the remote store (0007,
0008, 0009, 0013) ran against a real store server and a three-node store
cluster, with two server instances in one test process and, for 0007, also
with two separate server processes; execution was on Linux x86-64 only.
