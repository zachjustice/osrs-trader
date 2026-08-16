# Plan: fix the strategic misses in the flip algorithm

## About this plan

This plan lists five changes. Each change comes from the analysis on 2026-08-15.
The analysis used 7 days of 5-minute data. It used median values, not maximum
values, so it finds consistent profit, not price spikes.

Use the `/tune` skill for each change. For each change, add one entry to
`tuning/feedback.md`, add one entry to `tuning/CHANGELOG.md`, and change `CLAUDE.md`
if this plan says it is necessary.

Do the changes in the order at the end of this plan. Read the shared rules first.
They apply to every change.

**What this plan does not do.** The tool ranks each item on its own. It does not
pick the best 8 items together. With 8 slots and limited gold, a cheap shortlist can
leave gold unused. The operator picks the final 8 by hand. This plan keeps that.

## Words used in this plan

- **Slot** — one Grand Exchange trade space. You have 8 slots.
- **Buy limit** — the largest number of one item that you can buy in 4 hours.
- **Cycle** — one 4-hour buy-limit period.
- **Margin / net/unit** — the after-tax gold you make on one unit.
- **Prefilter** — the first step. It removes items that are not worth a close look.
- **The size step** — the code that sets the quantity to buy. It is `size_qty` in
  `flip/evaluate.py`.
- **gp/slot-hr** — gold for each slot for each hour. It is the ranking value.
- **Ranking value** — the number the tool sorts by. It is gp/slot-hr.
- **Gate** — a pass-or-fail check. It removes an item. It does not change the sort.
- **Conservative volume** — a safe, low estimate of how much you can buy or sell at
  your price in one window. It uses the Q25 low quantile.
- **queue_share** — the share of the volume at your price that you win from other
  players. It replaces the old `PARTICIPATION` factor.
- **Semantics number** — a version number saved on each run. `flip grade` groups
  runs by this number.

## Shared rules for every change

These rules keep the engine simple and safe. They apply to all five changes.

**One ranking value.** The tool ranks by gp/slot-hr, and only by gp/slot-hr. A
change may add a gate. A change must not add a second value to sort by. A gate
removes an item; it does not reorder the list.

**One volume definition.** Several changes need "how much you can buy or sell at your
price." Define this one time, in change 3, as the conservative volume (the Q25 low
quantile). Every change that needs volume uses this same number. Do not use the
average volume in one change and the safe volume in another.

**Bump the semantics number.** Every change here changes which items appear or what
the saved numbers mean. Change 1 runs first, so raise the semantics number from 5 to
6 in `flip/cli.py` with Change 1. Name the new number in each changelog entry. If you
skip this, `flip grade` mixes old and new runs, and the calibration is wrong.

**Validate with the right tool.** The `backtest --source db` command does not run the
prefilter. So do not use it to test the prefilter changes (changes 1 and 5) or the
default-limit change (change 4). Test those with `backtest --source api`, which runs
the prefilter, or with a before-and-after list of the items the prefilter admits.
Always run `flip explain` on the named items. Add unit tests for each change. Check
the key items on a second, separate week before you fix any number.

**Update the specification.** `PLAN.md` is the canonical spec. Update it for any
change to scoring or filtering (changes 1, 2, 3, and 5).

---

## Change 1 — Judge the prefilter over many hours, not one

**Problem.** The prefilter looks at only the last hour of data. One hour is noisy. A
good item can look bad in one quiet hour, and the prefilter removes it. Over 7 days,
the items the tool recommended passed the prefilter in a median of only 50% of the
hours. So the tool often picks an item on a lucky hour, and it misses items that are
good most of the time.

**Change.** Make the prefilter read many recent hours from `data/market.db`. Keep an
item if it was good in most of those hours. If `market.db` has too little history for
an item, fall back to the live 1-hour check. Do not drop an item only because the
history is short. Store the window length, the pass fraction, and the minimum hours
of history as named constants in `flip/evaluate.py`.

**Example.** Keep an item if it passed the checks in most of the last 168 hours, but
judge only items with at least 24 hours of history. Then one slow hour does not hide
a good item, and a cold database does not empty the list.

