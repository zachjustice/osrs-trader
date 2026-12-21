---
status: accepted (sell rate provisional)
---

# Split queue_share into separate buy (15%) and sell (22%) capture rates

The fill model could use one shared queue-share constant for both legs. We
instead split it into `BuyQueueShare` (15%) and `SellQueueShare` (22%) in
`internal/estimators`, reflecting that a resting sell offer plausibly
captures more of the volume trading at its price than a resting buy offer
does. The split's direction is plausible, but the 22% sell figure is
provisional: it came from a calibration run that selected offers completing
inside the window and tolerated partial market coverage, so it is an
audited value (`flip calibrate-fill`), not a proven population estimate.
Revisit per [#432](https://github.com/zachjustice/quality-flipping-algorithm/issues/432) once more
observation data lands.
