---
status: accepted
---

# Clean price levels but measure raw fill events

We use cleaned observations for level, trend, and mean-reversion estimates,
but raw buckets containing trades for predicted, graded, and simulated fill
events. Cleaning a manipulation print is useful when choosing a resting price;
erasing a real trade from an outcome model is not. `evaluate.Evaluate` computes
the shared facts before its declarative checks so run, explain, and replay
remain auditable through one evaluation path.
