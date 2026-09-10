# Two horizons are never scored over the same period

This is one of four documents that make a buy/sell-horizon parameter sweep trustworthy; the others are `plans/done/2026_08_30-sweep-slot-accounting.md`, `plans/done/2026_08_30-sweep-recency-half-life.md` and `plans/done/2026_08_30-sweep-admission.md`.

SHIPPED 2026-08-30, all four phases. Read `plans/done/2026_08_30-sweep-pinned-span-log.md`
beside this file for the evidence and for the places this design was wrong.
The body below is the design as written, kept as the record the log refers
to; where the two disagree, the log is what was built.

## Problem statement

Every window that bounds a replay is computed FROM the horizon, so changing
the horizon silently changes what period, and what data, the arm was scored
on.

## The mechanism

Three separate places derive a span from the very parameter a sweep varies.

**1. The decision grid shrinks from the right** (`replay.go:176`):

    neededS    := lookbackS + horizonS + sellWindowS
    firstStart := allTS[0] + lookbackS
    lastStart  := allTS[len(allTS)-1] - horizonS - sellWindowS

`lastStart` moves earlier as `H + S` grows. With 24 days collected, an
`H+S = 0.5h` arm decides up to 30 minutes before the end of the data and an
`H+S = 16h` arm stops 16 hours earlier — so the arms do not merely have
different sample sizes, they are scored on different market regimes, and
the long arm never sees the most recent day at all.

`--start-ts` does not fix this. It filters cycle starts from the LEFT
(`replay.go:187`) and has no effect on `lastStart`. There is no flag that
pins the right edge of the decision grid.

**2. The item universe moves with `--end-ts`** (`db.go:146`):

    itemIDs, err = st.TopItemsByVolume(firstTS, lastTS, topN)

where `lastTS = min(coverage last, *endTS)`. Pinning `--end-ts` makes the
universe common to all arms, which is necessary; it is also lookahead —
items are selected by volume measured over the period being replayed. That
part belongs to `plans/done/2026_08_30-sweep-admission.md`; what matters here is that
`--end-ts` must be pinned or the arms do not even trade the same items.

**3. The panel has the same disease** (`panel/dataset.go:223`):

    cutoff = endTS - int64((cfg.HorizonHours+cfg.SellWindowHours)*3600)

`LoadTicks` drops any tick whose outcome window has not closed. Correct for
one configuration; wrong for a sweep, where it hands each arm a different
tick set. `panel`'s doc comment already insists on a pinned `end_ts`
because an unpinned rebuild "moved a window-3 control result by 9%". The
horizon is a second unpinned axis on the same edge, and it moves the
boundary by hours rather than minutes.

## Why "just pass the same flags" is not the fix

It is what the operator would try, and it is insufficient: `--start-ts` and
`--end-ts` can be identical across arms and `lastStart` will STILL differ,
because it is derived. The failure is silent — every arm prints a plausible
report — and it produces exactly the artefact a sweep is most likely to
believe, since short horizons systematically get more, and more recent,
data.

The fix has to make the decision grid an INPUT that the caller states and
the harness verifies, rather than an output nobody looks at.

## The change

Four phases, in this order. The `Options` collapse goes FIRST and
unconditionally: two other sweep plans need another axis on the same struct,
and four of the ten entry points it replaces turn out to be dead exports, so
doing it first means the later phases add a struct field rather than an
eleventh function.

**Phase 1 — collapse the entry points.** `internal/backtest` exports ten
`Run*` variants (`backtest.go:164-226`) covering the cross product of {api,
db} × {ranked, period, items} × {relative-touch, wide-grid}. Two of them —
`RunDBItems` and `RunDBRanked` — have NO caller anywhere in the repo, not in
`cmd/`, not in the package's own tests, not in `internal/experiment/panel`;
`RunRelativeTouch` and `RunWideGrid` are reachable only through the CLI's
non-period branch. Collapse the lot to one entry point:

    type Options struct {
        Source          Source
        TopN            int
        ItemIDs         []int64
        StartTS, EndTS  *int64
        LastDecisionTS  *int64
        Trace           bool
        RelativeTouch   bool
        WideGrid        bool
        RankByScore     bool   // see below
    }
    func Run(ctx context.Context, cfg *config.Config, opts Options) (*Result, error)

with the existing wrappers deleted and `cmd/flip/backtest.go`'s dispatch
ladder (`backtest.go:86-117`) replaced by one struct literal.

Two details that decide whether this is actually a no-op:

