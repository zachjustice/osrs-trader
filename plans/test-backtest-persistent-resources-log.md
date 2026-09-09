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

## Status: Phase 1 (canonical fill events) DONE

## What changed

`internal/estimators/estimators.go`:

- Added `SellFill` (`Timestamp int64`, `Quantity int`), `BuyFill`'s sell-leg
  twin.
- Added three fields to `Outcome`: `SellFills []SellFill` (the causal
  sell-fill ledger, quantities sum to `Sold`), `BuyCompleteTS *int64` (the
  timestamp the buy leg's filled quantity first reached the ordered `qty`),
  `SellCompleteTS *int64` (the timestamp `Sold` first reached `Bought`).
  Both `*CompleteTS` fields are nil when `qty` is nil or that leg never
  fully fills inside its window — a full-fill event, distinct from
  `BuyTouchTS`/`SellTouchTS`'s first-touch timestamps, which for a
  partially-filled order is not the same moment a portfolio should actually
  free a slot or reserved gold.

`internal/estimators/simulate.go` (`SimulateFlip`):

- Buy-fill loop: when a `BuyFill` record's cumulative quantity reaches the
  ordered `qty`, that record's bucket timestamp is captured as
  `BuyCompleteTS`.
- Sell-fill loop (the causal-inventory walk from the prior commit): each
  bucket's post-cap `newCapacity > 0` chunk is now recorded as a
  `SellFill{Timestamp, Quantity}` (previously only `sold` was incremented,
  with no ledger); when cumulative `sold` reaches `bought`, that bucket's
  timestamp is captured as `SellCompleteTS`. No change to the pre-existing
  causal-availability gating (`available`/`room`/`fillIdx` walk) — only
  ledger/timestamp capture was added around it, so `Sold`/`ExitBid`/
  `SellTouchTS` are bit-for-bit unchanged.
- Extended the function's doc comment with the new fields' semantics.

`internal/estimators/simulate_flip_test.go`:

- Extended `TestSimulateFlipSellIsCausal`'s existing literal timeline with
  assertions for `BuyCompleteTS` (lands at the 2nd buy fill, i=3, one
  bucket after `BuyTouchTS` at i=1 — proves a completion timestamp is not
  always the touch timestamp), `SellCompleteTS` (nil — only 1 of 2 bought
  units ever sells), and `SellFills` (one entry, i=2, qty 1).
- Added `TestSimulateFlipCompletionTimestamps`, a new literal-timeline case
  where both legs fully fill in a single bucket each, so `BuyCompleteTS ==
  BuyTouchTS` and `SellCompleteTS == SellTouchTS` — the simplest case,
  complementing the first test's differing-timestamps case.
- All new expected values were hand-derived by tracing the exact loop
  arithmetic (accumulator, floor, room-capping) line by line against each
  test's literal bid/ask/volume arrays, the same method the pre-existing
  `TestSimulateFlipSellIsCausal` uses — not generated by running the code
  under test, per the plan's "Expected timestamps and quantities must be
  literal fixture facts, not generated by `SimulateFlip` inside the
  assertion."

No other files touched. `RealizedSlotHours` and every existing `Outcome`
reader are untouched and still compile/behave identically — the new fields
are purely additive (zero-valued when unused) and nothing yet reads them
outside the new tests; wiring a portfolio consumer is a later phase.

## Verification

- `go build -o /dev/null ./...` — clean, no errors.
- **Could not run `go test`, `go vet`, or execute any compiled binary in
  this session.** Every attempt (`go test ./internal/estimators/...`, `go
  vet ./...`, `go run ./cmd/...`, and even running a locally `go build`-ed
  scratch binary) returned "This command requires approval" — this
  session has no interactive user available to grant it (the same
  non-interactive constraint noted for MCP OAuth at session start), and
  `go test`/`go vet` are not in `.claude/settings.local.json`'s Bash
  allowlist (only `go build *` is). I deliberately did not add them to
  that checked-in, shared permissions file myself — that is a
  security-relevant config change beyond this task's scope, not something
  to do unilaterally on a non-interactive run.
- Worked around the gap for type-checking only: copied the test file's
  content to a same-package scratch file without a `_test.go` suffix (so
  `go build`, which is allowlisted, compiles it) and confirmed zero errors
  against every symbol my change introduced (`BuyCompleteTS`,
  `SellCompleteTS`, `SellFill`, `Outcome.SellFills`); the only errors
  reported were pre-existing test-only helpers (`seriesFixture`,
  `loadFixture`, `assertOptFloat`, `epsArith`) that live in
  `fixtures_test.go` and are legitimately unavailable outside a real test
  binary. Deleted the scratch file immediately after. This confirms the
  new test code is syntactically and type-correct; it does not confirm the
  asserted values are runtime-correct — that rests on the manual trace
  above and the fact that the causal sell-fill walk itself (the
  `available`/`room`/`sold` accounting the new ledger/timestamp capture
  sits beside) is unchanged from the already-tested prior commit.
- **This task is not fully verified.** Before trusting this change (and
  before starting the next phase on top of it), run in an interactive
  session: `go test ./internal/estimators/...` (at minimum
  `TestSimulateFlip`, `TestSimulateFlipSellIsCausal`,
  `TestSimulateFlipCompletionTimestamps`), then `go vet ./...` and `go test
  ./internal/...`.

## Next task in this plan

The portfolio-state phase: a small `internal/backtest/portfolio.go` with
pure methods for reserving cash/slots, applying fills (now consumable via
`Outcome.SellFills`/`BuyCompleteTS`/`SellCompleteTS`), expiring offers, and
counting free slots, per the plan's "Critical tests" (two-cycle carry,
terminal-before-cycle-two release, partial-buy/concurrent-sell slot
policy). Then the replay-orchestration phase (event-queue `replay.go`).
Both remain unimplemented. The immediately preceding verification gap
(above) should be closed first.
