# Tuning changelog

Every algorithm change made through `/tune` gets an entry: what triggered it,
what changed, the evidence, and the before/after validation numbers. Read this
before making a new change — if a parameter has oscillated (raised in one
entry, lowered in another), that's a sign the feedback is noise or the real
problem is structural, not a threshold.

Entry format:

```
## 2026-08-06 — lower rho 0.6 → 0.5
Trigger: feedback 2026-08-05 (two no-fills on suggested buys) + `flip grade`
showing P(buy) predicted 72% vs realized 41% over 23 suggestions.
Change: config.yaml rho 0.6 → 0.5 (fill probs were overconfident).
Validation: pytest 88 passed; backtest --source db expected/realized ratio
improved 1.9 → 1.3; grade calibration gap 31pts → (pending next cycles).
```

---