- `RankByScore` is a real parameter of `runDBWithStart`, but every
  REACHABLE exported path passes `true`. The only `false` callers are the
  fixture tests (`regen_test.go:75`, `replay_test.go:258`), and they call
  the unexported `replay` directly, so they are unaffected either way.
  Carry the field anyway rather than hardcoding `true` — `Options` is about
  to become the shared seam for two more plans, and a silently-pinned
  strategy axis on it is the same class of bug this document is about.
- `cmd/flip/backtest.go:61` rejects `--start-ts` combined with
  `--source api` and `--relative-touch`/`--wide-grid`. That guard lives at
  the CLI edge, not in the wrappers, and must survive the rewrite — the
  struct literal makes the combination expressible where the old ladder
  made it unreachable.

**Phase 2 — pin the right edge, and fail loudly.** Add a cap on the last
cycle start:

    --last-decision-ts   Do not start a cycle after this epoch-second
                         timestamp (default: as late as the data allows)

so `lastStart = min(allTS[last] - H - S, lastDecisionTS)`, and, when the
flag is given, replace the silent truncation with an error.

> Correction (see the log): the `min` and the error are mutually exclusive,
> so do NOT implement the `min`. Once the error branch exists, the pinned cap
> is always the earlier of the two and `min` never picks the derived value.
> Taken on its own the `min` is precisely the silent truncation this same
> paragraph forbids. What shipped is: refuse if the requested cap is later
> than the derived one, otherwise assign it. The plan also never considers a
> cap EARLIER than `firstStart`; that lands in the pre-existing bail-out,
> whose message blames the data's span when the data is ample, so it needed
> its own message.

If
`lastDecisionTS + H + S` exceeds the available data, the arm cannot be
scored over the period the caller asked for, and it must say so through
`InsufficientDataError` (which `cmd/flip/backtest.go:119-123` already prints
cleanly at exit 0) instead of quietly scoring a shorter one.

That inversion is the whole point. A sweep with a mis-set span should
produce a refusal from the long arms, not a plausible answer.

**Phase 3 — say what grid was actually used, and assert on the right
fields.** `Result.StartTS`/`EndTS` are ALREADY `cycleStarts[0]` and
`cycleStarts[len-1]` (`replay.go:406`) — the report has always carried the
decision grid; nothing reads it. Document them as such in `backtest.Result`
(their names read like a data range, which is how this went unnoticed), and
add three fields the sweep driver can actually check:

    // StepHours is the spacing of the decision grid, which is the BUY
    // window. Two arms with different horizons therefore have different
    // cycle counts over an identical span; that is intended -- the
    // operator re-decides when a slot frees -- but it means Cycles is not
    // a sample size that can be compared across arms.
    StepHours float64
    // LastDecisionTS is the CAP on the last cycle start: the caller's
    // --last-decision-ts if given, else the derived data limit. Unlike
    // EndTS it does not depend on where the grid's steps happen to land,
    // so it is the field two arms must agree on.
    LastDecisionTS int64
    // UniverseSize is how many items were offered to the selection loop,
    // as opposed to len(Items), which counts only the ones some cycle
    // CHOSE.
    UniverseSize int

`EndTS` alone cannot be asserted equal across arms, and an earlier draft of
this plan was wrong to ask for it. The grid is
`for t := firstStart; t <= lastStart; t += horizonS` — anchored at
`firstStart` and stepped by `H`. Pinning `lastStart` does not pin the last
grid POINT: a 0.5h arm lands within 30 minutes of the cap, a 2h arm within
two hours. `StartTS` is safe, because the sweep protocol's
`S0 = first + LookbackHours` is exactly `firstStart` and so is every arm's
first grid point; the right edge is not. So the driver asserts:

    LastDecisionTS  identical across arms
    StartTS         identical across arms
    UniverseSize    identical across arms
    EndTS           >= LastDecisionTS - StepHours*3600   (per arm)

and refuses to report if any of those fail. A comparison whose precondition
is checked in code is the only kind that survives being run six months later
by someone who forgot.

`Items` is NOT a precondition. `itemResults` is populated inside the
selection loop (`replay.go:333`), so it holds only the candidates some cycle
chose — two arms choosing different items is the thing being measured, not a
setup error. The universe is what has to match, and until `UniverseSize`
exists the driver has nothing to read it from.

**Phase 4 — pin the panel's tick set.** Give `panel.LoadTicks` an explicit
`outcomeSpanH float64` parameter instead of reading
`cfg.HorizonHours + cfg.SellWindowHours` at `dataset.go:223`. A sweep passes
the WIDEST arm's span for every arm, so all arms share one tick set; a
single-configuration caller passes its own and nothing changes. `LoadTicks`
has exactly one caller (`panel/build_test.go:17`), so the ripple is one
line. Same argument as `end_ts`: the boundary is a fact about the
comparison, not about the configuration being compared.

