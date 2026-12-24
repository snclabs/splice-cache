# 0015 - Detect changes instead of trusting declarations; check reuse in stages

Status: accepted, not yet released. Verified by unit tests (also against a
real store server and under the race detector) and by a run of the real
binaries in demo mode on Linux x86-64 (see "Evidence" below).

## Context

Three gaps were left open in 0.1.0. Each one let a stored result stand for
a computation it does not represent, and each one depended on somebody
remembering to declare a change.

1. **Source content.** A key named every source row by its id and revision.
   Revision 1 of every row comes from the catalog file. When the file was
   edited and the server restarted in front of a remote store that outlived
   it, the edited row was still revision 1, so results computed from the old
   content were found and served. Changing the file at all needed a restart.
   In the other direction, writing a source with the content it already held
   raised its revision and threw away every result computed from it.
2. **Generation settings.** Results written by a model were keyed by the model
   build and by `inference.prompt_revision`, a label the operator had to
   change by hand. A changed prompt in the code, a changed `max_tokens`, or a
   changed engine setting reused answers generated under the old ones unless
   the label was changed too.
3. **Reuse by similarity.** A candidate found in the index was reused after
   its wording passed the condition check, it still existed and it belonged
   to the current generation. The index is derived; what it says about an
   entry was never compared with the entry, and the stored value was never
   compared with the data in force.

## Decision

**Source rows carry a content digest** (`source.Row.Digest`, a hash of the
decoded payload, so formatting and key order do not count). The digest is
recorded with every source reference of an entry, is an input of every entry
key and of every index binding, and is compared, together with the revision,
when memoized keys are reused (`keyMemo.sameRows`). A row whose content
changed without a new revision therefore has new keys: nothing computed from
the old content can be found.

**The catalog file is watched** (`catalog.watch_interval_s`, 30 seconds by
default, `0` turns it off). The watcher compares size and modification time,
then the file's SHA-256, and only parses a file that really changed. A parsed
file is put in force as a whole (`Service.ReloadCatalog`): rows that changed
are listed (`source.ChangedRows`); results computed from them are deleted in
every namespace where the catalog row was the row in force (a namespace that
stored its own revision keeps it and its results); if names or aliases
changed, memoized plans are dropped, because a plan is bound to the catalog
it was read with. A file that cannot be read or parsed leaves the catalog in
force, marks the `catalog` dependency degraded once, and is not parsed again
until it changes; going back to the file in force clears the report.

**A source write of unchanged content is not a change.** `PUT
/admin/v1/sources/{id}` compares the decoded content with the row in force
and, if equal, keeps the revision and every result (`"unchanged": true`).

**Model results are keyed by a generation fingerprint** instead of the bare
label: `<prompt_revision>+<digest>`, where the digest covers the prompt and
request layout of every model-written operation (`doc_evidence`,
`llm_answer`, `synthesize`), `max_tokens`, and the settings the engine adapter
declares (wire format, engine kind, model name, temperature). The label is
kept as the readable prefix and still forces a change when an operator wants
one. The planning prompt is not included: a plan is validated against the
question and its results are keyed by the plan's arguments. `info` reports
the fingerprint and a digest per component, so an operator can see which
component moved. The fingerprint is also an input of the engine isolation
salt.

**Reuse by similarity passes four stages**, recorded in the node report as
`checks`:

| Stage | Compares | Rejection reasons |
|---|---|---|
| similarity | the request's vector with the index, inside the partition of the request's binding | (not reported: below threshold) |
| conditions | the condition signatures of the two wordings | `numbers_differ`, `negation_differs`, `aspect_differs`, `subject_differs`, `time_differs`, `direction_differs`, `wording_differs` |
| context | the stored entry's own record with the request: operation and version, schema, arguments other than the free text, every source row (revision and content digest), model build and generation fingerprint, context document | `context_operation`, `context_schema`, `context_arguments`, `context_sources`, `context_model`, `context_document` |
| content | the stored value with its published digest, and with the operation's result checks against the rows read for this request (for evidence: every quote is in the document revision in force) | `content_digest`, `content_invalid` |

An index item whose entry fails the context stage is removed from the index.

## Options considered

- **Bump a revision on every catalog load.** Simple, but it invalidates
  everything on every restart and on every edit of an unrelated row, which
  is the coarse invalidation SpliceCache exists to avoid. Not chosen.
