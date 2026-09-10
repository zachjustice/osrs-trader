# Guard the shipped API backtest default

## Status

DONE (2026-09-09). `TestBacktestPlainInvocationUsesShippedDefault` was
added to `e2e/cli_backtest_test.go` per the "Implementation plan" below,
and validated. One oracle was loosened during review: the shipped
30-minute tier selects no trade on this fixture, so `MaxWindowTS` is 0 --
a legitimate model outcome this plan explicitly does not treat as a
failure. It is required to be nonzero only when `HasBuyTouch` says a
candidate was chosen. A later review removed a second assertion added at
the same time (`MaxWindowTS <= end_ts`), which was not an invariant --
`EndTS` is the last cycle start, not a data cap -- and pinned
`universe_size` so the test is not vacuous. See
`plans/done/2026_09_09-test-backtest-api-default-log.md`.

## Verification status

NOT CONFIRMED as originally reported. The reported arithmetic used an old operating point: 24 hours of lookback, a 4-hour buy window, and a 36-hour sell window. The current configuration no longer has that default. `internal/config.Default` selects the 30-minute round-trip tier, which derives a 0.25-hour buy window and a 0.25-hour sell window. `replayWithStart` therefore requires about 24.5 hours, while the Wiki 5-minute endpoint and the hermetic e2e fixture contain about 30 hours. The shipped default has enough history to construct cycles.

The confusing evidence is real but narrower. `e2e/harness.SuiteTradeHorizonMinutes` deliberately pins most acceptance tests to 480 minutes, or 4 hours per leg, so the normal e2e configuration needs 32 hours and cannot run against the 30-hour API fixture. `TestBacktestAPISourceReplays` changes that test to 120 minutes so it exercises the replay. That is appropriate for the suite-wide pinned operating point, but it does not prove that the documented plain `flip backtest` command works with `config.Default`. No production change and no switch to 1-hour outcome simulation is justified by the current code.

## Intended contract

A plain `flip backtest` invocation with no config file and no `--horizon` override must get past the history-span gate on a normal Wiki API response and print a replay report. The contract is about using the shipped default successfully. It must not require a particular item to pass the short-tier scoring gates. `PLAN.md` explicitly says that short tiers can be data-starved, so a test that requires a buy-touch or a nonempty trade trace would confuse valid model output with command availability.

## Implementation plan

Add one black-box case to `e2e/cli_backtest_test.go`. Create a fresh `harness.Workdir` and the existing fake Wiki, but do not call `WriteConfig`; absence of `config.yaml` is what exercises `internal/config.Default`. Run `backtest --source api --json` without `--horizon`. Decode the JSON and require a positive cycle count, ordered `start_ts` and `end_ts`, and a nonzero `MaxWindowTS`. Also reject output containing the insufficient-history message. These are independent structural oracles derived from the documented command and the fixture span, not values computed by the replay under test.

Keep `TestBacktestAPISourceReplays` at its explicit 120-minute tier because it pins a different contract: a deterministic API replay with useful calibration output. Rename or shorten its comment so it no longer calls that override the product default. Do not duplicate its exact cycle-count, timestamp, and percentage assertions in the new test.

If the no-config test unexpectedly produces no cycles, first inspect the fake fixture timestamps and the config-loading path. Do not lengthen API history, change `evaluate.LookbackHours`, lower strategy gates, or alter the shipped default merely to make the test pass. A failure at the span gate would contradict the current 24.5-hour arithmetic; a report with zero selected trades would not.

## Scope and dependencies

This plan changes only acceptance coverage and misleading comments. It does not change API fetching, replay resolution, the candidate universe, configuration, or goldens. It has no dependency on the other backtest plans, although the no-lookahead plan may later change the API note and should preserve this test.

## Validation

Run the new e2e case alone, then the full e2e module. Run `go test ./internal/config` to keep the default-tier premise pinned. No live network run is a release gate; the fake Wiki is the command contract.

The recommended implementer is `gpt-5.6-luna` at medium effort. This is a small test correction whose main risk is accidentally exercising the suite's 480-minute synthetic default instead of the product default.
