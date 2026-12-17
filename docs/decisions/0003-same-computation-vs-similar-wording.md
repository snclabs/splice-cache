# 0003 - Telling "the same computation, worded differently" from "a different computation, worded similarly"

Status: accepted, in force for 0.1.0. The mechanism is verified with the
built-in embedder only; see "Limits".

## Context

This is the decision the whole product rests on.

A cache of computed results can be wrong in two ways:

- **False miss**: a stored result would have been correct, but it is not
  found and the computation runs again. Cost: time and money.
- **False hit**: a stored result is returned for a computation it does not
  answer. Cost: a wrong answer, delivered quickly and with confidence.

The two are not symmetric. A false miss is a performance defect; a false hit
is a correctness defect. Every choice below prefers a miss.

The difficulty is that wording is a poor guide in both directions:

| Pair | Wording | Computation |
|---|---|---|
| "one Alpha in Seoul for 100 hours" / "서울에서 알파 1대를 6,000분" | very different | the same |
| "... for 100 hours" / "... for 150 hours" | nearly identical | different |
| "why did the connection wait get longer" / "what was the effect of the connection wait getting longer" | nearly identical | different (cause against effect) |
| "why did the Alpha connection wait get longer" / "why did the Beta connection wait get longer" | one word apart | different (another subject) |
| the same question about document 1 / about document 2 | identical | different (another source) |

## Options considered

**A. One similarity threshold decides.** Embed the question, find the nearest
stored question, reuse above a threshold. Not chosen. Similarity measures how
alike two texts are, not whether the conditions that change the answer are
equal. The pairs in the lower half of the table differ in exactly one such
condition and are otherwise the same text, so any threshold low enough to
catch re-wording also accepts them. No threshold separates the two halves of
the table.

**B. Exact keys only.** Reuse only when the normalized conditions are
identical. Safe, and it is what structured operations use. Not sufficient on
its own: where a condition is free text (the topic of an evidence search, the
question put to a model), two phrasings of one topic would never share a
result.

**C. Let a model judge whether two questions are equivalent.** Not chosen for
this version. It costs a model call per candidate on the path that is supposed
to avoid model calls, its verdict is not reproducible, and demo and standard
modes must work without a model engine.

**D. Layers, each of which can only narrow: exact key first; similarity only
nominates candidates; a condition signature must match; everything that must
be equal is a partition boundary, not a comparison.** Chosen.

## Decision

```mermaid
flowchart TD
  Q[Leaf of a plan] --> N["Normalize: fold text, resolve aliases, convert units"]
  N --> K[Exact key lookup]
  K -- "found, current generation" --> R1["Reuse, reason exact"]
  K -- "not found" --> S{"Operation eligible for similarity and has free text?"}
  S -- no --> C[Compute]
  S -- yes --> P["Search only the partition of: scope, operation and version, non-text arguments, source revisions, model and prompt revision, index version, embedding model"]
  P -- "nothing at or above the threshold" --> C
  P -- "candidates, best first" --> V{"Condition signature of candidate text equals that of the request text?"}
  V -- no --> REJ["Record rejection reason, try next candidate"]
  REJ --> V
  V -- yes --> E{"Entry still stored, current generation?"}
  E -- no --> REJ
  E -- yes --> R2["Reuse, reason semantic, similarity reported"]
  V -- "no candidates left" --> C
```

### Layer 1: normalization and the exact key

Wording is reduced to typed conditions before anything is looked up
([0002](0002-keys-from-meaning-not-wording.md)). For an operation whose
conditions are all structured, the exact key is the only path. `service_cost`
is not eligible for similarity at all (`graph.Op.Semantic` is false), so "100
hours" and "150 hours" can never be confused: they are different arguments,
therefore different keys, and nothing nominates one for the other.

Layer 1 is what makes "worded differently, same computation" work for
structured questions. Similarity plays no part in it.

### Layer 2: partitions

Similarity is consulted only for `doc_evidence` and `llm_answer`, and only
after the exact key missed. The candidate index is partitioned by scope id and
by a **binding** (`bindingOf` in `internal/core/ask.go`): a hash over

- the operation name and version,
- every argument except the free text (for `doc_evidence`, the document id),
- the source ids with their revisions,
- the model revision and the prompt revision, for model-bound operations,
- the context document, when one was given,
- the index layout version, the embedding model name and a digest of the
  declared synonyms (see "Declared synonyms" below).

A search looks at exactly one partition. A candidate from another tenant,
access group or namespace, about another document, computed from another
revision of the document, produced by another model build or prompt, or
embedded by another embedding model is not rejected - it is never seen.
These conditions are not left to a comparison that could be tuned wrong.

### Layer 3: similarity nominates

The free text is embedded and compared by cosine similarity with the vectors
of the partition. At most `semantic.top_k` (default 8) candidates at or above
`semantic.min_similarity` (default 0.82) are kept, best first. Vectors of
another dimension are skipped. Being a candidate grants nothing.

### Layer 4: the condition signature

`verify.Extract` reads from a text the conditions that change an answer, and
`verify.Compatible` requires the signature of the candidate's stored text and
of the request's text to be equal, field by field:

