# 0002 - Keys are derived from meaning, not from wording

Status: accepted, in force for 0.1.0.

## Context

Two requirements pull in opposite directions:

1. Two questions that are worded differently but need the same computation
   must find the same stored result. "Alpha in Seoul, one instance, 100 hours"
   and "서울에서 알파 1대를 6,000분" are one computation.
2. Two computations that differ in anything that changes the answer must never
   share a result: another region, another count, another source revision,
   another tenant.

The identity of a result therefore has to be computed from what the
computation is, and it has to be the same on every server and after every
restart.

## Options considered

**A. Hash the question text** (after trimming and lower-casing). Not chosen.
It satisfies neither requirement for decomposed questions: the three scenario
questions share results but no text, and a single question contains several
results.

**B. Hash a generic serialization of the arguments** (for example the JSON
text of the argument map). Not chosen. Such a serialization is not canonical:
key order may vary, `100` and `100.0` are different texts for the same number,
an absent key and an explicit null can collapse, and concatenating fields
without boundaries lets `["ab"]` and `["a","b"]` collide.

**C. Normalize the question into typed conditions, then hash a canonical
encoding of everything that identifies the computation.** Chosen.

## Decision

### Normalization comes first

Before any key exists, wording is reduced to conditions:

- **Text folding** (`canon.Fold`): full-width forms become ASCII, decomposed
  Hangul is composed, letters are lower-cased, runs of white space collapse.
- **Alias lexicon** (`planner.Lexicon`, built from the catalog): every alias
  of a service, region or document resolves to one id. `알파`, `alpha` and
  `Alpha` are the id `alpha`. Aliases are matched longest first. The lexicon
  carries a version (`lexicon_version` in the catalog, reported by
  `/v1/info`).
- **Units**: durations become whole minutes. 100 hours and 6,000 minutes are
  both `minutes: 6000`. Numerals written as words (`한`, `두`, `one`, `two`)
  become numbers. A duration without a fixed length (a month, a year) is not
  converted; it leads to a clarification ([0006](0006-clarify-instead-of-guess.md)).
- **Plan normalization** (`graph.Plan.Normalize`): arguments are coerced to
  the registered types, string arguments are folded, nodes that describe the
  same computation are merged, and for operations whose dependency order
  carries no meaning the dependencies are sorted.

### The canonical encoding

`canon.Append` writes every value with a one-byte type tag and, where the size
varies, a length prefix:

| Value | Encoding |
|---|---|
| null | `n` |
| true / false | `t` / `f` |
| integer | `i` + 8 bytes, big-endian |
| whole-number float below 1e15 | as the integer (a number that passed through JSON is the same number) |
| other float | `d` + length + shortest decimal text |
| string | `s` + length + bytes |
| list | `l` + count + items in order |
| map | `m` + count + (key, value) pairs sorted by key |

Consequences of the encoding that matter for keys: a map key that is absent
and one that is present with null produce different bytes; a number and its
text differ; a list keeps its order; item boundaries survive concatenation.

### What goes into an entry key

`cache.EntryKey` hashes (SHA-256) the encoding of, in this order:

1. the scope id (tenant, access group, policy epoch and namespace under a
   keyed hash);
2. the operation name and its version;
3. the data schema version;
4. the normalized arguments;
5. the context document id, for a model answer asked with `context_ref`;
6. the source ids with the revisions that were read;
7. the content digests of the dependencies, for a stored combination;
8. the model revision and prompt revision, for model-bound operations.

### What must not go into a key

The wording, the language and the response format of the question; the
request id; the caller's id and role; the node's id, label and position in its
plan; the phrases the conditions were read from; the time. None of these
change what the computation returns. Putting any of them in would turn equal
computations into misses.

## Consequences

Gained:

- Reuse across wording, language and question shape: question B reuses the
  Alpha result of question A although the two sentences share little text.
- The same key on every server and after a restart, as long as the scope
  secret and `auth.policy_epoch` are the same.
- Isolation and invalidation fall out of the key: another scope, another
  source revision or another model build is another key.

Costs and limits:

- **The lexicon must know the entity.** A service or region that has no alias
  in the catalog is not recognised; the question then gets a clarification or
  is outside the rules. The lexicon is maintained with the catalog.
- **Free text is still text.** For `doc_evidence` the topic and for
  `llm_answer` the question are arguments, so the exact key matches only
  identical folded text. Re-worded free text is the subject of
  [0003](0003-same-computation-vs-similar-wording.md).
- **Changing what an operation computes requires raising its version**, and a
  change of the data schema version changes every key: the cache starts cold.
- **An omitted count and a count of one are the same key**, because the
  planner fills in `count: 1` before the key is derived. The assumption is
  reported ([0006](0006-clarify-instead-of-guess.md)).
- The lexicon version is reported but is not an input of the key. Keys hold
  resolved ids, so a lexicon change alters which key a phrase maps to, not
  what a stored entry means.

## How it is tested

- `internal/canon/canon_test.go`: `TestEncodingSeparatesWhatMustDiffer`
  (null against absent, number against text, list order, boundaries),
  `TestEncodingIgnoresWhatMustNotMatter` (map key order, 100 as float and as
  integer), `TestFold`, `TestMACDependsOnSecretAndValue`.
- `internal/planner/parse_test.go`: `TestScenarioPlans` (different sentences,
  Korean and English, reduce to the same conditions; 6,000 minutes equals 100
  hours).
- `internal/core/scenario_test.go`: `TestT03PartialReuseAcrossRequests`
  (computations run 2, 1, 0, 1 times over four differently worded questions).
- `internal/core/accept_test.go`: `TestT05ConditionVariants` (a question in
  minutes reuses the result stored for hours; an omitted count is reported as
  `count=1`), `TestT11Isolation` (another tenant or access group never reuses).
