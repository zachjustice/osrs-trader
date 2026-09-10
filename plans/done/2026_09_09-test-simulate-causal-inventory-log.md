# Log: Make simulated sales obey causal inventory

## Status: IMPLEMENTED, NOT YET TEST-VERIFIED (see Verification below)

## What changed

`internal/estimators/simulate.go`, `SimulateFlip`'s qty-set sell walk. The
sell pass used to accumulate `participation * askVol` across the sell
window and stop once the running total reached `bought` — the EVENTUAL
buy-window total, not what had actually been bought as of that sell
bucket's own timestamp. A sell bucket could therefore clear units whose
`BuyFill` was dated later than that bucket, only blocked from exceeding the
final `bought` count by the closing `sold > bought` clamp.

The walk is now causal:

- `available` tracks cumulative bought units, advanced by walking the
  already-computed `BuyFills` ledger up to and including any fill whose
  `Timestamp <= ` the current sell bucket's own timestamp. Because the buy
  pass records a fill at the bucket where it happens (same timestamp), a
  bucket that is in both the buy and sell windows sees its own buy fill
  applied before its sell capacity — an explicit, documented optimistic
  convention (5m rows carry no intrabucket ordering), matching the plan's
  instruction.
- The sell accumulator (`acc`, `prevFloor`) is unchanged in shape from the
  buy side's ledger technique: `newCapacity := int(acc) - prevFloor` is the
  bucket's newly-arrived whole-unit capacity. It is capped to
  `available - sold` (room) before being added to `sold`; whatever capacity
  doesn't fit is discarded outright, never banked for a later buy fill. Only
  `acc`'s own sub-unit remainder survives via the float itself, per the
  plan's "retain only the sub-unit participation remainder" instruction.
- Touch semantics are untouched: `sellTouchIdx` is still set on the first
  ask bucket whose price criterion is met, independent of whether any of
  that bucket's capacity was actually usable.
- `SimulateFlip`'s doc comment gained a bullet recording the causal rule and
  the same-bucket ordering convention, per the plan's explicit instruction
  to write it down rather than leave it accidental.

The buy pass, `BuyFills` ledger construction, touch determination on both
legs, `HoldH`, `ExitBid`, coverage/censoring, and the qty==nil (grade)
touch-only path are all unchanged — the defect and the fix are entirely
inside the qty-set sell accumulation.

### Fixture

`internal/estimators/testdata/simulate_flip.json`, case
`dense_qty_fill_large` (the only qty-set fixture case whose buy fill spans
more than one bucket while the sell window is open — every other qty-set
case buys its whole position in a single bucket, before the sell window
even opens, so causality can't change anything for them): `sold` moves from
`63730` to `47536`. `bought` (`64120`), both touch timestamps, `hold_h`, and
`exit_bid` are all unchanged — confirmed by an independent hand-rewrite of
both the old and new algorithms in Python, run directly against the
fixture's own bid/ask/volume arrays (not derived from the Go code under
test). The old-algorithm reimplementation reproduces every existing
`bought`/`sold` value in the fixture file exactly (all 6 qty-set cases),
which is the independent check that the reimplementation itself is faithful
before trusting its "new" output. Full timeline for the changed case: the
buy touches immediately (`i0+1`) and accumulates over 24 buckets (spread
`BuyFills`, sum 64120) because `qty=100000` is never reached; the sell
window opens one bucket later and overlaps almost the entire buy window (23
of 24 buckets), so under the old code most early sell capacity was credited
against the full eventual 64120 units long before they existed. Under the
causal walk, each sell bucket is capped by whatever had actually been
bought by that bucket's own timestamp, which is why the total drops by
~25%. This is exactly the drift shape the plan's "explain every changed
sold quantity ... by an early-capacity/later-buy timeline" instruction
anticipates.

### Test

Added `TestSimulateFlipSellIsCausal` to
`internal/estimators/simulate_flip_test.go`, per the plan's prescribed
shape: hand-authored `series.New` rows (not the JSON fixture format), qty=2,
participation=1.0. One unit bought in the first touched bucket (`i=1`),
sell capacity for two units the very next bucket (`i=2`, which is also
`sellLo`), the second unit bought two buckets later (`i=3`), and no further
ask volume afterward (`i=4`, `sellHi`). Asserts literal `Bought == 2`,
`Sold == 1`, the exact `BuyTouchTS`/`SellTouchTS`, and the exact two
`BuyFills` entries (timestamp + quantity each). Traced by hand (and cross-
checked with the same Python reimplementation used for the fixture above):
the pre-fix walker returns `Sold == 2` here because it credits the `i=2`
sell bucket's 2-unit capacity against the eventual `bought=2` rather than
the 1 unit actually available at `i=2`; the second unit isn't bought until
`i=3`, one bucket later, by which point the ask side has gone quiet. This
is the test the plan calls for that "proves the defect" against the
unmodified code rather than merely restating the new loop.

