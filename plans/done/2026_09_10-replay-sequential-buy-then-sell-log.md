# Log — sequential buy-then-sell in the backtest replay

## 2026-09-10 — DONE

Implemented the whole of `plans/done/2026_09_09-replay-sequential-buy-then-sell.md` in the
order that file states: `PLAN.md` §6 first, then code, then tests, then
fixtures.

### What changed

`PLAN.md` §6's "Canonical cross-cycle resource policy" is rewritten. It now
leads with "a trade buys, then sells, and never both at once", states the
sell offer as opening at the buy's close in the slot the buy released, and
replaces the rejected-alternatives paragraph. That paragraph previously
rejected "cancelling the unbought remainder on the first partial sale" as
though it were the alternative to partial selling; it now rejects three
things by name — partial selling (with the two reasons it lost), remainder
cancellation (which this is not), and the abstract "one strategy slot"
(which now agrees with the concrete accounting by construction).

`internal/backtest/replay_events.go`:

- `replayState.waiting`, `replayTrade.sellReadyTS` and `placeWaitingSells`
  are gone, along with both `drainThrough` sweep calls.
- `evBuyFill` only records units.
- `evBuyClose` calls `placeSell(tr, ev.ts)` directly once `CloseBuy`
  succeeds and `finalBought == 0` has not fired. `OpenSell`'s `!ok` branch
  is kept as an internal-error return.
- `prioFill` / `prioClose` are unchanged and still load-bearing: a buy that
  completes in a bucket must be credited that bucket's units before its sell
  offer is placed for them. `ordBuyFill` / `ordSellFill` are kept as the
  plan asked, with a comment saying they now order events one trade cannot
  produce.
- `evSellClose` reads its leftover from `CloseSell`'s `unsold` return
  instead of recomputing `tr.bought - tr.sold`. That return had been ignored
  since it was written; the plan's "do not leave two disagreeing sources for
  the same number" is settled in favour of the portfolio's.

`internal/backtest/portfolio.go`: the `Portfolio`, `SellOffer`, `OpenSell`
and `CloseSell` doc comments no longer describe a sell offer needing a slot
of its own while its buy is open. `Portfolio` stays an offer-level ledger
that will put a sell in any free slot; the trade-level pairing is stated as
`replay_events.go`'s rule, which is where it is enforced.

`internal/backtest/backtest.go`: `TraceLine.SellPlacedTS`'s comment said it
was "when a physical slot actually became available for the sell leg". It is
now the buy's close, always.

`internal/backtest/replay.go`: one stale comment about a sell that "had been
waiting" for a slot.

### Tests

`TestReplayPartialBuySellNeedsItsOwnSlot` is deleted and replaced by
`TestReplaySellWaitsForTheBuyToClose`, which runs the same market data at one
AND two slots and asserts identical sell timing — the point being that the
slot count no longer changes when a sell starts. The two-slot arm is the one
that sold early before: at +300 slot 1 is idle and the +600 ask would have
cleared 4 units.

`TestReplayAsymmetricWindowsStrandNoUnits` is the new regression pin: H=1.0h,
S=0.5h, one tick, two slots, a 10-unit order that fills 1 unit at +300 and
its remaining 9 at its +3600 deadline.

`evCfgWindows` and `evGridOneTick` are new helpers; `evCfg` and `evGrid` are
untouched, so every case pinned against 30/30 minutes and the two-tick grid
still reads against the same values.

