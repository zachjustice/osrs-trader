# E2E numeric oracle hardening — implementation log

Evidence record for `plans/done/2026_08_30-test-e2e-numeric-oracles.md`.

## 2026-09-08 — pure predicate + tightened shortlist golden

### Change

- `e2e/harness/assert.go`: extracted `approximatelyEqual(got, want, eps
  float64) bool`, a pure predicate `ApproxEqual` now reports through. It
  rejects NaN/+-Inf in any of `got`/`want`/`eps` and rejects a negative
  `eps`, replacing the old `math.IsNaN(got) && math.IsNaN(want)` early-out
  (which let a one-sided NaN through, since `math.Abs(NaN) > eps` is
  false) and the implicit same-signed-infinity pass-through. No current
  e2e caller expects a non-finite value, per the plan's own audit.
- `e2e/harness/assert_test.go`: new table-driven `TestApproximatelyEqual`
  covering equal finite, finite inside/outside tolerance, one-sided NaN
  both directions, two NaNs, finite-vs-+Inf, same-signed infinity,
  opposite infinities, and negative epsilon. Every non-finite case and the
  negative-epsilon case assert `false`.
- `e2e/cli_run_test.go`: `runGoldenRow.Buy/Sell/Qty` changed from
  `float64` to `int64` (writeRunCSV prints all three as rounded whole
  numbers via `strconv.Itoa`); `runGoldenCase` now parses them with
  `MustParseInt` and compares exactly instead of through `ApproxEqual`
  with a `qty*0.15+5` band. `NetUnit` (printed to one decimal by
  `round1`) now uses tolerance 0.05 instead of 1.0. `Score` (printed
  whole via `math.Round`) keeps tolerance 1 per the plan — that one
  displayed gp/slot-hour is the last-bit rounding-boundary case the plan
  says to preserve.

### Verification

`go build ./harness/...` and `go build ./...` from `e2e/` both pass
(confirms `assert.go` and the rest of the non-test e2e code compile); `go
build -o bin/flip ./cmd/flip` at the repo root also passes (no production
code touched by this change).

**Validation run 2026-09-08** (reviewing session, `go test` available):

```
cd e2e && go vet ./...                                   # clean
cd e2e && go test -count=1 ./harness                     # ok  0.246s
cd e2e && FLIP_BIN=../bin/flip go test -run TestRunShortlist ./...   # ok  1.029s
cd e2e && FLIP_BIN=../bin/flip go test -count=1 ./...    # ok  34.729s
```

Both shortlist goldens pass unchanged under the tightened assertions, so
the exact integer comparison of `buy`/`sell`/`qty` and the 0.05 `net_unit`
tolerance are met by the current binary. No golden was rebaselined.

Two extra predicate rows were added while reviewing (`NaN epsilon`,
`infinite epsilon`) so the non-finite-`eps` branch of
`approximatelyEqual` is covered rather than only reasoned about.

### Not done

Did not touch the `TestRunShortlistGolden` doc-comment/fixture drift
(golden currently pins 4 rows including Zulrah's scales 12934, but the
comment above it says the passing set is only 3 items post-markout-charge)
— that's a pre-existing fixture-vs-comment mismatch unrelated to the
oracle-hardening scope of this plan.
