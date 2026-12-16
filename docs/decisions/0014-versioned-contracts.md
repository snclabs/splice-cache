# 0014 - One release version, several contract versions

Status: accepted, in force for 0.1.0. Only one value of every contract
version exists so far; behaviour across two different values has not been
exercised.

## Context

Operators ask one practical question about any two releases: can I move
between them, in either direction, without losing or corrupting what is
stored and without rewriting my configuration or my clients?

A single version number cannot answer it. A release may change the HTTP API
and leave stored data untouched, or change how keys are derived and leave the
API untouched. With only one number, every such change either forces a major
bump or hides in a minor one.

There is also a safety requirement specific to a cache: a result written
under one layout or one verification policy must never be read as if it had
been written under another.

## Options considered

**A. The release version alone.** Not chosen, for the reason above: it mixes
changes with different consequences, and compatibility becomes a matter of
reading release notes.

**B. A version field inside each stored record, checked on read.** Considered
and used only as a second line (a record another build cannot decode is
treated as absent). Not chosen as the primary mechanism: it relies on every
reader checking, and it does not cover derived structures such as the
candidate index.

**C. Separate version numbers per contract, declared in one place, and made
part of the identity of whatever they govern.** Chosen.

## Decision

`internal/version/version.go` is the only place a version is declared.

| Number | Value in 0.1.0 | Governs | How it is enforced |
|---|---|---|---|
| Release | `0.1.0` (stamped at build from the `VERSION` file; an unstamped build reports `0.0.0-dev`) | The build | Reported by `version`, `/v1/ping`, `/v1/info` |
| HTTP API | `v1` | Paths, request and response fields | It is the path prefix (`/v1/`, `/admin/v1/`) |
| Configuration schema | `1` | Keys and value types of the configuration file | Top-level `version:` must equal it, or the server does not start; unknown keys also stop it |
| Data schema | `1` | Layout of stored entries and of store keys | It is an input of every entry key, and the default key prefix `sc:v1` names it; entries of another schema are never found |
| Plan contract | `1` | The structured plan exchanged with planners | `plan_version` of a model-written plan must equal it, or the plan is discarded |
| Policy | `1` | The verification policy generation | Recorded on each entry and reported; nothing compares it yet |
| Index layout | `1` | Layout of the derived candidate index | It is an input of every index binding, and recorded on each embedded entry; a rebuild embeds again what differs |

Besides these, each registered operation has its own version, which is an
input of the keys of its results, and the catalog carries a catalog version
and a lexicon version, which are reported.

The release version follows semantic versioning; which change moves which
number, the upgrade and rollback rules, and the compatibility table per
release are maintained in
[`../operations/versioning.md`](../operations/versioning.md).

## Consequences

Gained:

- "Can these two releases share a store?" is answered by comparing three
  numbers (data schema, policy, index layout); "do they accept the same
  configuration file?" by one.
- Incompatible data is not converted and not misread: because the data
  schema is part of the key, a build simply does not find what another
  schema wrote. The cache starts cold, which is always safe.
- A rollback needs no special tool: the older build ignores what the newer
  one wrote.

Costs and limits:

- **A change of the data schema, an operation version or the index layout
  empties the cache in effect.** Old entries stay in the store, unreachable,
  until they expire or the namespace is given a new generation.
- **More numbers to keep right.** Forgetting to raise an operation's version
  after changing what it computes would let old results answer for the new
  computation. Nothing detects that automatically; sampled re-verification
  ([0010](0010-assembled-answer-reuse-and-fast-path.md)) would notice it for
  deterministic operations if it is switched on.
- **The policy version is recorded, not enforced.** A future policy change
  has to add the comparison.
- **Only one value of each number exists.** Serving two API generations side
  by side, running two data schemas against one store, and upgrading or
  rolling back between releases have not been exercised.
- The configuration schema is strict: a file for another schema, or with an
  unknown key, stops the server at start. It never falls back to defaults.

## How it is tested

- `internal/config/config_test.go`: `TestEverythingWrongIsReportedAtOnce`
  and `TestModeRules` (invalid configuration is refused with every problem
  listed), `TestDefaultsAreDemo`.
- `internal/core/accept_test.go`:
  `TestModelPlanIsValidatedAgainstTheQuestion` (model-written plans pass
  through plan validation), `TestT13ModelBoundResultsAndTokenAccounting`
  (another model or prompt revision is another key),
  `TestT06SemanticCandidatesAreVerified` (index dropped and rebuilt).
- `internal/core/remote_test.go`:
  `TestT14RestoreDoesNotResurrectInvalidatedEntries` (a new scope generation
  starts empty).
- `/v1/info` returns every number; the captured example in
  `../../api/openapi.yaml` shows them for 0.1.0.
- Not tested, because it cannot be yet: any behaviour across two different
  values of a contract version.