**Code.** The prefilter is `prefilter` in `flip/evaluate.py`, near line 111. It reads
one 1-hour snapshot (the `one_hour` argument). Change it to read a window of recent
hours from `data/market.db` and gate on the median of the hourly values. Give the
prefilter a new argument for the market store. Update both callers: `flip/cli.py`
near line 70 and `flip/backtest.py` near line 272. `market.db` holds only the items
that `flip collect` stored. For any item with too little history there, use the live
1-hour path as the fallback. Do not drop an item because the history is short.

**feedback.md entry.**

```
## 2026-08-15 — The prefilter judges items on one noisy hour
Retro-driven. Over 7 days, the recommended items passed the prefilter in a median of
only 50% of hours; 25% passed in under 30% of hours (picked on a lucky hour). 95
never-recommended items passed more reliably than the median recommendation. Example
misses: Draynor manor teleport (tablet), Zombie helmet, Apples(5). Cause: the
prefilter reads one 1h snapshot, so persistent edge is invisible. Judge persistence
over many recent hours from market.db, with a live-1h fallback for thin coverage.
```

**CHANGELOG.md entry** (add the validation numbers after you run the change).

```
## 2026-08-15 — Prefilter uses a multi-hour history, not one snapshot (semantics 6)
Trigger: feedback 2026-08-15 (prefilter pass-rate median 50% among recommended
items) + flip grade P(buy) 93%→79%, P(sell|buy) 95%→73%.
Change: flip/evaluate.py prefilter takes a market-store argument and reads N recent
hours from market.db; gates on median hourly volume, edge-flow, and margin; falls
back to the live /1h gate when coverage is thin; window/pass-fraction/min-hours are
named constants. Update both callers (cli.py ~70, backtest.py ~272). Bump SEMANTICS
to 6 (cli.py) — this change lands first, so the bump ships here.
Validation: pytest; backtest --source api before/after; prefilter admit-set diff;
pass-rate of the new picks on a second week.
```

**CLAUDE.md.** Necessary. The "Data flow" section says the prefilter "looks only at
one hour of data." Change it to say the prefilter reads a history of recent hours and
keeps items that are good most of the time.

---

## Change 2 — Replace the fixed gold floor with a buy-limit-aware gate

**Problem.** A rule removes a trade if one flip makes less than a fixed amount of
gold (`min_profit_per_slot`). This rule fights the goal. It removes fast items that
make a small profit for each flip but a high gp/slot-hr. Example: the Snakeskin
bandana made 586 gp/slot-hr, but the rule removed it. The rule also judged an
under-sized flip, not a full cycle.

**Change.** Keep gp/slot-hr as the only ranking value. Change only the floor. Replace
the fixed gold floor with a gate on the profit for one cycle. The cycle profit is
`min(buy_limit, conservative_volume) × net/unit × P(buy) × P(sell)`. Keep the two
fill probabilities in the gate, so an item that never fills does not pass. Use the
conservative volume from change 3, the same number everywhere. The item passes if the
cycle profit clears the floor. Change both floor checks in the code, not only one.

`min_profit_per_slot` stays an operator key. Change its meaning to the per-cycle
floor. Add one line to `flip/config.py` that states the new meaning, so an old config
does not change behavior in silence.

**Example.** Snakeskin bandana: units = min(125 buy limit, conservative volume). At
net/unit 372 gold, one cycle makes tens of thousands of gold, so it passes the gate,
and gp/slot-hr then ranks it. Mind rune passes the gate too, but its net/unit is
about 1 gold, so gp/slot-hr ranks it low on its own. The gate stops removing good
fast items; the ranking still sorts cheap items down.

**Code.** The floor is `min_profit_per_slot`. The tool checks it in two places in
`flip/evaluate.py`: the `min_profit` check at line 511 and the `allocate` re-check at
line 657. Change both. The cycle profit uses `net_unit`, the buy limit, the
conservative volume from change 3, and the two fill probabilities (`p_buy.lcb` and
`rt.est.lcb`, as in `e_profit`). Keep `score` (gp/slot-hr) as the sort key.

**feedback.md entry.**

```
## 2026-08-15 — The fixed gold floor removes high gp/slot-hr items
Retro-driven. min_profit_per_slot removes fast, thin-margin flips with a high
gp/slot-hr: Snakeskin bandana (586 gp/slot-hr), Headless arrow (293), rejected at
min_profit. The floor also judges an under-sized flip, not a full cycle. Keep
gp/slot-hr as the only sort; replace the floor with a gate on profit per cycle =
min(buy_limit, conservative_volume) × net_unit × P(buy) × P(sell). Cheap items
(Mind/Earth rune) still rank low on gp/slot-hr on their own.
```