- **Hash the whole catalog file into every key.** Same coarseness. Not
  chosen.
- **Keep `prompt_revision` as the only key input and warn when prompts
  change.** A warning still depends on somebody acting on it. Not chosen; the
  label is kept as part of the fingerprint.
- **Run the context and content stages on exact hits as well.** An exact key
  already encodes every input of the context stage. The content stage would
  add a hash per reused entry on the hot path; sampled re-verification
  (`observability.verify_sample_rate`) covers that case instead. Not chosen.

## Consequences

- Keys now include content digests and, for model results, the fingerprint.
  Entries written by 0.1.0 are not found by this build; they age out with
  their TTL. Nothing has to be migrated. No contract version changes: the
  layout of entries gains only the optional `sources[].digest` field.
- A catalog edit is in force within `watch_interval_s` without a restart. A
  change to services, regions or aliases is picked up too, so a question
  naming a new alias is understood without a restart.
- Changing `inference.max_tokens`, or deploying a build with changed prompts,
  stops reuse of earlier model results without touching `prompt_revision`.
- New metrics: `splicecache_catalog_reloads_total{outcome}`,
  `splicecache_source_writes_total{outcome}`, and
  `splicecache_entries_removed_total{cause="catalog_changed"}`; new rejection
  reasons in `splicecache_reuse_rejected_total`.

## Evidence

Unit tests: `TestDigestFollowsContentNotFormatting`, `TestChangedRows`,
`TestCatalogFileEditIsDetected`, `TestCatalogEditLeavesStoredRevisionsAlone`,
`TestCatalogVocabularyChange`, `TestBrokenCatalogFileKeepsCatalogInForce`,
`TestRevertedCatalogFileClearsDegraded`,
`TestRestartWithEditedCatalogDoesNotReuse`,
`TestUnchangedSourceWriteKeepsResults`, `TestRemoteStoreCatalogEdit`,
`TestGenerationFingerprint`,
`TestChangedGenerationSettingIsNotReused`,
`TestSimilarReuseReportsItsStages`,
`TestContextStageRejectsAnEntryOfAnotherContext`,
`TestContentStageRejectsDamagedValues`.

Seeded scenario tests (`integrity_scenarios_test.go`, scaled with
`SPLICECACHE_SCENARIO_SCALE`), every answer checked against an oracle:

- `TestScenarioCatalogEditSequences` (three seeds, 1,500 steps each) and
  `TestScenarioCatalogEditSequencesRemote` (real store server): questions
  mixed with catalog price edits, cosmetic and alias edits, broken files,
  namespace revisions, unchanged writes, restarts, and restarts on an older
  catalog. A repeat after a change that cannot affect it must compute
  nothing.
- `TestScenarioReloadsDuringRequests`: eight goroutines through the full
  path and the fast path while the catalog flips between two versions; at
  scale 5, 25,154 answers were checked over 300 reloads, also under the race
  detector.
- `TestScenarioEvidenceReuseStaysTrueToTheDocuments`: generated evidence
  questions while documents are edited; at scale 5, 5,620 questions, 1,385
  reuses by similarity, 6,596 quotes all present in the document in force,
  and no answer different from the same run without similarity.
- `TestScenarioFingerprintPairs` (324 pairs of generation settings) and
  `TestScenarioSourceDigests` (10,000 payloads written in random ways).

The tests were checked against deliberately broken builds: leaving the
content digest out of keys, cleaning up every dependent of an edited row,
and leaving `max_tokens` out of the fingerprint each made them fail.

The real binaries were also run in standard mode, two processes sharing
one real store server: a file edit reached both without a restart and the
new price was computed once; a process restarted on a catalog that missed
the edit answered from its own catalog without reading or disturbing the
other's results. In demo mode, with a catalog file and a one-second watch
interval: an edited price was answered with the new amount without a
restart while an unedited row was still reused; a broken file left the
previous catalog in force and was reported once; restoring the file cleared
the report.

The whole test suite ran against a real store server
(`SPLICECACHE_TEST_STORE_SERVER`), and under the race detector, on Linux
x86-64. `TestRemoteStoreCatalogEdit` covers the case that motivated content
digests: a process restarted with an edited catalog in front of a store that
outlived it computes again, and a running process that reloads the catalog
removes only results computed from the old content, keeping one another
server already computed from the new content.

Not verified: the model-bound parts ran against the scripted stand-in only,
not a real engine; nothing ran on macOS or Windows.