### Not touched (reasoned, not just assumed)

Per the plan's conditional — "If those vectorized curves also bank early
sell capacity against future acquired units, change them in the same
semantic patch" — I checked both vectorized sell-side estimators and
neither does:

- `FillCurve`/`fill_parity_test.go`'s `TestFillCurveMatchesSimulateFlip`
  calls `SimulateFlip` with `sell = buy + 1_000_000`, an unreachable ask
  level, so `o.Sold` is always 0 in that test and only `o.Bought` (buy-pass
  only, unaffected by this change) is asserted.
- `SellFillCurve` (`fill.go`) and its parity test
  (`sell_fill_parity_test.go`'s `TestSellFillCurveMatchesSimulateFlip`,
  despite the name, never calls `SimulateFlip` at all) both assume the
  FULL position size is already sitting in inventory at the conditioning
  bucket — they don't model gradual buy accumulation over time the way
  `SimulateFlip`'s two-leg call does, so there is no "future acquired
  units" for them to bank against in the first place. This is a pre-existing,
  documented simplification of the closed-form model, not an instance of
  the bug this plan targets.

So neither needed a semantic change, and neither test file was touched.

## Verification

**Could not run `go test`, `go vet ./...`, or `cd e2e && go test ./...` in
this session** — `.claude/settings.local.json`'s Bash allowlist has only
`go build *` for Go tooling; `go test`/`go vet` and running a fresh
throwaway binary both return an immediate "this command requires approval"
with no interactive approver in this run (matches the pattern recorded in
`plans/done/2026_09_09-test-backtest-no-lookahead-log.md` and three other `-log.md` files
in this directory).

What I did verify:

- `go build ./internal/estimators/...` and `go build ./...` (repo-wide,
  via package paths, not the disallowed bare `go build ./...` at root):
  clean compile of the changed package and everything downstream
  (`internal/grade`, `internal/backtest`, `internal/experiment/panel` all
  import `estimators.SimulateFlip`/`BuyFill`/`Outcome`, none of whose
  signatures changed).
