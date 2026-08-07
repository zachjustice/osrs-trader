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

## 2026-08-06 (b) — Verac's armour set, Mind shield (OU gate); Contract of divine severance (levels)
The mean-reversion (OU/AR(1)) fit is unreliable on sparse series and reads thin
data as a price trend. Verac's has bid data in only ~15% of 5m buckets, so the
fit returns "trending — reject" on an item that oscillated in a stable
760k–930k band all week (2.40M realized profit). Mind shield same mode. The
gate rejects exactly the illiquid-but-rangebound profile I exploit.
Related, second mechanism (not yet addressed): quantile levels compress the
spread on thin items — divine severance priced 41.5k→42.4k (35 gp margin)
where I actually traded 37.6k→46–48k.

## 2026-08-06 — Verac's armour set, Wizard boots, Mind shield, Contract of divine severance
The qty model zeroes out low-volume high-value gear. These are my biggest
earners (Verac's 2.40M, Mind shield 1.19M, Wizard boots 842k, divine severance
2.04M over the last week per manysmolbear.csv), and `flip explain` shows each
one dying at `min_qty` with qty=0: `participation × one horizon of unit flow`
rounds to zero for items that trade a few units per hour, even though their
buy limits (8–70) are exactly the sizes I actually fill.
