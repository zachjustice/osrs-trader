---
status: accepted
---

# Choose order size by grid search, not a closed-form optimum

Inside the buy limit, the profit-per-slot-hour objective has a sharp
interior maximum for most items, because the two nonlinear fill ladders
(buy and sell) and the whole-unit/minimum-gain constraints don't reduce to
a closed form. `evaluate.SizeQty` instead searches a geometric grid of
candidate quantities and keeps whichever scores best on the same
`Quote.Score()` the shortlist itself is ranked by, so sizing and ranking
can never disagree about what "best" means.