| Field | What is read | Rejection reason when it differs |
|---|---|---|
| Numbers | every token that starts with a digit, with its unit attached (`420ms`, `18분`, `7%`), thousands separators removed | `numbers_differ` |
| Negation | whether a negation or exclusion cue is present (`않`, `아닌`, `제외`, `not`, `without`, `except`, ...) | `negation_differs` |
| Aspect | which of cause, effect, action, amount, time, method the text asks about, from cue words (`원인`/`why`, `영향`/`impact`, `조치`/`fix`, `얼마`/`how much`, `언제`/`when`, `어떻게`/`how to`, ...) | `aspect_differs` |
| Named subjects | words in Latin letters and digits that are not common words: names of systems and metrics | `subject_differs` |
| Time expressions | relative time cues (`지난주`, `this month`, `yesterday`, `quarter`, ...) | `time_differs` |
| Direction | increase against decrease cues (`증가`/`longer`/`slower`, `감소`/`shorter`/`faster`, ...) | `direction_differs` |
| Content words | every remaining word, with a trailing Korean particle removed (`대기가` and `대기` are one word), ignoring a short list of fillers that carry no condition (`알려줘`, `시간`, `please`, `the`, `about`, ...) and tokens that start with a digit; compared as a set | `wording_differs` |

Fields are compared in this order and the first difference is the reason.
Equality is exact: a signature with one extra number, name, aspect or content
word does not match.

The last row is the catch-all. A word present on one side only may be the
subject, the object or a qualifier of the question, and the rules cannot tell
which, so any such difference refuses the reuse. What a candidate may differ
in and still pass is therefore narrow: particles, filler words, word order
and repetition - and words an operator has declared equivalent.

### Declared synonyms

The strictness of the content-word rule can be relaxed in one way only: by
declaration. The policy file (`semantic.policy_file`) may hold a key
`synonyms`, a list of word groups such as `[연결, 접속]`
(`verify.Synonyms`). The first word of a group is the spelling the others
are rewritten to; a word may belong to one group only; each member must be a
single word. A list that breaks these rules (a group of one, a word in two
groups) is refused when the policy file is read, at start and on
`config reload`. A reload applies a changed list and reports it as
`semantic.synonyms` among the applied settings.

- The free text of a request is rewritten with the groups (`Rewrite`, which
  keeps a particle attached to a word) **before it is embedded** and **before
  its signature is read**; the stored text of a candidate is rewritten the
  same way before its signature is read. Equivalent wordings therefore meet
  as the same text.
- A digest of the declared groups is part of the identity of the vector space
  (`embedIdentity`), which is part of the binding. Changing the declaration
  starts new partitions: vectors made under another declaration are never
  compared with new ones.
- The exact key is not affected. It is still derived from the text as asked,
  so a declared-equivalent wording reaches the stored result through the
  candidate path (`reason: semantic`), not through the exact key.
- Nothing is inferred. Two words are equivalent only if someone wrote them
  into the file; an embedding service that considers them close changes
  nothing.

### Layer 5: the entry itself

The first candidate that passes is fetched by its key. If it is no longer
stored it is removed from the index (`candidate_gone`); if it belongs to
another generation of the namespace it is not used (`generation_changed`).
Only then is it reused, and the node reports `reason: semantic` with the
similarity.

### Every rejection is recorded

Each rejected candidate appears in the node report (`rejected`: reason,
similarity, entry id), in the request record, and in
`splicecache_reuse_rejected_total{reason}`. An operator can see why a similar
result was not used, which is what tuning needs.

## Counter-examples, as executed

From `TestT06SemanticCandidatesAreVerified` (built-in embedder, threshold
lowered to 0.55 for the test), all against one stored result for "why did the
connection wait get longer" in document 1:

| Later question | Outcome | Reason |
|---|---|---|
| the same question, re-worded | reused | `semantic`; one embedding call, no computation |
| the *effect* of the same event | computed | candidate rejected: `aspect_differs` |
| the same cause for *another named subject* | computed | candidate rejected: `subject_differs` |
| the same wording about *document 2* | computed | no candidate at all: the document is part of the partition |

After the index is dropped, no candidate is produced and answers are still
correct; after it is rebuilt from the store, exact reuse works as before.

The same four questions put to a demo server started with
`semantic.min_similarity` set to 0.55 (built-in embedder, which is
deterministic, so the figures can be reproduced) show why option A was not
chosen. The stored text is "alpha 연결 대기가 길어진 원인을" in document 1:

| Later topic | Similarity to the stored text | Outcome |
|---|---|---|
| "alpha 연결 대기 시간이 길어진 원인" (re-worded) | 0.712 | reused, `semantic` |
| "alpha 연결 대기가 길어진 영향을" (effect, not cause) | 0.810 | rejected, `aspect_differs` |
| "beta 연결 대기가 길어진 원인을" (another subject) | 0.784 | rejected, `subject_differs` |
| "alpha 접속 대기가 늘어난 원인을" (re-worded with other words) | 0.588 | rejected, `wording_differs` |
| the first topic, asked of document 2 | - | no candidate |