**CHANGELOG.md entry** (add the validation numbers after you run the change).

```
## 2026-08-15 — Buy-limit-aware profit gate; gp/slot-hr stays the sole ranking (semantics 6)
Trigger: feedback 2026-08-15 + flip explain (Snakeskin bandana 586 gp/slot-hr, E
4,955 rejected at min_profit).
Change: flip/evaluate.py — replace the min_profit absolute floor with a gate on
profit per cycle = min(buy_limit, conservative_volume) × net_unit × p_buy.lcb ×
rt.est.lcb, at BOTH check sites (lines 511 and 657); keep score = gp/slot-hr as the
only sort; conservative volume is the change-3 Q25 number. Redefine
min_profit_per_slot to the per-cycle floor and note the new meaning in config.py.
SEMANTICS is 6 (bumped in Change 1).
Validation: pytest; flip explain on Snakeskin bandana / Headless arrow (now pass);
backtest --source db before/after; confirm the sort order is unchanged in kind.
```

**CLAUDE.md.** Necessary. Change the "Minimum profit" rule: the item must clear a
profit floor for one 4-hour cycle. Keep the note that the sort is gp/slot-hr.

---

## Change 3 — Size the quantity from a safe volume

**Problem.** The size step uses the average volume. If you buy the average, the real
volume is below it in about half of the windows, and the trade does not fill. The
tool is careful about the fill chance — it uses a safe, low number — but not about
the quantity, which uses the average. The two sides do not match.

**Change.** Size the quantity like this:

```
qty = min( buy_limit, queue_share × conservative_volume )
```

Use a safe, low volume: the Q25 low quantile of the per-bucket capturable volume,
scaled to the buy window, on the thinner side. This is the shared conservative volume
that change 2 also uses. Give the participation factor one meaning — queue_share, the
share of the volume at your price that you win from other players — and set it to
about 0.10 to 0.20. Rename the constant to `QUEUE_SHARE`.