## The sweep protocol this enables

Given collected data `[first, last]` and arms `{(H_i, S_i)}`:

    W  = max over arms of (H_i + S_i)
    M  = slack margin, >= 1h                   (see below)
    E  = last                                  --end-ts
    L  = last - W - M                          --last-decision-ts
    A  = ceilToHour(first) + PrefilterWindowHours
    S0 = first common decision-grid point at or after
         max(first + LookbackHours, A)          --start-ts

`E` and `L` must be derived from the SAME `last`, and `M` is not optional.
An earlier draft wrote `L = last - W`, which puts the widest arm exactly on
its own derived cap with nothing to spare. That cap is not derived from the
coverage summary `last` came from: `replayWithStart` derives it from
`allTS`, the union of the 5m buckets belonging to the items actually
replayed. If no replayed item happens to carry a bucket at the global
`last_ts`, the widest arm's derived cap falls below `L` and that arm
refuses — correctly, but for a reason that looks like a bug. A margin of an
hour costs one hour of common decision grid and removes the whole class.

The two left-side lookbacks overlap. Do not add `LookbackHours` and
`PrefilterWindowHours`. Admission needs 168 complete clock hours, while
evaluation needs 24 hours before the same decision. The later bound wins.
If collection starts inside an hour, `ceilToHour(first)` drops that partial
hour. Choose `S0` on the widest arm's grid so every shorter dividing grid also
lands on it.

Every arm gets the identical triple. Every arm's `Result.StartTS` and
`LastDecisionTS` must then match exactly, its `EndTS` must sit within one
`StepHours` of the cap, and any arm that cannot honour the triple errors
instead of answering. With 24 days collected, `W = 16h` and `M = 1h`, that
leaves ~22 days of common decision grid — or ~15 days once the prefilter's
168h warm-up is also required.

## Validation

1. **Phase 1 is a strict no-op.** The `Options` collapse changes no
   behaviour: `e2e` goldens unchanged, and one pinned
   `bin/flip backtest --source db --end-ts <T> --json` byte-identical
   before and after, for BOTH sources and for the `--relative-touch`,
   `--wide-grid` and `--item-ids` paths the old wrappers covered. Two other
   plans build on this struct, so a silent behaviour change here
   invalidates their evidence too. The `--start-ts` + api +
   `--relative-touch` combination must still be rejected at the CLI edge.
2. Without `--last-decision-ts`, every existing report is byte-identical:
   the flag defaults to the current derived behaviour.
3. A deliberate over-run (`--last-decision-ts` one hour before the data
   ends, with `H+S = 4h`) exits 0 with an `InsufficientDataError` message
   naming the shortfall, and does NOT print a report.
4. Two arms `(0.5, 0.5)` and `(2, 2)` run with the same pinned triple emit
   identical `StartTS`, identical `LastDecisionTS` and identical
   `UniverseSize`, and each one's `EndTS` is within its own `StepHours` of
   the cap. Their `Cycles`, `EndTS` and `Items` all legitimately differ.
   Today the arms differ on all six; a test asserting the "today" behaviour
   is worth writing first so the diff is visible.
5. `panel` results for one unchanged configuration are identical before and
   after Phase 4.

## Risks

- **Different arms still have different cycle counts** (step = `H`), and
  their grids land on different points near both edges. That is correct
  behaviour, not a defect to normalise away, but it means the arms' noise
  levels differ. Confidence intervals must come from a block bootstrap over
  cycles, or from requiring the winner to win in a majority of disjoint
  sub-periods — the "3/3 windows" bar the 2026-08-25 mark-out entry used.
  Do not compare two single numbers.
- **Requiring the widest span costs the short arms data.** A 0.5h arm could
  have been scored on 22 more hours. It must not be: an arm scored on
  different data is not a comparison. If the cost is unacceptable, collect
  longer rather than relaxing the pin.
- **Source API selects its universe through Prefilter, not
  `TopItemsByVolume`.** `UniverseSize` therefore pins the comparison only as
  well as that path is itself pinned. Sweeps should run `--source db`; the
  assertion will not save an API-sourced one.
- Phase 1 is a refactor of shipped API with no behaviour change; it must be
  validated as a strict no-op (`e2e` goldens unchanged) before either of
  the sweep plans builds on it.
