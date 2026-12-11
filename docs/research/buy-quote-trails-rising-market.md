# How often a buy quote trails a rising market

Research for [#433](https://github.com/zachjustice/osrs-trader/issues/433).
The buy level (`cleanLevel`) and `p_buy` (`estimators.TouchStats`) both come
from the lookback window, and nothing compares the proposed buy to the market
now. This note measures how often that cost a graded `no_fill` suggestion its
fill, using a rule that can prove a price was out of reach at five-minute
resolution. Nothing here changes code.

## Recommendation

**Close #433 as rare. Do not open a fix issue.**

- Under the rule below, 1,079 of 149,418 `no_fill` exposures (0.72%) were
  provably out of reach. That is 0.15% of all 731,665 scored exposures. They
  form 207 episodes across 35 items in two months.
- A quote-time check could catch only 485 of them: the rows whose market had
  already risen out of reach in the 30 minutes before the quote. The other
  rows were reachable when quoted and the market moved away afterwards.
- The operator lost nothing measurable. Of the 1,079, the operator accepted
  none and skipped 2. One real buy offer sat at exactly the quoted price in an
  affected window. It filled nothing in the window, which agrees with the rule.
- Every real buy offer that rested at least 15 minutes and was cancelled with
  no fills (112 of them) was *reachable* under the rule. The operator's
  no-fills were slow, like the Blood rune example, not out of reach.
- Even at the looser "likely" margin (k = 3.7%), only 4,862 exposures qualify
  (0.66% of exposures), and only 764 of them were already out of reach before
  the quote.

If the population grows, rerun this measurement before building the fix the
ticket sketches. The current semantics (15) has only 104 scored exposures, too
few to measure.

## The rule: provably out of reach at five-minute resolution

A resting buy at price `p` fills only when a seller instasells into it. The
wiki reports that trade as a *low* trade at `p`. A five-minute row gives only
the volume-weighted average of the bucket's low trades (`avg_low_price`) and of
its high trades (`avg_high_price`). An average above `p` does not rule out a
trade at `p`.

The operator's own fills measure how far above `p` such an average can sit.
3,310 fill events on resting buy offers can be placed within one bucket (from
`ge_offer_observations`). Each is a low trade at exactly the offer's price.
Fills less than a minute after posting are excluded, because they may be
instant buys rather than trades into a resting bid. The covering bucket's
lowest `avg_low_price` stood **above** the fill price in 1,414 of 3,194 events
(44%):

| Quantile of (`avg_low_price` − fill price) / fill price | Gap |
|---|---:|
| median | 0.00% |
| 90% | 1.58% |
| 95% | 2.31% |
| 99% | 3.70% |
| max | 7.14% (Chaos rune: filled at 70 in a bucket averaging 75) |

The margin held out of sample. Calibrated on events before 2026-09-30, the
maximum gap was 6.43%. Only 1 of the 1,651 later events exceeded it, at 7.14%.

A buy window `W` (the buckets grade's `SimulateFlip` searches) is **provably out
of reach** for buy price `p` when all of the following hold:

1. **Margin on both sides.** Every bucket in `W`, plus one bucket on each side,
   has `avg_low_price` and `avg_high_price` (where that side traded) at or above
   `max(p × (1 + k), p + 2)`, with **k = 7.5%**. That is above every gap seen
   in real fills.
   - The high side counts too: a resting ask near `p` would have crossed the
     bid.
   - The extra bucket each side absorbs fills that the wiki assigns to the
     neighbouring bucket.
   - The 2 gp floor covers cheap items, whose averages are rounded to whole
     coins.
2. **Sellers were active.** At least half the buckets in `W` have low-trade
   volume. In other words, sellers were hitting bids above `p` and none reached
   it. The wiki sometimes drops an item's trades from a bucket: seven real
   fills landed in buckets that rule 1 alone would call clear, because the
   item's row was missing or had no low trades. So a missing row is never
   proof.
3. **Every bucket was collected.** No bucket in `W` falls in a five-minute
   window that `market.db` has no rows for at all.

A row is **already out of reach before the quote** when the six complete
buckets before the quote's own bucket also satisfy rules 1 and 3. This is the
case a quote-time check, like the fix the ticket sketches, could catch.

Validation against real fills: on all 3,310 localized fill events, this rule
calls none out of reach (3 come out thin). At k = 3.7%, it would wrongly call 6
out of reach (0.18%). So k = 3.7% is reported below as "likely", not proven.

## Counts

Period: `market.db` five-minute rows run from 2026-08-05 23:25 to 2026-10-25
21:40 UTC. A `no_fill` row is counted when the six buckets before its quote and
its buy window plus one bucket all fall inside that range. The counted quotes
run from **2026-08-07 00:05 to 2026-10-09 14:05 UTC**. No `no_fill` row after
that remains: after 2026-10-08 the journal holds only semantics-15 served rows,
and those collapse to 104 scored exposures.

Statuses come from `flip grade --csv`, run on copies of both databases at
`ddd77925`. The 149,444 `no_fill` rows reduce to 149,418 exposures once polling
copies are collapsed (only semantics 15 has any). "Scored" means `filled`,
`buy_only` or `no_fill` in the same period.

| Semantics | Tier (min) | Scored exposures | `no_fill` | Provably out of reach (k = 7.5%) | of which already out of reach before the quote | Likely out of reach (k = 3.7%) |
|---:|---:|---:|---:|---:|---:|---:|
| 1 | 120 | 12 | 2 | 0 | 0 | 0 |
| 1 | 720 | 12 | 3 | 0 | 0 | 0 |
| 1 | 1440 | 3 | 2 | 0 | 0 | 0 |
| 3 | 480 | 2 | 1 | 0 | 0 | 0 |
| 4 | 480 | 8 | 4 | 0 | 0 | 0 |
| 5 | 480 | 197 | 45 | 0 | 0 | 0 |
| 6 | 180 | 14,403 | 3,020 | 12 | 6 | 90 |
| 6 | 480 | 45 | 19 | 0 | 0 | 0 |
| 7 | 180 | 2,540 | 369 | 0 | 0 | 6 |
| 8 | 180 | 31,528 | 6,809 | 0 | 0 | 74 |
| 9 | 180 | 2,949 | 528 | 1 | 1 | 1 |
| 11 | 180 | 4,601 | 865 | 9 | 5 | 22 |
| 12 | 180 | 6,189 | 946 | 0 | 0 | 17 |
| 13 | 30 | 9,452 | 3,128 | 4 | 0 | 51 |
| 13 | 60 | 17,605 | 4,325 | 8 | 1 | 69 |
| 13 | 240 | 29,278 | 4,791 | 78 | 59 | 173 |
| 13 | 480 | 24,907 | 3,052 | 35 | 27 | 117 |
| 14 | 30 | 55,666 | 22,493 | 155 | 14 | 830 |
| 14 | 60 | 127,154 | 37,276 | 290 | 93 | 1,317 |
| 14 | 240 | 220,609 | 38,127 | 321 | 191 | 1,344 |
| 14 | 480 | 184,401 | 23,608 | 166 | 88 | 751 |
| 15 | 480 | 104 | 5 | 0 | 0 | 0 |
| **all** | | **731,665** | **149,418** | **1,079** (0.72% of `no_fill`, 0.15% of exposures) | **485** | **4,862** (3.3% / 0.66%) |

What the 1,079 provable rows look like:

- **Concentrated.** They form 207 episodes, where an episode is one item and
  tier with back-to-back windows, across 35 items. Mole skin (309), Adamant
  dart (154), Mahogany logs (149), Contract of Glyphic Attenuation (107) and
  Mithril dart (67) account for 73%.
- **Mostly cheap items.** For these, being one or two coins below the market
  is a large relative gap.
- **`p_buy` is high but not extreme.** The median journaled `p_buy` is 0.71, and
  only 24.5% have `p_buy` ≥ 0.9.
- **Well clear of the market.** The window's lowest `avg_low_price` sat a
  median 10.4% above the buy (90th percentile 27.6%).
- **No single cause.** Before the quote, 537 were reachable, 485 were already
  out of reach, 55 were thin and 2 had no trades. The 537 are a market that
  moved after the quote, which a quote-time check cannot catch.

`no_fill` does not mean out of reach. Even at the 90%-quantile margin
(`max(1.58%, 2 gp)`), only 22,584 of the 149,418 `no_fill` exposures (15%) stay
out of reach. For the other 85%, grade's own data cannot tell the row from a
slow fill.

## Cross-check against `ge_offers`

**How a lost and re-recorded offer appears.** The plugin can lose an offer and
write a second row for it when it finds the offer again. The first row is left
frozen:

- state is still `BUYING`/`SELLING`;
- `completed_at_ms` is null;
- `departed = 1`.

The second row has the same item, side, price, `qty_total` and slot, a later
`posted_at_ms` (when the plugin re-found the offer, not when it was posted),
and at least as many units filled. It carries the real outcome.

- The snapshot holds 361 frozen rows, 148 of them buys.
- 344 have a matching later row. The median gap is 17.5 minutes and the
  maximum 16 hours.
- The 17 without one are mostly offers still open at the end of the snapshot.
- For 56 frozen buys, the later row shows more fills. 52 of those read 0 filled
  while the real offer had filled. The Blood rune offer from the ticket is one
  of them: the frozen row `c1997e0d` shows 0 of 22,544, and the later row
  `f6b7e422` shows 18,117 filled before cancellation.

Every cross-check here merges each frozen row into its later row. It takes the
post time from the frozen row and the outcome from the later one.

Against the 1,079 provable rows:

- **Decisions:** 2, both skips. None was accepted.
- **Real buy offers posted inside an affected window:**
  - One was at the quoted price. It filled nothing inside the window, which
    agrees with the rule.
  - One was priced above the quote, and it filled.
  - At k = 3.7%, 19 offers sat at the quoted price: 18 filled nothing in the
    window, and the outcome of 1 is unknown. The 5 offers priced below the
    quote filled nothing either. Decisions at that margin were 4 accepts and 2
    skips.
- **An imported-row artifact.** Before the activity rule was added, one
  Adamant dart buy at 29 looked like a contradiction (11,000 filled "inside" an
  affected window). It is an imported row whose `posted_at_ms` equals its
  `completed_at_ms`, so the real post time is unknown. The bucket ten minutes
  before the window had asks averaging 29 on 39,232 units. Treat imported rows with
  equal post and completion times as having no post time.
- **Real offers that never filled.** All 112 real buy offers that rested at
  least 15 minutes inside the covered period and were cancelled with 0 filled
  were *reachable* under the rule over their whole life. So were all 728
  offers that filled anything.

## Method notes

- Both databases were copied with `sqlite3 <db> ".backup <dest>"`, and only the
  copies were opened. `flip grade` upgraded the journal copy from schema 35 to
  37.
- `flip grade` needs `--character` here, because the Account has two
  Characters. The second, `onesmolbears`, has six Recommendations and no
  `no_fill` rows.
- Window arithmetic matches `SimulateFlip`:
  - The quote's bucket is `created_at` floored to five minutes.
  - The buy window is the next `round(horizon_hours × 12)` buckets, where
    `horizon_hours` is `tier / 120`.
  - Bucket timestamps mark the start of a bucket. Real fills line up best with
    no offset: shifting by one bucket either way lowers the share of fills whose
    bucket has `avg_low_price` at or below the fill price, from 1,780 to 1,350
    or 1,772.
- Side finding, not acted on: `grade.GradeAll` hands each suggestion its item's
  whole multi-month series. A full-journal `flip grade` took about 40 minutes.
  A scratch harness that called the same `grade.GradeSuggestion` on each
  window's slice took 40 seconds and returned identical statuses and polling
  flags for all 745,152 rows. Worth a ticket if full regrades become routine.