Both pairs that must not share a result score higher than the pair that
should. Any threshold that admits the re-wording admits them too; at the
default threshold of 0.82 none of them is a candidate, and the re-wording is
simply computed again (a false miss). The fourth row is a valid re-wording
that the content-word rule refuses: the cost of the catch-all.

The fourth row again, on a demo server with the default threshold and a
policy file that declares `[연결, 접속]` and `[길어진, 늘어난]` as synonyms
(`TestDeclaredSynonymsAllowEquivalentWording`): the request text is rewritten
to the stored wording before it is embedded, the similarity is 1, the
signatures are equal, and the stored result is reused (`reason: semantic`).
The same wording about `beta` instead of `alpha` is still computed, because
that word was not declared equivalent to anything.

A pair that differs only in a subject written in Hangul, on a demo server
with default settings (`TestSimilarWordingWithAnotherSubjectIsNotReused`):
after `doc:ops-note-1 에서 주문 서비스 응답이 느려진 원인을 알려줘` (order
service) was answered, `doc:ops-note-1 에서 결제 서비스 응답이 느려진 원인을
알려줘` (payment service) is a candidate at similarity 0.829, above the
default threshold, and is rejected with `wording_differs`. The named-subject
rule alone does not see this difference, because it reads Latin-script names
only; the content-word rule exists for such cases.

## Consequences

- Structured questions get wording-independent reuse without any statistical
  component.
- Free-text questions get reuse across re-wording, bounded by a rule that can
  be read and tested.
- The check is cheap: string scanning, no model call.

Costs and limits:

- **The signature is rule-based and strict, by design.** It is built from
  fixed cue lists in Korean and English plus the content-word rule. It
  refuses valid reuses: a question that adds an irrelevant number or system
  name, writes `100 ms` in one place and `100ms` in another, uses a cue word
  incidentally, or replaces any content word with a synonym will not match.
  That is the intended direction of error: it may refuse a valid reuse; it
  should not allow an invalid one.
- **Synonym-level re-wording is reused only for declared synonyms.** An
  embedding service can nominate a candidate that says the same thing in
  other words, but the content-word rule rejects it (`wording_differs`)
  unless the differing words were declared equivalent in the policy file.
  Without declarations, similarity widens reuse only to differences in
  particles, fillers and word order. The list is the operator's to maintain,
  and a wrong declaration (two words that are not equivalent in every
  question) allows exactly the invalid reuse this record is about.
- **The rules are still rules.** Equality of content words is a strong
  filter, not a proof of equal meaning. Particle removal is a suffix rule
  and can strip the last syllable of a word that merely ends like a
  particle; the filler list treats words such as `시간` and `time` as
  carrying no condition, so two texts that differ only in such a word pass;
  word order is ignored.
- **The built-in embedder is lexical** (hashed character n-grams and words,
  384 dimensions). It recognises re-wording that shares surface forms. It
  does not recognise synonyms. An embedding service
  (`semantic.embedder: http`) was not run.
- **Thresholds belong to an embedding model.** A similarity of 0.82 means
  something different for every model. `semantic.min_similarity` and
  `semantic.top_k` must be tuned for the model in use and then frozen;
  `semantic.policy_file` exists to keep the tuned values in one reviewed file
  together with a record of what they were tuned on. The embedding model name
  is part of the binding, so vectors of two models are never compared with
  each other.
- `semantic.require_condition_check: false` removes layer 4 and leaves the
  decision to similarity within the partition. It exists as a setting; turning
  it off gives up the property this record is about.
- The candidate index is in process memory and searched linearly within a
  partition (at most 20,000 vectors per partition).
- Sampled re-verification
  ([0010](0010-assembled-answer-reuse-and-fast-path.md)) covers deterministic
  results reused through this path: a sampled request recomputes them, and a
  difference refuses the reuse for that request while keeping the stored
  entry, which is right for the question it was stored for. Model-bound
  results are not covered.

## How it is tested

- `internal/core/accept_test.go`: `TestT06SemanticCandidatesAreVerified`
  (re-wording reused; cause against effect, another subject, another document
  not reused; index dropped and rebuilt), `TestT04EvidencePerDocument`
  (evidence is stored per document; editing one document invalidates only its
  evidence).
- `internal/core/local_test.go`:
  `TestSimilarWordingWithAnotherSubjectIsNotReused` (default threshold; a
  question about another subject written in Hangul is computed, and any
  rejection recorded is `wording_differs`).
- `internal/core/accept_test.go`:
  `TestDeclaredSynonymsAllowEquivalentWording` (a wording with declared
  synonyms is reused; without the declaration it is computed; an undeclared
  difference is still computed).
- `internal/verify/verify_test.go`: `TestSignatureConditions`,
  `TestSynonymsRewrite`.
- `internal/config/config_test.go`: `TestSemanticPolicyFile`,
  `TestSynonymsInPolicyFile`.
- Acceptance record T06: PASS for the mechanism with the built-in embedder;
  NOT_RUN with an embedding service (`../evidence/acceptance.md`).
