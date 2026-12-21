# Estimating Grand Exchange fills from five-minute prices and manual Offers

**Start by measuring how many units fill by each deadline, including Offers
with no visible price touch.** Use the player's own timing evidence to test
a small pooled model before trying item-specific rates. Keep live `queue_share`
and [#521](https://github.com/zachjustice/quality-flipping-algorithm/issues/521) replay
assumptions fixed. One player can validate a forecast for the kinds of
Offers they repeatedly post. The data cannot reveal the GE queue or tell us
what would happen at arbitrary untried prices and sizes.

## What the October evidence changes

The [#584 audit](https://github.com/zachjustice/quality-flipping-algorithm/issues/584#issuecomment-7656855953)
through October 25 found three problems that a different global fraction
cannot resolve.

- **Invisible fills.** At 15 minutes, 128 posted buys and 225 posted sells
  had zero touched volume, more than the 123 buys and 141 sells used in the
  estimate. At four hours the audit reports mean filled fractions of
  0.32–0.46 in reconstructable zero-touch groups. Multiplying zero by any
  share still predicts zero. In a [separate check](buy-quote-trails-rising-market.md),
  the average low exceeded the bid in 44% of 3,194 matched observations of
  resting buys filling. That percentage is conditional on a fill.
- **Changing populations.** Pooled buy shares consistent with zero average
  bias fell from 0.47–0.89 at 15 minutes to 0.045–0.079 at four hours.
  These are bounds from incomplete observations, before sampling uncertainty.
  Short windows omit more zero-touch Offers and long windows omit more early
  cancellations. The bias even changes sign. Compare the same Offers across
  deadlines before attributing this pattern to queue dynamics.
- **Little direct evidence.** Only 194 of 1,536 selected four-hour buys and
  262 of 2,220 sells were posted. Of the 179 and 254 exact posted outcomes,
  only 32 and 46 respectively had evidence of resting. Posted data covered
  three weeks. Only the 480-minute tier had linked posted evidence under
  semantics 15. Sells lacked Decision links. A completed Offer tells us when it
  finished if observed closely, but little about how many more units could
  have filled. A thousand snapshots of it still represent one Offer.

## What other markets can teach us

**Trade summaries support scenarios.** Backtrader's
[`FixedBarPerc`](https://github.com/mementum/backtrader/blob/master/backtrader/fillers.py#L49-L103)
caps execution at a fraction of bar volume or the unfilled quantity, whichever
is smaller. Its `BarPointPerc` spreads volume uniformly over price levels
between the bar extremes. The [wiki's two averages](buy-quote-trails-rising-market.md)
cannot supply those extremes. Consider a buy at 99 gp. A bucket of 100 low-side
units all at 100 and one split equally between 99 and 101 both report 100 gp.
Only the latter records trades at 99. Even then we cannot tell how many units
would have reached our Offer. A volume cap gives a simulated quantity under
an assumption. It supplies no observed fill labels.

**Actual orders support time estimates.**
[Lo, MacKinlay and Zhang, §§4–6](https://web.mit.edu/Alo/www/Papers/JFE2002_Pub.pdf)
found that even individual stock transactions gave poor proxies for actual
execution times. They fit separate survival models for first fill and completion
on each side, retaining time spent waiting on cancelled orders. The distinction
matters for sizing. An Offer for 1,000 units that fills one unit immediately and
waits an hour for the rest scores perfectly on first fill.

[Hollifield et al.](https://users.nber.org/~confer/2002/micro02/slive.pdf#page=19)
modelled execution and cancellation as competing ways to leave the book.
For flip, measuring completion before the player cancels answers a question
about that player's behaviour. The chance of completion if they kept waiting
requires additional assumptions, especially if the player cancels on signs
that the market has moved away. [Young et al.](https://pmc.ncbi.nlm.nih.gov/articles/PMC7811594/)
formalize this distinction for competing events.

**Queue simulation needs depth.**
[HftBacktest](https://hftbacktest.readthedocs.io/en/latest/order_fill.html)
uses quantity at each price. Its conservative model advances an order only
on trades at its price. Another model probabilistically assigns reductions
in depth ahead of or behind it. Neither input stream exists in five-minute
averages. Borrow the practice of varying assumptions and checking replay
against real orders. Flag large Offers separately because historical replay
cannot move the market in response to the simulated order.

## Define the outcome first

For item, side, limit price, quantity `q` and information available when
quoting, forecast cumulative units `F(t)` at 15, 30, 120 and 240 minutes.
Report `P(F>0)`, `P(F=q)`, `E[F]` and time to first and last unit capped at
the deadline. For example, always filling 50 of 100 units and filling all
100 half the time have the same expected units but different chances of
freeing the Slot. Measure time to collection separately.

Keep two questions separate throughout fitting and validation.

1. **What happened under manual play?** Freeze the cumulative quantity on
   cancellation. A replacement starts another Offer linked to the same
   attempt. Count cancellation as a competing event for completion. Retain
   partial fills. This is the first forecast we can check directly.
2. **What if left at that price until the deadline?** This is the quantity
   forecast needed for fixed-window advice. A cancellation at 30 of 100
   leaves a range of 30–100 at the deadline. Show results at both extremes.
   Extrapolating from Offers left open assumes comparable Offers
   sometimes stayed open and that the recorded history explains cancellation.
   Test that assumption against a prospective sample with planned wait times.
   If the bounds change the decision, withhold the conclusion.

Use [TimingObservations](../../internal/journal/timing_evidence.go) on one
reliable clock. A change from 0 to 40 between minutes 10 and 20 puts the
first fill in that interval and the 15-minute quantity in [0,40]. Equal
endpoints fix quantity even across a gap. An open Offer last seen unfilled
at minute 10 gives only a lower bound on waiting time. Keep such observations,
including gaps and uncertain terminal times. Never interpolate fills or
assign the whole change to login time.

## Four approaches, in order of usefulness

### 1. Keep the share audit as a diagnostic

[calibrate-fill](../../internal/calibrate/calibrate.go) compares the observed
fraction with `min(1, c V / q)`. V sums low volume where average low ≤ bid,
or high volume where average high ≥ ask, in complete five-minute buckets
wholly inside exposure. Require full collection coverage. Distinguish a
missing bucket from no trades and from trades whose average missed the
limit. An off-grid 15-minute Offer contributes only ten minutes of complete
buckets. Report boundary-aligned and off-grid results separately.

One player can expose bias this way now. Repeat the existing selected-cohort
audit for [#432](https://github.com/zachjustice/quality-flipping-algorithm/issues/432)
and add a companion report over all posted Offers, including zero touches,
early cancels and separate coverage exclusions. Compare horizon-specific
cohorts with a common inception cohort followed for four hours. Show zero-bias
intervals and signed errors at the live shares. A minimum absolute error
can reward saturation. Realized future V makes this a retrospective check
of the capture assumption, never an input to a live forecast or a way to
set replay participation.

### 2. Test pooled deadline forecasts in Evaluate first

Start with observed rates and quantity bounds by side and deadline. Then
fit a regularized ordinal model for zero, partial or complete fill, plus a
pooled mean fraction among partials. Multiply that mean by the probability
of a partial, add completion probability and multiply by q for expected
units. Skip the partial category for one-unit Offers. Fit shared effects
across deadlines with ordered cumulative probabilities over time. For
ambiguous labels report sensitivity across feasible outcomes.

Use distance in gp from the latest available same-side average (bid minus
average low or average high minus ask), distance relative to recent spread,
and size relative to trailing side volume. Flag stale prices, zero volume
and one-gp spreads. Compare against side and deadline alone before adding
volatility, hour of week or item effects shrunk toward the pooled estimate.
One player may support the small model near frequently tried Quotes.
Withhold per-item estimates and use the control outside observed ranges.
Test on later weeks and held-out items. This predicts deadlines directly,
so use it to check Evaluate and simulated outcomes, never to generate
intermediate replay events or infer a new #432 constant.

Use the much larger wiki history to reduce the number of effects the player
has to estimate. At historical quote times, forecast the probability of a
visible touch and the distribution of V over the next window. Validate those
forecasts on later public buckets. Try the existing ladder's forecast as a
single predictor of actual fill fraction, allowing a nonzero intercept for
missed touches. Fit that correction only on real Offers. Compare it with
the pooled model above. Never turn synthetic Quotes into observed fills.

### 3. If timing adds value — discrete survival and partial fills

Use posted observations to estimate the chance of a fill in each five-minute
interval while still open. Model immediate execution separately, then
estimate transitions among unfilled, partially filled, complete and cancelled.
Allow direct completion and repeated partials. On a positive increment,
estimate units up to the remainder from pooled observed increments. Preserve
units on cancellation. For a gap, sum probabilities over compatible paths
between the two observed totals. For a right-censored wait use survival to
the last observation. Test sensitivity to offline gaps because observation
times can depend on player behaviour.

Start with age, side, price distance and remaining size relative to volume.
Integrate over possible future increments to forecast from placement. Use
updated market features only when observed, or average over historical
market paths available at quote time. Compare first-fill and completion
curves, partial quantities and capped waiting times with approach 2.
One player needs many more independently observed starts, partials and
cancellations for this complexity. If supported, use the resulting curves
for sizing and time costs. In replay, let its revisit policy govern
cancellation. Removing a fitted cancellation hazard alone cannot establish
what would have filled. This is a separate model decision beyond #432.

### 4. Replay — vary the shape of execution

A future experiment can stress the same wiki histories without any personal
data. Compare fixed participation with delayed access (consume a hypothetical
number of eligible units ahead first) and intermittent access (some touched
buckets give nothing, others give a larger share). Match average participation
where possible to isolate timing. Also test allowing a small fraction of
near-miss side volume when the average narrowly misses the limit. Bound total
credits by available side volume. Zero reported volume still cannot explain
every observed fill. Report those misses separately.

Check each scenario by replaying actual posted prices, sizes and exposure
times against subsequent buckets. Compare no-fill, partial and completion
rates, timing and residuals by distance and size with real observations.
One player can reject implausible simulations within their sample. Many
different queues can match those totals. Use scenarios to test whether
strategy rankings reverse, without feeding results back into Evaluate or
#432. A structural queue simulator would need unavailable order arrivals,
cancellations, depth and matching priority.

## What to collect next

- **Preserve evidence of waiting.** RuneLite exposes [cumulative Offer state](https://static.runelite.net/runelite-api/apidocs/net/runelite/api/GrandExchangeOffer.html).
  Its [login events](https://static.runelite.net/runelite-api/apidocs/net/runelite/api/events/GrandExchangeOfferChanged.html)
  initially report empty slots. Keep the plugin's reconciliation rules.
  [OfferTracker](../../runelite-plugin/src/main/java/com/qualityflippingalgorithm/offers/OfferTracker.java)
  polls each game tick, but [PartitionedOfferEvidence](../../runelite-plugin/src/main/java/com/qualityflippingalgorithm/offers/PartitionedOfferEvidence.java)
  skips unchanged cumulative state on the normal path. Record one unchanged
  snapshot at the first reliable tick at least three seconds after posting,
  then at five-minute boundaries while connected. Verify those rows survive
  delivery and deduplication. Preserve observation time, cumulative quantity
  and spend, sequence, terminal state and gaps.
- **Measure placement separately.** Keep the [existing classifier](../../internal/calibrate/strata.go)
  for comparability. It uses improvement or fills at placement as evidence
  of crossing and a later zero at least three seconds out as resting evidence.
  Keep unknowns separate. Selecting confirmed passive Offers excludes fast
  fills by construction. Start their remaining-wait clock at confirmation.
  Forecast from placement over all starts, without using later classification
  as a predictor. Follow the remaining units of immediate partials too.
- **Record the choice.** Link both legs to the accepted Decision where known.
  Retain suggested and actual price, size, time, tier, semantics, intended
  wait, cancellation reason and replacement link. Separate posted, adopted,
  imported and legacy data. Use unposted suggestions only to measure selection.
  Archive the as-served market snapshot and its availability time. Test
  [cached latest prices](../../internal/wiki/wiki.go) and their age as extra
  features only after collecting them prospectively.
- **Create overlap.** In a small voluntary manual trial, select ordinary
  eligible Quotes in advance. Within comparable items and sessions
  randomly suggest one of two acceptable prices a gp apart at fixed size,
  then test two sizes at fixed price separately. Keep the intended deadline
  fixed, log skips, overrides and early exits, and avoid overlapping attempts.
  Compare assigned groups including adherence. A posted-only comparison
  remains selected if the player declines one arm more often. No automated
  Offers. Wider claims require other consenting players and validation on
  players excluded from fitting. Keep personal calibration scoped to its
  [Portfolio](../../CONTEXT-MAP.md).

## Validation and adoption

1. Freeze the forecast, baseline and meaningful error tolerances before
   collecting new weeks. Use rolling chronological splits. Train only on
   outcomes resolved before the split, keep replacement chains and all
   horizons together, and reserve two disjoint recent windows for confirmation.
   Score identical actual limits and sizes from the same information cutoff.
   Separate quote-to-post delay from execution time.
2. Report calibration by predicted probability, Brier scores for any and
   full fill, signed fraction bias, absolute unit error and capped waiting
   time error. Compare paired losses on known outcomes and show the range
   of differences over feasible missing labels on the full cohort. Report
   item and item-day concentration, gaps and support by side, tier, size
   and price distance. Keep quantity bounds separate from item-day and
   weekly bootstrap 95% intervals. The [audit minimum](../../internal/calibrate/uncertainty.go)
   of ten clusters is a reporting floor. Even 100 independent binary outcomes
   near 50% give roughly ±10 percentage points at 95% before clustering.
3. Promote complexity only if gains hold across both windows, supported
   sides and horizons, and plausible cancellation outcomes. Check after-tax
   gp/slot-hr, unsold Holdings, adverse price moves and losses
   under paired replay scenarios. Faster fills can coincide with worse prices.
   Keep the control if rankings depend on one assumption.

**Evaluate.** [Quote construction](../../internal/evaluate/quote.go) combines
touch probabilities with [fill ladders conditional on touch](../../internal/estimators/fill.go).
Compare unconditional predictions with the full baseline, including the
chance of touching. Keep conservative scoring bounds separate from point
forecasts. Never multiply an unconditional prediction by touch again. A
correction scoped to the ladder alone cannot recover a start that the
touch filter excluded. Test
a replacement through [SizeQty](../../internal/evaluate/sizing.go) across
candidate quantities, enforcing nondecreasing expected units and nonincreasing
completion probability as size grows at fixed conditions. Preserve sequential
buy then sell, condition sale on acquired units and account for the hourly
sell fallback. Report changed rankings, sizes, Slot costs and unsupported
cases through Evaluate and `flip explain`.

**Replay.** Preserve the [event clock and shared flow](../../internal/backtest/replay_events.go),
including whole units, collection before sale, capital and Slot constraints.
Apply simulated increments only as their buckets resolve. Pair random draws
by item, side, bucket and replicate across strategies. Keep execution
assumptions independent of the model being graded. For #521 follow
[#582 §§5–6](https://github.com/zachjustice/quality-flipping-algorithm/issues/582#issuecomment-7654528709)
unchanged at 0.10 with 0.05 and 0.20 sensitivities. Reserve the held-out
Offer check for #589. A supported four-hour posted interval wholly outside
the band on either side rules out proposing a change. Unsupported leaves the
band unchecked. Overlap alone cannot validate the simulator.

**#432.** Keep [0.15 buy and 0.22 sell](../adr/0002-split-buy-sell-queue-share.md)
until the gate passes. Require coverage, narrow bounds, broad support,
precision and replication across all live leg horizons. Choose a conservative
common zero-bias value per side only if supported. If horizons still disagree,
pursue the separate nonlinear model. If one-gp queues drive the discrepancy,
isolate those items. Replay profit cannot select either share.
