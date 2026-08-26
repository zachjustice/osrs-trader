# Fill-model experiments — peer review package

Two offline experiments on the OSRS flip engine's fill model, run
2026-08-24 and 2026-08-25.

**This package deliberately contains no conclusions.** It holds the
hypotheses as they were frozen before results existed, the method, the
environment, and the raw output. It does not contain the author's reading
of what the numbers mean, a verdict, or a recommendation. The intent is
that a reviewer forms their own judgment from the data.

The author's interpretation lives outside this folder, in
`plans/state-correction-log.md`, `plans/markout-charge-log.md` and
`tuning/CHANGELOG.md`. Read those after forming a view, not before, if the
point is to check the work.

## The two experiments

Both concern the same model. The engine quotes a buy and a sell price for
an item, estimates `P(buy fills)` and `P(sell fills | buy filled)`, and
ranks candidates by expected gold per slot-hour.

**Experiment 1 — state correction.** Tests whether adjusting the two fill
probabilities using the market state at the moment of the quote changes
which candidates the engine should rank highest. The price-level model is
unchanged; only the probabilities are adjusted.

**Experiment 2 — mark-out charge.** Tests whether adding a term to the
expected-profit expression for the case where the buy fills and the sell
does not changes which candidates the engine should rank highest.

Experiment 2's motivating measurement came from an attribution run on
Experiment 1's data set. Both share one harness and one data panel, which
is why they are reviewed together.

## Files

```
hypotheses/
  state-correction.md      Experiment 1, frozen before any model was fit
  markout-charge.md        Experiment 2, frozen before any arm was run
method.md                  How the panel was built, split and scored
MANIFEST.md                SHA-256 of every file here
environment.md             Provenance: code version, config, database state
data/
  panel.csv.gz             The full data set, 33,655 rows (see panel-schema.md)
  panel-schema.md          Column definitions
  statecorr-results.txt    Experiment 1, per-window output
  markout-results.txt      Experiment 2, per-window output
  markout-sensitivity.txt  Experiment 2, fixed-fraction sweep
  markout-calibration.txt  Experiment 2, charged vs actual loss
  attribution-segments.txt Outcome attribution by status and segment
  attribution-exclusion.txt A rule tested during attribution
```

The two `hypotheses/` documents are **verbatim copies** of files written
before their experiments produced any result. They are reproduced unedited,
including their motivation and their pre-declared success criteria, because
altering a pre-registration after the fact would destroy the only thing it
is for. They therefore contain forward-looking statements ("ship only
if...") that are part of the frozen method, not claims about outcomes.

## One thing to know when reading the raw output

`markout-results.txt` ends with a section that prints `PASS` and `FAIL`
against the pre-registered thresholds. Those strings are computed by the
driver: it compares the measured numbers to the numeric thresholds declared
in `hypotheses/markout-charge.md`. They are mechanical arithmetic, not the
author's judgment, and they are left in place because redacting a tool's
own output would misrepresent the record. The underlying per-window numbers
are printed directly above them, so the comparison can be checked by hand.

`statecorr-results.txt` contains no such section; its criteria were
evaluated by hand.

One further disclosure. `markout-calibration.txt` ends with a five-line
paragraph of the author's own interpretation, which was written into the
driver's print statements and therefore appears in its output. It is the
only interpretive text anywhere in `data/`. It has been left in place
rather than removed, because editing a tool's recorded output to suit a
later framing is a worse fault than the inconsistency it would tidy away.
**The data in that file is the two numbered lines above the paragraph**;
the paragraph is the author's reading and can be disregarded for the
purpose of independent review.

No other file in `data/` contains interpretive language. That was checked,
not assumed.

## Reproducing

Requires the operator's `data/market.db` and `data/journal.db`, which are
not in this package — they are 258 MB and 6.5 MB respectively and contain
the operator's own trading record. `data/panel.csv.gz` is the derived data
set those two produce, and every result here can be recomputed from it.

From the repository root, with the databases in place:

```sh
export STATECORR_OUT=/some/output/dir
export STATECORR_END_TS=1787625000

# Build the panel once (~15s), then each analysis reads the cache.
go test ./internal/experiment/panel/    -run TestBuildPanel  -v
go test ./internal/experiment/panel/    -run TestExportCSV   -v

go test ./internal/experiment/statecorr/ -run TestRunExperiment    -v
go test ./internal/experiment/panel/     -run TestSegmentDiagnosis -v
go test ./internal/experiment/panel/     -run TestThinExclusion    -v

go test ./internal/experiment/markout/  -run TestMarkoutCharge      -v
go test ./internal/experiment/markout/  -run TestMarkoutSensitivity -v
go test ./internal/experiment/markout/  -run TestChargeCalibration  -v
```

`STATECORR_END_TS` is required and load-bearing — see `method.md`, "Pinning".

The drivers are tests rather than CLI commands because `flip`'s command set
is a graded contract covered by an acceptance suite, and an experiment must
not widen it. Without the two environment variables set, they skip, so an
ordinary `go test ./internal/...` neither runs them nor touches the
operator's databases.

## Code under review

```
internal/experiment/panel/      Shared harness: panel construction, splits,
                                simulation, calibration, bootstrap
internal/experiment/statecorr/  Experiment 1: the correction and its numerics
internal/experiment/markout/    Experiment 2: the charge
```

Nothing in the shipped `flip` binary imports any of it. Neither experiment
changed the live strategy.

The hand-written numerics in `statecorr/model.go` (Cholesky solve,
pool-adjacent-violators isotonic regression, IRLS logistic regression,
ridge regression, quantile bucketing) and the charge arithmetic in
`markout/markout.go` carry hermetic unit tests that run in the ordinary
suite. Those tests are the first thing to check: an experiment with a wrong
solver produces a confident wrong answer.
