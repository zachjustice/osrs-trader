# Operator feedback log

Append-only. Each entry records a real-world observation about the algorithm's
suggestions — either a rejection ("this won't work because X") or an outcome
the grader can't see (e.g. "filled instantly, price was way too conservative").
`/tune` reads this file, so be concrete: name the item, the run date, and the
reason.

Entry format:

```
## 2026-08-06 — Nature rune (run 08-06 14:00)
Won't work: the buy price is above what the item has traded at all day;
the recency weighting is chasing a spike.
```

---