**Confirmed failing before the fix.** Both new tests were run against
`HEAD`'s `replay_events.go` with the new test file in place. The asymmetric
case reproduced the plan's stated reference failure exactly:

    sell placed: got 1800000300, want 1800003600 (the buy's completion)
    outcome: bought 10 sold 1, want 10/10
    disposed of 1 units (1 sold + 0 marked + 0 unresolved) but bought 10
    account does not reconcile: free 999108 + reserved 0 = 999108,
      but start 1000000 + pnl 8 = 1000008 (diff -900)

with `status="sold"` and a nil boundary — both of which PASSED, which is
what made the defect invisible. The reconciliation assertion is `Errorf`,
not `Fatalf`, so a regression reports that whole shape rather than only its
first symptom.

`TestReplayCycleOneCommitmentBlocksCycleTwo` and
`TestReplayTerminalRoundTripReleasesForCycleTwo` pass unchanged, verified
rather than assumed. Both use `evFullBuy`, whose order completes in its first
touched bucket, so the buy closes and the sell opens in that same bucket
under either policy. `TestReplayBoundarySurfacesUnresolvedInventory` uses the
same buy and is likewise unchanged.

### Fixture: internal/backtest/testdata/replay_core_parity.json

Five targeted string replacements, no reformatting: `git diff --stat` reports
`1 insertion(+), 1 deletion(-)` on the one-line document.

`db_real_fixture` moved in exactly one field:

    max_window_ts  1787265600 -> 1787265900

One 5-minute bucket later, because a sell offer that used to open at its
buy's first fill now opens at the buy's close. No P&L, cycle, touch or
fraction figure moved.

`custom_order_short_span`:

    gp_cycle             15798 -> 15935
    gp_hour              15798 -> 15935
    total               742527 -> 748927
    max_drawdown           908 -> 0
    real_sell_touch_pct     95 -> 100
    mean_sell_frac_pct      95 -> 94
    max_window_ts   1787266200 -> 1787269500
    trace[4] cycle 1787190300 item 555  sold 48447 -> 12237  pnl 47539 -> 12237
    trace[5] cycle 1787193900 item 555  sold     0 -> 22921  pnl     0 -> 41702

The two trace deltas are -35,302 and +41,702, which sum to +6,400 — exactly
Total's move. Every other line is unchanged. `gp_cycle` and `gp_hour` are
both `748927 / 47 = 15934.62` rounded, from the same run.

Drawdown goes to zero because the only negative cash event in this case was
trace[4]'s 908-unit mark-out at -1 gp; nothing is negative now, so the
cumulative curve never declines. `real_sell_touch` reaches 100% because
trace[5]'s sell window, moved later, finds an ask it previously never saw
(sold 0 -> 22,921). `mean_sell_frac` falls a point because the same two
offers together clear a smaller share of what they hold (0.98+0.00 ->
0.25+0.55 over 21 trades = -0.88pp).

### Golden: e2e TestBacktestDBSeededAggregatesAndTrace

    GP/cycle   168019 -> 148284
    GP/hour     42004 ->  37071
    Total    1848216 -> 1631127
    Profitable cycles 36% and Max drawdown 7690: unchanged

Attributed per trade, by diffing `--trace --json` between a binary built
from `HEAD` and one built from this change on the same seeded fixture.
Selection does not change at all: the same 24 trades at the same 11 cycles in
the same order.

    cycle / item                        old pnl -> new pnl       delta
    1787193900   440 Iron ore            +1,268 ->   -11,156    -12,424
    1787193900  2347 Hammer                +266 ->       311        +45
    1787208300  2361 Adamantite bar     -47,565 ->   -74,580    -27,015
    1787208300  7946 Monkfish           -60,690 ->   +31,120    +91,810
    1787208300   440 Iron ore                 0 ->    +7,422     +7,422
    1787222700   892 Rune arrow          42,176 ->    40,700     -1,476
    1787237100 13190 Old school bond  1,069,504 ->   802,128   -267,376
    1787237100 12934 Zulrah's scales     47,434 ->    39,370     -8,064
    1787237100   558 Mind rune               48 ->        37        -11

Sum: -217,089, which is exactly Total's move. The other 15 trades are
unchanged to the gp.

Two mechanisms, in opposite directions, both visible per trade in the trace.
Six rows are the sell window moving to the buy's close: Iron ore at
1787193900 sells at 1787208300 instead of 1787201100 and clears nothing
where it cleared 3,106, while Monkfish sells at 1787222700 instead of
1787208900 and clears 4,201 where it cleared nothing. A later window is a
different window, not a worse one. The last three rows are capital timing:
each sale returns its gold later, so cycle 1787237100 has less free cash and
orders less (bond 4 -> 3 units, Zulrah's 23,717 -> 19,685, Mind rune
48 -> 37) at an unchanged profit per unit — 267,376 gp/unit on the bond is
that whole row.

The third mechanism the plan predicted did NOT appear here. One trade holding
one slot instead of two should let a fixed `n_slots` carry more trades, but
this fixture's cycles were not slot-bound at the margin, so the selection set
is identical. It does appear on real data — see below.

### Real data: the asymmetric arms

The plan's last step asks for a horizon sweep on real data, because the
asymmetric arms are the ones this repairs and they are env-gated out of the
normal suite. The gated drivers (`SWEEP_HORIZON_MATRIX_OUT`,
`SWEEP_SLOT_OUT`) could not be launched from this session — setting an
environment variable on a command is not permitted here — so the equivalent
was run directly as a throwaway in-package test against the operator's real
`data/market.db`, on the sweep's own pinned span
(start 1787500000, end 1788110100, last decision 1788092100, `--top-n 75`,
score-ranked, top-volume schedule), on three arms, before and after.

AFTER (this change):

    H=1   S=1    cycles=164 trades=750  total=11,441,701 gp/hour=69,766 slot_h=1005.3 stranded=0 diff=0
    H=1.5 S=0.5  cycles=110 trades=627  total= 7,451,330 gp/hour=45,160 slot_h= 809.7 stranded=0 diff=0
    H=0.5 S=1.5  cycles=329 trades=1128 total=13,869,008 gp/hour=84,310 slot_h=1113.0 stranded=0 diff=0

BEFORE (`HEAD`):

    H=1   S=1    cycles=164 trades=816  total=10,838,226 gp/hour=66,087 slot_h=1145.9 stranded=0      diff=0
    H=1.5 S=0.5  cycles=110 trades=229  total= 1,300,142 gp/hour= 7,880 slot_h= 204.4 stranded=522,334 diff=-9,792,635
    H=0.5 S=1.5  cycles=329 trades=1202 total=14,211,158 gp/hour=86,390 slot_h=1243.9 stranded=0      diff=0

`stranded` counts units where `sold + marked + unresolved != bought`;
`diff` is `FreeCash + ReservedCash + InventoryCostGP - (AvailableGold +
Total)`, the identity `TestReplayPortfolioReconcilesToResult` asserts.

The S < H arm was worse than "biased". It leaked 522,334 units and
9,792,635 gp — more than the whole 8,500,000 starting balance — across at
least 54 separate trades (the throwaway probe stopped naming them after the
200th trace line), every one of them reporting `unresolved=0` and a terminal
status. And because the leaked gold never came back, the portfolio starved:
that arm opened 229 trades where it now opens 627, over the same 110 cycles.
Its reported 7,880 gp/hour was not a measurement of a short sell window; it
was a measurement of an account bleeding out.

Note the direction. The plan expected a hidden strand to make short sell
windows look BETTER than they are. On real data the dominant effect was the
opposite — the leak starved the arm and made it look far worse. Both are the
same defect and neither direction was predictable, which is the argument for
removing the cause rather than reporting the symptom.

The S > H arm reconciles under both, as expected: a sell offer placed at the
buy's first fill with `S > H` cannot close before the buy does. The symmetric
arm reconciles under both too, and still moves (750 trades vs 816, +603,475
total, 140 fewer slot-hours) because sells start later and a trade now holds
one slot instead of two.

### Verification run

    go test ./internal/backtest      ok
    go test ./internal/...           ok (all packages)
    go vet ./...                     clean
    cd e2e && go test ./... -count=1 ok (36s)

`internal/estimators/simulate.go` is untouched: `SimulateFlip` keeps its
first-touch anchor and its overlapping windows, and
`internal/estimators/testdata/simulate_flip.json` did not move. Commit
`98610c7`'s causal-inventory rule in `walkSellLeg` stays; on the replay path
it is now trivially satisfied (every buy fill predates the sell window), and
`placeSell`'s comment says so and says why it is still load-bearing for
`SimulateFlip`.

No shipped recommendation changes — `flip run`, `flip web` and the scheduler
do not use `internal/backtest`. Every backtest aggregate DOES change, so any
tuning conclusion drawn from a replay before this commit should be re-checked
before it is relied on again. `plans/calibrate-queue-share-selection.md` is
the other fixture-moving plan and was BLOCKED on observation data throughout,
so nothing else was in flight and this diff is attributable on its own.

## Review follow-up (2026-09-10)

The implementation was verified independently before these changes, not just
re-read:

- The per-trade itemization was reproduced from a pre-change dump taken at
  `13b4a58` in a detached worktree, so the deltas were checked against a
  separate measurement rather than against the diff that produced them.
  `custom_order_short_span` moves exactly two trades, -35,302 and +41,702,
  summing to +6,400, which is Total's move (742,527 -> 748,927).
  `db_real_fixture` moves no P&L at all -- only `slotHours` (85.0000 ->
  74.9167) and `maxWindowTS`. Selection is identical: 46 trades before, 46
  after, same (cycle, item) keys.
- `replay_core_parity.json` is 1 insertion / 1 deletion on the one-line
  document, as required.

Two simplifications the implementation left behind, both strict no-ops:

**`drainThrough` no longer needs to group by timestamp.** The nested loop
existed so `placeWaitingSells(ts)` could sweep at the end of each group.
That call is gone, nothing happens per group, and since the heap pops in
ascending ts a flat loop applies the identical events in the identical
order. Flattened.

**The `ord` tiebreaker's stated reason was wrong.** It read as kept "because
walkSellLeg's convention is what it mirrors, and that walk is still
reachable through estimators.SimulateFlip's overlapping windows" -- but
`ord` orders events in THIS queue, and `SimulateFlip` has no events, so that
is a non-reason. Measured instead: instrumenting `eventQueue.Less` to count
the comparisons where `ord` decides gives **0** across the entire package
suite, both real-data parity fixtures included. That is structural, not
fixture luck -- `ord` is consulted only when ts, prio and seq all tie, seq
ties only within one trade, and a trade's buy fills all land at or before
its buy close while its sell fills all land strictly after it.

Kept anyway, with the rationale corrected: `Less` must be a total order for
the heap to be deterministic, and if a future policy ever reintroduces
overlapping legs this keeps that case ordered rather than arbitrary. The
comment now says it never fires today and why, so it cannot be misread as
evidence that the legs can overlap.

Re-verified after both edits: `replay_core_parity.json` byte-identical,
`go test ./internal/...` green, `go vet ./...` clean, `gofmt -l` empty, full
`e2e` module green (36.1s).
