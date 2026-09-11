---
status: accepted
---

# Estimate fills as sequential windowed events

The model estimates a buy within its buy window and a subsequent sell within
its sell window, rather than multiplying independent per-bucket probabilities.
It uses tier-derived windows, censor-safe recency-weighted starts, and
conservative uncertainty bounds because the operator needs an estimate of the
actual passive round trip, not a spread's instantaneous touch rate.

## Consequences

Buy and sell estimates retain distinct conditioning populations and fill
curves. Long or sparse sell windows may use the hourly series when the
five-minute series cannot form a valid population.
