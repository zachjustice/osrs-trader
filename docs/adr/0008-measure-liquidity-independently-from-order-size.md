---
status: accepted
---

# Measure liquidity independently from order size

`full_flow` is a conservative low-quantile measurement of capturable market
volume. We keep it as an explicit liquidity check and sizing-search bound,
rather than deriving liquidity from the chosen quantity, so a future sizing
change cannot silently turn a thin market into an apparently viable trade.
