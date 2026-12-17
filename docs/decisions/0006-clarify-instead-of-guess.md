# 0006 - Ask one clarifying question instead of guessing

Status: accepted, in force for 0.1.0.

## Context

Questions arrive with conditions missing or readable in two ways: "Alpha and
Beta for 100 hours together", "one Alpha for 100 hours" with no region, "for a
month", "the same but without Beta" with nothing before it.

In an ordinary request-response service a wrong guess produces one wrong
answer. Here it is worse: the guessed conditions become the arguments of a
stored result, and the result is served again to later questions that state
those conditions explicitly. A guess must therefore never reach a key.

## Options considered

**A. Guess the most likely reading and answer.** Split a shared 100 hours
evenly, assume a default region, treat a month as 30 days. Not chosen: the
answer looks authoritative, the assumption is invisible, and the cache
multiplies it.

**B. Guess, answer, and flag the assumption in the response.** Not chosen as
the general rule. A caller that does not read the flag still gets a number,
and the store still gets an entry.

**C. Refuse with exactly one question to put back to the user, compute and
store nothing; allow one narrow, reported assumption.** Chosen.

## Decision

When a condition the answer depends on is missing or ambiguous, planning ends
with a clarification (`planner.Clarification`) and the request fails with
`422 NEEDS_CLARIFICATION`. The error carries one `question` in the language of
the request (Korean or English), the `missing_fields`, and a reason code in
`hint`. No leaf runs and nothing is stored.

| Reason code | Situation |
|---|---|
| `SHARED_QUANTITY` | A quantity introduced as a combined total ("합쳐서 100시간", "총 100시간") would apply to more than one item. It is not split. |
| `QUANTITY_COUNT_MISMATCH` | A list of quantities does not have as many members as there are items. |
| `UNFIXED_DURATION` | A duration without a fixed length (month, year), or one that is not a whole number of minutes. |
| `MISSING_REGION` | An item has no region. |
| `MISSING_DURATION` | An item has no duration. |
| `NO_PRIOR_CONTEXT` | The question refers back ("방금 것에서", "same as before") and there is no stored state for the conversation. |
| `AMBIGUOUS_INHERITANCE` | A follow-up adds an item, and the earlier items differ in region or duration, so it is unclear which to inherit. |
| `NOTHING_LEFT` | Exclusions removed every item. |
| `INCOMPLETE_DISCOUNT` | A discount without both threshold and rate, or with a rate of 100% or more. |
| `DISCOUNT_TARGET` | A discount attached to something that is not a total. |
| `MISSING_TOPIC` | A document question with no topic. |

Related rules:

- **Follow-ups inherit only confirmed conditions.** Conversation state is
  saved only after an answer was completed, per scope and `conversation_id`,
  for `limits.conversation_ttl_s`. A follow-up in another conversation, or
  under another tenant with the same conversation id, has nothing to inherit.
- **A quantity that names one item is not shared.** "총 100시간" with a single
  service is simply 100 hours.
- **The one assumption that is made: count = 1.** A service named without a
  count is planned as one instance. The node carries `assumed: ["count=1"]`,
  visible in `/v1/plan`, in the node reports of `/v1/ask` with
  `explain: true`, and in the request record. Because the key is derived
  after the assumption, "Alpha for 100 hours" and "one Alpha for 100 hours"
  are the same stored result.

## Consequences

Gained:

- No stored result rests on a condition the user did not state, other than
  the reported count of one.
- The caller receives a single, specific question, not a list of problems.

Costs:

- More round trips: a client must handle status 422 and present `question`.
- The rules are cautious and will sometimes ask where a person would have
  understood.
- Clarifications exist for the built-in rules in Korean and English. A
  model-written plan is not asked to clarify; it is validated against the
  question and discarded if it invents or drops a condition
  (`planner.ValidateModelPlan`).
- The count assumption is not shown in a response without `explain`, although
  a single-item answer states the count in its text.
- Over the RESP listener the question is appended to the error line; the
  reason code and field list are not transmitted (`../../api/README.md`).

## How it is tested

- `internal/planner/parse_test.go`: `TestClarifications` (one case per
  situation, including the scenario sentence with a shared 100 hours),
  `TestSingleEntityTotalIsNotShared`, `TestFollowUps`.
- `internal/core/accept_test.go`: `TestT05ConditionVariants` (four
  unanswerable questions each get status 422 with one question and store
  nothing; the omitted count is reported as `count=1`),
  `TestFollowUpInheritsConfirmedConditionsOnly` (inheritance within a
  conversation; none across conversations or tenants),
  `TestModelPlanIsValidatedAgainstTheQuestion`.
- `internal/api/api_test.go`, `TestHTTPErrorsAreStructured`: a clarification
  carries one question and the request id.
