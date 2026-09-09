# Log: Carry backtest slots and capital across cycles

## Status: POLICY DECIDED (PLAN.md updated); implementation not started

## Scope of this pass

This plan is a large, phased, stateful event-simulation redesign (new
`internal/backtest/portfolio.go`, event-queue orchestration in
`replay.go`, extended `Outcome`/`SimulateFlip` fill events, new trace/JSON
fields, `PLAN.md` prose) that the plan itself gates behind one prerequisite:

> Before production code changes, record one deterministic canonical
> replay policy in `PLAN.md`. Do not add an operator configuration knob.
> ... the physical-slot policy must be resolved before delegation begins.

That policy decision is the highest-priority, independently-completable
unit of work in this plan and is the only thing this pass implements. The
full portfolio/event-queue redesign (§"Implementation design", §"Critical
tests") is out of scope for this pass — it is explicitly sized for a
separate, dedicated implementation effort ("recommended implementer is
`gpt-5.6-sol` at ultra effort").

## What changed

`PLAN.md` §6 (Backtest harness):

- Removed the stale, vague line "Unfilled offers carry to the next cycle or
  are cancelled per policy" — accurate to no actual behavior (the current
  replay has no cross-cycle carry at all) and not a real policy statement.
- Added a new "Canonical cross-cycle resource policy" paragraph, adopting
  the plan's recommended policy verbatim in substance:
  - A buy offer reserves one physical slot + its unspent order gold from
    placement until it completes or hits the buy deadline.
  - Partial selling is preserved: after a buy offer's first partial fill, a
    sell offer may start immediately only if another physical slot is
    free; otherwise it waits for one to open. It never borrows the still-
    open buy's own slot.
  - The buy's slot frees when that buy closes (full fill or deadline) and
    may then host a waiting sell.
  - The sell deadline (`sell_window_hours`) starts at the sell offer's
    actual placement time, not the buy's placement or completion time.
  - Acquired inventory keeps its purchase cost committed until sold or
    marked at the replay boundary; unresolved end-of-replay inventory must
    be surfaced explicitly, never silently scored at break-even.
  - Explicitly no operator config knob; explicitly rejects the two
    alternative policies the plan named (cancel-remainder-on-partial-sale,
    and an abstract "one strategy slot" that would undercount physical
    slots given `SimulateFlip` can hold a live buy and live sell open on
    the same trade simultaneously).
  - Cross-referenced to `plans/test-backtest-persistent-resources.md` (not
    yet implemented) and to `plans/test-simulate-causal-inventory.md` (the
    dependency this policy relies on and does not redefine — that plan is
    DONE per its own `-log.md`).

No other files were touched. This is a documentation-only change; it adds
no code, no tests, and no operator-facing surface.

## Why this is the right unit of work to complete now, alone

The plan's own dependency ordering and delegation note single out the
policy decision as a prerequisite gate, not a phase of the redesign itself.
Implementing the portfolio/event-queue redesign without a committed policy
recorded first is exactly what the plan says not to do ("Do not proceed
with an abstract 'one strategy slot' reservation..."; "choose that policy
in the spec and adapt the event rules and tests before implementation").
Attempting the full multi-file, multi-package redesign (new package,
extended `Outcome`, event-queue `replay.go`, trace/JSON schema, calibration
population changes, drawdown re-attribution, e2e goldens) in the same pass
as the policy decision would violate "implement only that one task."

## Verification

Documentation-only change to `PLAN.md`. Checked:

- `grep` confirms no `.go` source references the removed sentence's text
  (only the plan file itself, which quotes the old text as historical
  context for the CONFIRMED defect description — left as-is, since it
  accurately describes what PLAN.md used to say before this change).
- No code, tests, or e2e goldens were touched, so `go build`, `go vet`,
  `go test ./internal/...`, and `cd e2e && go test ./...` are unaffected by
  this change and were not re-run for it.
- Re-read the new PLAN.md paragraph against the plan source's "Required
  policy decision" section line by line to confirm every clause (slot
  reservation, gold reservation, partial-sell concurrency gating, sell
  deadline anchor, inventory cost commitment, unresolved-inventory
  surfacing, no config knob) is represented.

## Next task in this plan

Phase 1 per the plan's "Implement this in phases": add canonical fill
events and completion timestamps to `estimators.Outcome`/`SimulateFlip`
(`internal/estimators/estimators.go`, `internal/estimators/simulate.go`),
with literal-timeline tests in `simulate_flip_test.go`, preserving the
causal-inventory contract from `test-simulate-causal-inventory.md`. That
phase, and the portfolio-state and replay-orchestration phases after it,
are unimplemented and should be picked up as the next task(s) against this
plan.
