---
status: accepted
---

# Pay expected profit on filled units, not ordered units

The tool used to assume every ordered unit filled inside the buy window and
then sold the moment the ask traded at all. Operator terminal data (2026-08,
buy n=468, sell n=626) showed both assumptions were false, and increasingly
so at larger sizes, so `e_profit` is now paid on the units the buy fill
ladder expects to acquire, and of those, only on the units the sell fill
ladder expects to clear — the rest are charged a mark-out
(`StuckMarkoutFrac`, the median realized loss on a stuck position). The buy
leg's `slot_hours` cost charges the time to fill the whole order; the sell
leg's does not, because that symmetric charge was built and measured and
did not survive validation. See `plans/done/2026_08_26-order-size-time.md`
and `plans/done/2026_08_26-sell-leg-fill.md` for the calibration evidence.

## Consequences

An item whose sell side is thinner than its buy side can score a negative
cycle profit and fail `min_profit_per_slot` even with a healthy buy-side
margin, because the model now prices in a real chance of ending up stuck
holding inventory.
