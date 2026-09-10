# Backtest top-n validation

Status: DONE. Implemented and validated 2026-09-08; see
`plans/done/2026_09_08-test-backtest-top-n-log.md`.

Original finding: `cmd/flip/backtest.go` accepts any integer for `--top-n` and passes it to the selected source. In `internal/backtest/api.go`, `runAPI` executes `universe[:topN]` whenever `len(universe) > topN`. For `topN == -1` and any nonempty universe, that condition is true and the negative slice bound panics. In DB mode, SQLite treats `LIMIT -1` as no limit, so the same invalid flag has a different meaning. This is a real CLI boundary defect, not only missing coverage.

The contract should require `--top-n` to be greater than zero for normal API and DB universe selection. Validate it in `newBacktestCmd` before configuration loading, database opening, or network access, and return a concise error that names the flag. The `--item-ids` experiment supplies its own explicit universe and does not use `topN`; the simplest consistent contract is still to reject an explicitly invalid `--top-n` even when `--item-ids` is present, rather than make validity depend on another flag. Do not change the default of 75 and do not add a config key.

The only required regression test is a command-level black-box case in `e2e/cli_backtest_test.go`. Run `flip backtest --top-n=-1` with no fake Wiki URL and no seeded database. Assert a nonzero exit, assert that combined output contains `--top-n` and a positive-value message, and assert that it contains no Go panic or stack trace. The lack of an API base is deliberate evidence that validation happened before I/O. There is no need to duplicate this test for API and DB sources, test many negative integers, or assert Cobra's exact full error formatting.

Implement the guard first, then add the one e2e test. If the command continues to use direct `os.Exit` for neighboring validation, matching that behavior is acceptable, although returning a `RunE` error is cleaner when it does not change the root command's established output. Do not add defensive checks to every private source function solely for this CLI defect. If exported backtest APIs are later treated as an untrusted public boundary, they can receive a separate argument-validation pass.

This work has no dependency on the other backtest remediations and can be implemented independently. It should land before broad backtest golden updates so an invalid command cannot accidentally enter fixture setup or network code during later work.

Validation should run the new e2e case, the complete `e2e` module, `go test -count=1 ./cmd/flip`, and `go test -count=1 ./internal/backtest`. Recommended implementation agent: `gpt-5.6-luna` at medium effort. The problem and fix are localized, and the important work is preserving early validation and a clean user-facing failure.
