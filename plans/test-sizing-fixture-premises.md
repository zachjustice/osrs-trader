# Sizing Fixture Premise Enforcement Plan

Status: PARTIALLY CONFIRMED.

The committed sizing fixtures currently satisfy all of the questioned premises. A targeted verbose run executes `TestSizeQtySearchFindsTheTopOfTheCurve`, `TestSizeQtyPrefersTheBuyLimitForALiquidItem`, and `TestSizeQtySearchPrefersAFillableSize` without skips. `size_qty.json` contains both item 563 and item 21003, the one-unit Twisted bow case expects less than one acquired unit, and a larger grid size is fillable. There is therefore no present sizing implementation failure.

The latent coverage defect is real. `internal/evaluate/sizing_test.go` calls `t.Skip` when either committed item fixture is absent and when either core premise of the fillable-size test stops holding. These are not optional external datasets or environment capabilities. They are checked-in inputs selected specifically to exercise critical sizing branches. A fixture edit or model change can silently convert a regression test into a skipped test while the package remains green.

Change the three missing-fixture branches for item 563 and item 21003 from `t.Skip` to `t.Fatal`. Change the two premise branches in `TestSizeQtySearchPrefersAFillableSize` from `t.Skip` to `t.Fatal`: one-unit acquisition becoming at least one and the grid containing no fillable size both mean the fixture no longer tests the contract stated in its name. Keep the failure messages descriptive and include the observed units or ceiling where useful so a future strategy change can distinguish a real behavior change from fixture corruption.

Do not add new sizing cases while the current fixtures still exercise the named branches. Do not freeze incidental intermediate curve values merely to prevent fixture evolution. The existing tests already assert the critical behavior: a real grid search, smallest size in the score gain band, liquid-item buy-limit selection, and preference for a whole-unit-fillable size. If a future intentional model change invalidates a premise, the right response is to deliberately choose a new committed fixture and review its behavior, not to restore `t.Skip`.

No production source, fixture JSON, sizing constants, or test algorithm should change in this work. Preserve `t.Skip` elsewhere when it guards genuinely optional external experiment data or an unavailable environment; this plan concerns only the five committed-fixture branches in `sizing_test.go`.

Implement the five fatal assertions, run the targeted tests in verbose mode to prove none are currently fatal or skipped, then run the package normally. A review-only check may temporarily rename a fixture key to confirm the test fails, but that mutation must not be committed.

Validate with `go test -count=1 -v ./internal/evaluate -run 'TestSizeQtySearchFindsTheTopOfTheCurve|TestSizeQtyPrefersTheBuyLimitForALiquidItem|TestSizeQtySearchPrefersAFillableSize'`, `go test -count=1 ./internal/evaluate`, and `go vet ./...`. No golden or fixture diff is expected.

Recommended assignment: `gpt-5.6-luna` at medium effort. This is a narrow test-contract hardening task after the premises have already been verified against the current fixture.
