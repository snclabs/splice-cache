# 0005 - Conditions that couple results stay in the aggregate

Status: accepted, in force for 0.1.0.

## Context

Some conditions apply to a combination of results, not to any one of them.
The acceptance scenario uses this question:

> Alpha and Beta in Seoul, one instance each, 100 hours each: what is the
> total? If the total is 30,000 won or more, apply a 10% discount.

Alpha costs 10,000 and Beta 20,000. The total is 30,000, the threshold is met,
and the answer is 27,000. The discount exists only because the two amounts
were added. A later question, "how much is one Alpha in Seoul for 100 hours?",
must be answered 10,000 - not 9,000.

The requirement: a stored result must be valid for every question that needs
that computation, regardless of what else the first question asked for.

## Options considered

**A. Distribute the coupled condition over the parts and store the parts.**
Store Alpha as 9,000 and Beta as 18,000. Not chosen. The stored Alpha result
would then be correct only in combination with Beta at exactly these
quantities, yet it would sit under a key that says "one Alpha, Seoul, 100
hours". The next question to use that key would get a wrong amount.

**B. Store the discounted total as one result of the whole question.** Not
chosen. It removes partial reuse, which is the purpose of the product, and it
ties a stored value to two source rows and a rule at once.

**C. Keep every leaf independent; express the coupling as an aggregate node
that is evaluated for each request and never stored.** Chosen.

## Decision

The planner produces, for the question above:

```mermaid
flowchart LR
  A["service_cost: alpha, seoul, 1, 6000 min (stored, 10,000)"] --> S["sum (per request, 30,000)"]
  B["service_cost: beta, seoul, 1, 6000 min (stored, 20,000)"] --> S
  S --> D["threshold_discount: threshold 30000, rate 10 (per request, 27,000)"]
```

- Leaves hold only conditions that belong to them alone: service, region,
  count, duration, and the source revision read.
- `threshold_discount` takes exactly one dependency, a total. It applies the
  rate when the total is at or above the threshold, rounding half up to the
  smallest currency unit (`compose.Apply`).
- `sum`, `each`, `each_and_total`, `rank`, `higher_and_delta`, `subtract`,
  `threshold_discount` and `evidence_compare` are registered as not cacheable.
  They are pure functions of their inputs and are computed on every request.
- A discount can be attached to a total only. Asking for a discount on a
  comparison or ranking yields a clarification (`DISCOUNT_TARGET`); a discount
  without both a threshold and a rate, or with a rate of 100% or more, yields
  `INCOMPLETE_DISCOUNT` ([0006](0006-clarify-instead-of-guess.md)).
- The response reports the discounted total, the total before the discount,
  whether the discount applied, and the items at their independent amounts.
  The discount is not redistributed over the items.

The same reasoning covers every other combination: a difference, a ranking or
a comparison is a statement about several results and is produced for the
request that asked for it.

## Consequences

Gained:

- Every stored amount is valid on its own terms and reusable by any question.
- A change to one source row cannot leave a stale combined value behind,
  because no combined value of this kind is stored.

Costs:

- Aggregates are recomputed for every request. For the registered aggregates
  this is integer arithmetic and sorting over a handful of values.
- A per-item view of a discounted total is not available from the response;
  the items are shown undiscounted.
- One aggregate is stored after all: `synthesize`, a combination written by a
  model, because a model call is expensive. It is keyed by the content
  digests of its inputs and published on condition that those inputs still
  exist unchanged, and it never outlives them. It carries no coupled
  arithmetic.
- The assembled answer of an identical repeated question may be reused as a
  whole, but only after each stored result behind it has been checked again
  ([0010](0010-assembled-answer-reuse-and-fast-path.md)).

## How it is tested

- `internal/core/accept_test.go`,
  `TestT07CoupledDiscountAndRowLevelInvalidation`: the discounted total is
  27,000 with 30,000 before the discount; the following single-service
  question returns the undiscounted 10,000 from the cache with no
  computation.
- `internal/core/scenario_test.go`, `TestT03PartialReuseAcrossRequests`:
  every step reports `aggregate_ops` = 1, that is, the combination was
  produced for that request.
- `internal/planner/parse_test.go`: `TestScenarioPlans` (shape of the
  discount plan), `TestClarifications` (`INCOMPLETE_DISCOUNT`).