Gate liquidity on the flow, not on a fixed minimum quantity. The gate is
`MIN_FILLABLE_FLOW` in `flip/evaluate.py`. Change it to use the new conservative
volume. Thin, high-value gear stays on the board, because its flow is low but not
zero (for example Wizard boots and Verac's). Junk with no flow at your price sizes to
0 and drops out. Do not add a fixed minimum quantity that ignores the flow. An
earlier test did this and let junk back in.

Fix the half-life. The size step weights recent volume with a 1-hour half-life, but
the buy window is 4 hours. Use a half-life near 4 hours for the volume. The same
constant also weights the price levels, so split it: keep a short half-life for the
price, and use a 4-hour half-life for the volume. Keep the volume and its normalizer
on the same half-life.

Set the replay fill rate separately. The old participation factor is also used in
`simulate_flip`, which the backtest and grade steps use. Give the replay its own
fill-rate constant. Do not reuse `QUEUE_SHARE` there.

**Why this is safe.** The safe volume comes from the low quantile, not from a flat
factor. So you buy a number that the market gives you in most windows. queue_share
then removes the volume that other players take. Together, they make sure there is
enough volume to buy what the tool predicts.

**Example — high-volume item.** The Mind rune trades a huge volume. The safe volume
for 4 hours is far above the 18,000 buy limit, so the quantity is the buy limit.

**Example — thin, high-value item.** Wizard boots trade a few units. The conservative
volume is low but not zero, so they stay on the board at a small size.

**Example — junk.** A rarely-traded item has no flow at your price. The conservative
volume is 0, so the flow gate drops it.

**Code.** `PARTICIPATION` is in `flip/estimators.py`, line 34. `IMPACT_FREE_UNITS`
and `LEVEL_HALF_LIFE_H` are in `flip/evaluate.py`, lines 62 and 57. `IMPACT_FREE_UNITS`
is already capped by the flow (`min(full_flow, IMPACT_FREE_UNITS)`); keep it. The
liquidity gate `MIN_FILLABLE_FLOW` is at line 87 and the `liquidity` check is at line
508; move both to the new conservative volume. The quantity formula is in `size_qty`,
near line 339. Reuse `vw_quantile` (`flip/estimators.py`, line 65) for the volume
quantile, and copy the low-bound idea from `wilson_lower_bound` in the same file. The
replay factor is the `participation` argument of `simulate_flip`
(`flip/estimators.py`, line 331).

**feedback.md entry.**

```
## 2026-08-15 — The size step buys the average volume, not a safe volume
Retro-driven, informed by the 2026-08-15 research report. size_qty sizes qty on the
MEAN capturable volume × a flat 0.10 — a number the market undershoots ~half the
time — while p_buy/p_sell use a Wilson LCB (a safe low number). The two sides are
inconsistent. Snakeskin bandana qty 27 vs 125 limit; Draynor tablet qty 8 vs 10,000
limit. Fix: size on a Q25 conservative volume (the shared volume definition); split
PARTICIPATION into QUEUE_SHARE (sizing) and a separate replay fill rate; gate
liquidity on the conservative volume, not a fixed minimum quantity; use a ~4h
half-life for the volume flow.
```

**CHANGELOG.md entry** (add the validation numbers after you run the change).

```
## 2026-08-15 — Conservative-volume sizing: qty = min(buy_limit, QUEUE_SHARE × Q25) (semantics 6)
Trigger: feedback 2026-08-15 + research report 2026-08-15 (qty on mean flow × flat
0.10; asymmetric with the Wilson-LCB fill probs; 1h half-life over a 4h window).
Change: flip/evaluate.py size_qty — size on a recency-weighted Q25 of per-bucket
capturable volume (thinner side), scaled to the horizon; split PARTICIPATION into
QUEUE_SHARE (sizing, ~0.10-0.20) and a separate simulate_flip fill rate; move the
MIN_FILLABLE_FLOW liquidity gate to the conservative volume; do NOT add a fixed
minimum quantity; use a ~4h half-life for volume with its normalizer on the same
half-life. SEMANTICS is 6 (bumped in Change 1).
Validation: pytest (simulate_flip parity tests stay green); confirm Wizard boots /
Verac's / divine severance still pass; confirm Topaz ring stays low; backtest
--source db before/after (fill rate rises toward predicted). Calibrate Q20-vs-Q25 and
queue_share from flip grade.
```

**CLAUDE.md.** Not necessary. `CLAUDE.md` does not describe the size step. If you
rename `PARTICIPATION`, update the code comments and the `REMOVED_KEYS` note in
`flip/config.py`.

---

## Change 4 — Keep items that have no buy limit

**Problem.** The mapping data has no buy limit for 511 items (11%). The prefilter
removes all of them. Some are good, consistent trades. The Ardeaglais teleport had
the highest gp/slot-hr of all the missed items, and the tool removed it only for a
missing limit.

**Change.** Do not remove an item only because the buy limit is missing. Give it a
small, safe default buy limit. Store the default as a named constant. Do this change
after change 3, so the conservative volume already caps the quantity. Then a fake
limit cannot size an item up on thin volume.

**Example.** The Ardeaglais teleport has no buy limit in the data. Give it a small
default. The conservative volume still caps the quantity, so a thin book cannot
inflate it. Then the tool can rank it.

**Code.** The drop is in `prefilter` in `flip/evaluate.py`, line 120:

```
if item_id in blacklist or not limit or limit <= 0:
    continue
```

Change the `not limit` case. Do not skip the item. Set `limit` to a named default
constant, and write that default into the item the prefilter emits (`{**item,
"limit": DEFAULT_BUY_LIMIT, ...}`). The caller builds `ItemMeta.limit` from
`item["limit"]` (`flip/cli.py`, line 86), so the emitted item must carry the default.

**feedback.md entry.**

```
## 2026-08-15 — The prefilter hard-drops every item with no buy limit
Retro-driven. prefilter skips any item where the mapping has no limit (511 items,
11%). Some flip consistently. Ardeaglais teleport was the highest-gp/slot-hr missed
item, dropped only for a missing limit. Treat a missing limit as unknown, not as
untradeable: use a small named default. Land after change 3 so the conservative
volume caps the quantity.
```

**CHANGELOG.md entry** (add the validation numbers after you run the change).

```
## 2026-08-15 — Missing buy limit gets a safe default, not a hard drop
Trigger: feedback 2026-08-15 (Ardeaglais teleport and 510 other limit-less items
dropped by prefilter).
Change: flip/evaluate.py prefilter line ~120 — the `not limit` branch assigns a
named DEFAULT_BUY_LIMIT instead of skipping, and writes it into the emitted item so
ItemMeta.limit (cli.py ~86) carries it. Ships after change 3.
Validation: pytest; backtest --source api / prefilter admit-set diff (the db backtest
skips limit-less items); flip explain on Ardeaglais teleport; confirm no thin
limit-less item reaches the top of the shortlist.
```

**CLAUDE.md.** Small optional addition. In the rules list, add one sentence: an item
with no known buy limit gets a small safe default, not an automatic drop.

---

## Change 5 — Add the sell rate to the margin rule

**Problem.** The tool removes an item if its margin is less than 2% of the price
(`min_net_margin`). This rule looks at one unit only. It ignores how often the item
sells. A small margin is good if the item sells very often. Example: the Helm of
neitiznot has a 1.6% margin, but it sells 324 times each hour. The rule removes it,
but it makes much gold.

**Change.** The prefilter already gates on the edge for each hour (volume × margin) at
`MIN_HOURLY_EDGE_GP`. This velocity gate is already there. The real change is the
per-unit floor. Lower the per-unit margin floor so it blocks only items whose margin
is too thin to survive the sell window. Keep it as a small drift buffer, not as a
throughput tax. After change 1, feed it the multi-hour edge-flow, not one hour.

**Example.** Helm of neitiznot: margin 1.6%, but 324 sells each hour. It already
passes the edge-flow gate. Only the 2% per-unit floor drops it. Lower that floor and
it passes. The floor still blocks items whose margin is too thin to survive the sell
window.

**Code.** `min_net_margin` is the per-unit floor. It is an operator key in
`flip/config.py`. The check `edge_gp / low < cfg.min_net_margin` is in
`flip/evaluate.py`, near line 142. The edge-flow gate `MIN_HOURLY_EDGE_GP` (line 70)
and `edge_flow` (line 145) already exist and stay. Lower the per-unit floor at line
142; keep it as a drift buffer.

**feedback.md entry.**

```
## 2026-08-15 — The 2% margin floor ignores how fast an item sells
Retro-driven. min_net_margin gates on per-unit margin only, so it drops liquid
low-margin items with large edge-flow. Helm of neitiznot: 1.6% margin × 324/hr = high
edge per hour, dropped. The edge-flow gate already exists; lower the per-unit floor so
it blocks only margins too thin to survive the sell window.
```

**CHANGELOG.md entry** (add the validation numbers after you run the change).

```
## 2026-08-15 — Velocity-aware margin gate (edge-flow), with a per-unit drift buffer (semantics 6)
Trigger: feedback 2026-08-15 (Helm of neitiznot 1.6% × 324/hr dropped by the 2%
per-unit floor).
Change: flip/evaluate.py prefilter — the edge_flow gate (MIN_HOURLY_EDGE_GP) already
exists and stays; lower the per-unit min_net_margin floor (line 142) so it blocks only
margins too thin to survive the sell window; keep it as a drift buffer; use change-1
multi-hour edge-flow. SEMANTICS is 6 (bumped in Change 1).
Validation: pytest; backtest --source api / prefilter admit-set diff (the db backtest
skips the prefilter); flip explain on Helm of neitiznot (now passes) and a
wide-noisy-spread item (still rejected).
```

**CLAUDE.md.** Necessary. Change the "Minimum margin" rule: the rule uses the sell
rate (edge-flow) and keeps a per-unit floor as a safety buffer.

---

## Order and dependencies

1. **(DONE) Change 1 — prefilter history.** Independent. Largest benefit. Do it first.
2. **(DONE) Change 3 — conservative-volume sizing.** Defines the shared safe volume that changes 2 and 4 use. Do it before them.
3. **(DONE) Change 2 — buy-limit-aware gate.** Uses the safe volume. Keeps gp/slot-hr as the sort.
4. **(DONE) Change 4 — default buy limit.** Safe now, because the conservative volume caps the quantity.
5. **(DONE) Change 5 — sell-rate margin rule.** Do it after change 1, so it reuses the multi-hour edge-flow.

All five changes share one semantics bump (to 6). Make the bump with Change 1, the
first change that you land.
