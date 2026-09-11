# The tool quotes a buy price the market has left behind

Read `CLAUDE.md` first. Read `docs/model.md` and the relevant ADRs for the
model. Read the
`2026-08-23` entry in `tuning/CHANGELOG.md`. That entry changed the slot
time model. This document is a different problem.

## Terms

The buy level is the price the tool tells you to bid. The tool computes it
in `cleanLevel`, in `internal/evaluate/helpers.go`.

`p_buy` is the chance that a bid at your price trades inside the buy
window. The tool computes it in `estimators.TouchStats`, in
`internal/estimators/predict.go`.

The q grid is the set of quantiles the tool prices. It tries each q and
keeps the one with the best score. See `QGrid` and `quoteAt`, in
`internal/evaluate/quote.go`.

Drift is a move in the price level over hours.

## The problem

The tool reads the past to set the buy price. It does not compare that
price to the market now. When the price rises, the tool keeps quoting the
old, lower price. It also keeps a high `p_buy`, because the old price did
trade in the past.

## The evidence, and why it is weak

An earlier read of this problem used Blood rune on 2026-08-23 as proof.
That read was wrong. Two mistakes made it look stronger than it is. Learn
both before you gather new evidence.

At 17:18 UTC the tool suggested Blood rune. It said buy at 335. It said
`p_buy` 1.00. It sized 25,000 units.

Mistake one. The check used `avg_low_price` in `data/market.db` and read
337 as the lowest bid of the hour. `avg_low_price` is the AVERAGE low price
of a 5-minute bucket. It is not the minimum. A bucket that averages 341 can
hold real trades at 335. So the bid data never showed that 335 was
unreachable. This is the same fault the prefilter had before the
`2026-08-23` change in `tuning/CHANGELOG.md`: an average hides the spread
inside its own window. That change fixed it at one hour. The same trap
waits at five minutes.

Mistake two. The check read an offer row that said 0 units filled after 60
minutes. That row was stale. The plugin lost track of the offer at 17:47
and wrote a second row for it under a new uuid. The first row froze at its
last state and never updated again. The live row shows the truth: the order
filled 18,117 units of 22,544 and was then cancelled.

So the buy at 335 did fill, and it filled most of the way. It was slow, not
unreachable. That makes it evidence for `plans/done/2026_08_25-time-to-fill.md`, not for
this document.

Treat the hypothesis below as unproven. The mechanism is real and you can
read it in the code. Nobody has yet shown it costs the operator anything.

## What already exists, and why it does not catch this

The `divergence` check compares the `/latest` snapshot against the 24 hour
`[Q05, Q95]` band. See `quoteAt` in `internal/evaluate/quote.go`. The band
covers a whole day of prices. A quote at Q10 of a market that rose one hour
ago sits well inside it. The check passes.

The `drift_guard` check tests the Theil-Sen slope of the 1 hour mids. It
drops an item when the price FALLS too fast. A falling price hurts a
position you already hold. This bug is the opposite case. A RISING bid
leaves your buy order behind. The guard does not look for that.

## A proposed direction

Give the quote an anchor in the present. Compare the proposed buy price to
a short, recent measure of the bid, for example the last 15 to 30 minutes.
Reject the quote, or re-quote it, when the buy sits below that measure by
more than noise.

Do not fix this by cutting `LookbackHours`. That window feeds `p_buy` its
sample. A short window would starve the probability and the effective
sample size with it.

Think about whether the same fault hits the sell side. A falling ask leaves
a sell order behind in the same way.

## Measure it before you change it

Do not tune first. Count the suggestions this affects.

`flip grade` holds the data. A row with status `no_fill` is a candidate.
Join it to `data/market.db` and compare the journaled `buy_price` to the
bids inside that row's own buy window. A buy price under the whole range is
the signature of this bug. Semantics 7 and semantics 8 both carry rows.

Do not compare against `avg_low_price` alone, for the reason above. It is a
bucket average and it hides the trades below it. Decide first what evidence
would prove a price was truly out of reach at 5-minute resolution. That
question is the hard part of this task.

Use the operator's own offers as a second source. `ge_offers` in
`data/journal.db` records what really happened to a real order at a real
price. Read the warning about that table in `plans/done/2026_08_25-time-to-fill.md` before
you trust its timestamps.

Report that count. It tells you if this is a rare accident or the main
reason buys do not fill.

## Constraints

Do not add a key to `internal/config`. Rule 4 says no new knobs. Put a
strategy value in a named constant, in the package that owns it.

Keep every decision auditable through `flip explain`. A new check belongs
in the check table in `Evaluate`.

Update `e2e/` in the same change.

Add an entry to `tuning/CHANGELOG.md`. State the trigger, the change, the
evidence, and the before and after numbers.

Bump `cliSemantics` in `cmd/flip/common.go` if the candidate population
changes. It is 8 now.