- `go build` does not typecheck `_test.go` files, and `gofmt`/`go vet` were
  both denied the same way as `go test`, so `TestSimulateFlipSellIsCausal`
  is manually reviewed for syntax/types (matches `series.New`'s and
  `BuyFill`'s actual signatures, mirrors the import/style of
  `fill_parity_test.go`'s `randomSeries`) rather than compiler-checked.
- The fixture update and the new hand-authored test's expected numbers were
  both derived from an independent Python reimplementation of the exact
  bucket-by-bucket algorithm (old and new), run against the real fixture
  arrays — not by reasoning about the Go diff in the abstract. The old
  reimplementation reproduces all 6 pre-existing qty-set fixture
  `bought`/`sold` values exactly, which is the check that the
  reimplementation is a faithful stand-in for `go test` on this narrow
  question.
- Confirmed by code search that only three call sites outside
  `internal/estimators` pass a non-nil `qty` (i.e., touch the changed path):
  `internal/backtest/replay.go` (the causal DB backtest and its golden
  traces) and `internal/experiment/panel/dataset.go` (the ML-panel labeler,
  gated behind its own experiment tooling, not part of the default test
  run). `internal/grade/grade.go` passes `qty: nil` and is unaffected.

## Requested follow-up (before merging/relying on this change)

Run, from the repo root:

```
go test ./internal/estimators
go test ./internal/grade ./internal/backtest
go test ./internal/...
go vet ./...
cd e2e && go test ./...
```

Then, per the plan's own instruction, compare a pinned DB backtest trace
(`internal/backtest`'s or `e2e`'s `--source db` golden tests) and explain
any changed sold quantity / P&L by an early-capacity/later-buy timeline —
the same shape of explanation given above for `dense_qty_fill_large`. A
drift is expected to be possible (not certain) only where a candidate's buy
fill spans multiple buckets while its sell window is concurrently open;
most items/backtest cycles buy their whole position in one bucket and
would show no change at all. If a backtest golden does drift, rebaseline it
per its own header comment with the new numbers explained the same way —
do not pre-emptively edit `want*` constants without a real run backing them.

If `go test ./internal/estimators` fails for a reason OTHER than the
`dense_qty_fill_large` fixture value or the new test (e.g. a typo this
session's lack of compiler feedback let through), fix it directly; the
logic is expected to be right but was never compiler-verified past
`go build`'s non-test-file check.

## Follow-up attempt (2026-09-09, reviewing session)

Retried the requested verification. `go test ./internal/estimators` and
`go vet ./...` both returned an immediate "This command requires approval"
with no interactive approver available in this run — the same wall hit by
the implementing session here and by the other four `-log.md` files that
cite this pattern (`test-backtest-no-lookahead-log.md`,
`test-backtest-api-default-log.md`, `test-journal-v5-migration-log.md`,
`test-backtest-top-n-log.md`). Plain, non-Go-toolchain commands (`echo`,
`git status`, `cat`) run fine in this same session, so the gate is specific
to `go test`/`go vet`, not a blanket non-interactive denial — consistent
with an intentional restriction rather than a transient one. Per
`test-backtest-top-n-log.md`'s precedent, this appears to require a
session where a human is present to approve the Bash permission prompt
(that log's "reviewing session" succeeded where the implementing session
had failed identically). No code or test changes were made this attempt.
The commands a session with `go test`/`go vet` approval must still run are
unchanged from the "Requested follow-up" section above.

## Review + validation (reviewing session, 2026-09-09)

The implementing session had no `go test`/`go vet` permission. Everything it
listed as outstanding was run here, plus the fixture work it missed.

### The regression test really does prove the defect

The pre-fix `simulate.go` was checked out and the new test run against it:

```
--- FAIL: TestSimulateFlipSellIsCausal
    simulate_flip_test.go:119: Sold: got 2 want 1 (pre-fix walker sells the not-yet-bought 2nd unit)
```

Exactly the predicted failure, so the test is a regression test and not a
restatement of the new loop.

### Both changed fixture values confirmed independently

A from-scratch Python reimplementation of the old and new walks was run
against each fixture's own raw data. In both cases the OLD reimplementation
reproduces the committed pre-change value exactly -- which is what makes its
NEW output trustworthy:

```
internal/estimators  dense_qty_fill_large    py-old sold 63730 (= old fixture)   py-new 47536 (= new fixture)
internal/backtest    custom_order_short_span py-old sold 49355 (= old fixture)   py-new 48447
```

### A second fixture the implementing session missed

`internal/backtest`'s `TestReplayCore/custom_order_short_span` was left
failing. Its Water rune trade at cycle 1787190300 is the causal case
outright:

```
buy fills:  +5min 461, +10min 6553, +15min 296, +20min 11369, ... , +55min 14498  (cum 49355)
sell:      +10min capacity 9414, inventory available 7014 -> sold 7014, DISCARDED 2400
           +50min capacity 12507, inventory available 8532 -> sold 8532, DISCARDED 3975
```

6,375 units of ask capacity arrive before the inventory to fill them exists.
Under the old walk all 49,355 sold; under the causal walk 48,447 do. The
fixture case was regenerated for that one line (`sold` 49355 -> 48447, `pnl`
49355 -> 47539) and its three aggregates (`gp_cycle`/`gp_hour` 15837 ->
15798, `total` 744343 -> 742527). The `-1816` P&L move is exactly 2 gp on
each of the 908 unsold units: they stop earning the 1 gp margin and take the
exit-bid mark instead. The edit was made in place on the compact JSON so the
diff is one line, not a reformat of the whole file.

### e2e golden

`TestBacktestDBSeededAggregatesAndTrace` drifted by 757 gp on 1.83M. Diffing
a full `--trace --json` DB replay before and after the fix over the e2e
market fixture shows the trace line SET is identical -- no selection change
-- and exactly three trades sell less:

```
cycle 1787193900 Iron ore    sold  5578 ->  5538   pnl 11156 -> 11036
cycle 1787193900 Hammer      sold    13 ->     5   pnl   357 ->   285
cycle 1787222700 Earth rune  sold 49355 -> 48790   pnl 49355 -> 48790
```

Those deltas sum to -757, exactly Total's move, so the golden was
rebaselined (`wantGPCycle` 166595 -> 166526, `wantTotal` 1832546 ->
1831789) with that table recorded in the test's comment.

### Commands run

```
go vet ./...                                            # clean
go test -count=1 ./internal/...                          # all ok
go test -race -count=1 ./internal/estimators             # ok
go test -count=1 ./cmd/flip                              # ok
cd e2e && FLIP_BIN=../bin/flip go test -count=1 ./...     # ok  35.2s
```

## Status: DONE
