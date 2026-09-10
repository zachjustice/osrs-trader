# Exercise the production ranked replay path in its primary fixture

## Verification status

CONFIRMED as a coverage defect, and re-verified against the tree on 2026-08-30. All normal CLI entry points now pass `rankByScore=true`, and that branch delegates constrained selection to `evaluate.AllocateLive` with the rolling recent-buy ledger. `TestReplayCore` and `TestRegenReplayCoreFixture` still call `replay` with `false` (`replay_test.go:258`, `regen_test.go:75`), which exercises the retained legacy input-order budget walk. The largest frozen replay contract therefore does not protect the production branch.

The surface this plan acts on moved under it. `plans/done/2026_08_30-sweep-pinned-span.md` Phase 1 shipped on 2026-08-30 and collapsed `internal/backtest`'s ten exported `Run*` wrappers into one `Run(ctx, cfg, Options)`. `RunDBItems` and `RunDBRanked` no longer exist, so half of this plan's original API cleanup is already done — incidentally, not deliberately. The unexported plumbing is untouched: `replay`, `replayWithStart`, `runDB` and `runDBWithStart` all still carry `rankByScore`, and `replay.go:291` and `replay.go:316` still branch on it. The defect this plan exists to fix is therefore unchanged.

The production implementation is not shown to be wrong by this finding. The problem is that a regression in the connection between replay evaluation, score ranking, live allocation, and prior-buy caps can pass while the primary fixture remains green.

## Intended contract

There is one shipped replay allocation path. Every cycle ranks passing evaluations by achievable gp/slot-hour through `AllocateLive`, applies shared gold and slot limits, and caps each item by actual fills in the preceding rolling four-hour buy-limit window. Input item order must not determine the chosen set except as a deterministic tie-break after equal scores.

The old input-order allocator has no current CLI caller. Remove it rather than maintain a second behavioral contract. Keep an experiment seam only if a repository caller and a documented experiment still require it; current repository search shows none.

## Implementation plan

Remove `rankByScore` from `replay`, `replayWithStart`, `runDB`, and `runDBWithStart`. Delete the false branch and always form evaluations for `evaluate.AllocateLive`. Also remove the `RankByScore` field from `backtest.Options` and the `RankByScore: true` line from `cmd/flip/backtest.go`'s struct literal — see the conflict below before you do. The instructions this plan originally carried for `RunDBItems` and `RunDBRanked` are void; both exports are already gone. Update package comments that still describe source iteration order as deciding slot allocation; source order may remain a stable tie-break, but score is the primary ordering.

**This plan contradicts `plans/done/2026_08_30-sweep-pinned-span.md`, and this plan wins.** That plan's Phase 1 deliberately carried `RankByScore` onto `Options` rather than hardcoding `true`, reasoning that `Options` is the shared seam for three sweep plans and a silently-pinned strategy axis on it is the same class of bug that plan exists to remove. The reasoning is sound only while the legacy branch survives. Delete the branch and there is no second behaviour left to pin silently, so the objection dissolves along with it. Resolve it in that direction, and say so in the commit — a later reader who finds only the pinned-span plan will otherwise think the field was removed by accident.

Change `TestReplayCore` and its gated regenerator to call the single production path. Deliberately regenerate the frozen expected blocks, inspect every selected-item and quantity change, and commit only the `want` changes. Do not blindly replace the one-megabyte fixture or regenerate input market data.

Before accepting the existing fixture as sufficient, prove from its cases that at least one cycle has more passing evaluations than available slots or gold and at least one later cycle carries a nonzero recent-buy cap. If the fixture does not exercise one of those facts, add one compact frozen case using the existing market rows with `n_slots=1`, constrained literal gold, and a limit small enough for the prior fill to bind. The expected selected item IDs, order quantities, and P&L are committed literals reviewed from a trace, not values computed inside the assertion.

Do not add another unit test of `evaluate.AllocateLive`; that package already owns its allocation arithmetic. The backtest test must protect that replay actually calls it with the correct cycle resources and recent-buy map. Eliminating the alternate branch gives that connection stronger protection than a mock or duplicated ranking formula.

## Sequence, dependencies, and validation

Land this after persistent-resource accounting if that plan is being implemented in the same program of work, because persistent resources change the arguments passed to `AllocateLive` and will otherwise force two fixture rebaselines. If persistent accounting is deferred, this plan is independently safe and should land promptly.

This plan does not change scoring, size search, tax, fill simulation, or the definition of a rolling buy limit. It intentionally changes only tests and removal of unreachable compatibility behavior; any production backtest output change means a supposedly normal caller was still reaching the legacy branch and must be investigated.

Run `go test ./internal/backtest ./internal/evaluate`, the full internal suite, `go vet ./...`, and all e2e tests. Run a pinned `backtest --source db --trace --json` before and after and require production output to be bit-identical; this should hold, because every reachable path already passes `rankByScore=true` — confirmed during the sweep-pinned-span Phase 1 audit. The frozen fixture `want` blocks will legitimately change, since they are the callers that pass `false`. The recommended implementer is `gpt-5.6-terra` at high effort because fixture review and safe API simplification matter more than novel algorithm work.
