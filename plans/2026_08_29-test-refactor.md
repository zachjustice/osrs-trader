# Test Refactor
Date: Aug 29 2026

The work should proceed in dependency order so tests establish the intended contract
before production behavior and goldens are changed. Agents touching the same package
should work sequentially, especially internal/estimators, internal/backtest, internal/
journal, and the already-modified test files. Every agent should inspect the existing
working-tree diff first and preserve those user changes.

### Establish the backtest contract

First, assign the API backtest/default-window problem to gpt-5.6-sol at xhigh effort. The
agent should reconcile the documented coarse API backtest with the API’s approximately 30
hours of 5m data. The likely design is to use the longer 1h history for coarse API
outcomes while retaining 5m replay for DB mode, but the agent must confirm this against
`docs/model.md`. Add one black-box e2e test that runs flip backtest --source api with untouched
default horizons and requires a nonempty calibration report. Add one narrowly pinned
JSON/trace assertion for selected item IDs and aggregate calibration values. Expected
values must be literal fixture baselines, not calculated using backtest functions.

Next, assign historical universe selection to gpt-5.6-sol at xhigh effort. Candidate
selection must use only information available at each cycle. Add two metamorphic tests:
one for API mode showing that appending post-cycle /1h data cannot change an earlier
trace, and one for DB mode showing that adding future volume cannot change the earlier
candidate universe. These tests should compare earlier item IDs, quantities, and prices,
not merely cycle counts. The implementation should eliminate current-time prefiltering
and full-period volume ranking where those introduce future information.

Then assign causal fill sequencing to gpt-5.6-sol at xhigh effort. Define when selling
begins: after the buy order fills completely, or after the buy window closes and the
remaining buy is cancelled. Update SimulateFlip to walk buys and sells chronologically so
cumulative sold units never exceed inventory held at that timestamp. Add one small, hand-
authored timeline test with a buy fill, intervening sell liquidity, and a later buy fill.
Its expected fill timestamps and quantities must be literal and independent of FillCurve,
SellFillCurve, or another simulator. Existing parity tests may remain, but they cannot be
the sole oracle.

After causal event behavior is settled, assign persistent replay resources to gpt-5.6-sol
at xhigh effort. Introduce explicit open-order and held-inventory state across cycles. A
slot should remain occupied until the relevant buy or sell terminal event, and gold
should remain reserved while committed to an open buy or inventory. Add one two-cycle
replay test where cycle one remains unresolved and cycle two cannot reuse its slot or
capital. Add a complementary case where the first trade resolves before cycle two and the
resources become available. Avoid a broad state-machine matrix unless implementation
reveals another materially distinct terminal path.

Once those changes stabilize, assign replay allocation parity to gpt-5.6-terra at high
effort. Change the primary replay fixture and regenerator to exercise rankByScore=true,
matching production. The fixture should contain multiple passing items, constrained gold
and slots, and a prior buy inside the rolling four-hour limit. Assert selected order,
quantities, and trace economics. Keep the legacy allocator only if it remains callable
for a real compatibility reason; otherwise remove it and its test instead of maintaining
dead-path coverage.

Assign replay summary arithmetic to gpt-5.6-terra at high effort. Correct predicted sell-
touch aggregation so predicted and realized rates share the bought-conditioned
population. Add one test containing a no-buy/high-pSell row and a bought/low-pSell row,
with literal expected denominators and averages. Correct max drawdown to include initial
zero equity, with a minimal [-100, +50] test expecting a drawdown of 100. Define
unresolved leftover valuation explicitly; test one bought-but-unsold case with no exit
bid and require either a conservative mark or a surfaced unresolved-exposure result,
never implicit break-even.

Assign --top-n validation to gpt-5.6-luna at medium effort. Validate positive values at
the CLI boundary before either source runs. Add one command-level test for --top-n=-1
requiring a clean nonzero validation error without network access. There is no need for
separate API and DB tests once validation happens before source dispatch.

### Repair calibration tests

Assign collection-coverage semantics to gpt-5.6-sol at high effort. Calibration should
determine whether a timestamp was collected from global market-window coverage, while
treating an absent target-item row in a covered window as zero item volume. Add an
integration-style package test that seeds enough other-item rows to mark every window
collected, omits the target item from one window, and verifies that the offer is retained
rather than counted as insufficient coverage. Do not calculate expected coverage by
calling the calibration helper being tested.

The same agent should review posting-bucket alignment while changing coverage. If partial
buckets remain included, weight them by actual overlap; otherwise restrict the window to
fully observable post-offer buckets. Add one boundary test where an offer is posted one
minute before a bucket ends and ensure pre-posting volume is not credited. This is a
distinct temporal edge case and should not be folded into a large synthetic calibration
sweep.

### Make the e2e harness trustworthy

Assign numeric assertion hardening to gpt-5.6-luna at medium effort. Update ApproxEqual
to reject one-sided NaN, define infinity handling, and retain equality only for two
expected NaN values where explicitly allowed. Add a small table-driven helper test using
literal finite, NaN, and infinity pairs. Tighten shortlist goldens so displayed integer
prices and quantities compare exactly, displayed scores differ by at most one unit, and
one-decimal values use a formatting-sized tolerance. Do not replace these with values
recomputed through production estimators.

Assign decision schema and idempotency to gpt-5.6-sol at high effort. Update the normal
e2e harness schema to v5 with decision_id; retain a separately named v4 fixture solely
for migration testing. Add a unit migration test that hand-creates a genuine v4 database
with an existing decision row, opens it under current code, verifies preservation,
inserts a non-null decision ID, and reopens it. Add one e2e test that POSTs the same
decision_id twice and asserts recorded: true, then recorded: false, with exactly one
stored row. Add invalid-ID cases only for blank and oversized IDs because those are
meaningful API boundaries; lower-level UTF-8 cases already belong in journal tests.

Assign recommendation contract coverage to gpt-5.6-sol at high effort. Split hard
holdings exclusions from soft skip exclusions. Skip-all may retain its documented
fallback if desired, but held items must never reappear. Add one recent-buy test
requiring remaining_buy_limit to reflect the ledger, qty to respect it, and full_qty to
remain the uncapped quantity. Add one holding exclusion test and one slots=0 test. Extend
the existing field-contract assertion to include full_qty and remaining_buy_limit; do not
create another redundant field-shape test.

Assign the home-directory test fix to gpt-5.6-luna at medium effort. Set HOME to
t.TempDir() before calling os.UserHomeDir or ExpandUser, and perform all writes there.
Keep the existing behavioral assertion; no additional test is needed.

Assign the schema-too-new assertion fix to gpt-5.6-luna at medium effort. Rewrite the
current e2e assertion so it independently requires a nonzero exit, rejects “No journaled
suggestions found,” and requires the combined output to mention the unsupported version
or schema mismatch. Keep this as one test.

Assign Swagger reachability to gpt-5.6-luna at medium effort. Add one real-server e2e
test that requests /swagger/index.html and /swagger/doc.json, requires 200 responses, and
parses the JSON document. The internal Swagger contract test already checks detailed
path/method alignment, so the e2e test should only prove that the compiled binary
registers and serves the routes.

### Remove tautological unit coverage

Assign grade decision deduplication to gpt-5.6-terra at high effort. Seed duplicate
decision-ID rows directly with SQL so the setup bypasses Journal.InsertDecision and
reaches DecisionCalibration unchanged. Assert that grading counts one skip. Keep the
journal insertion test separately focused on write-time idempotency. Expected Wilson
bounds in this test should be literal precomputed numbers or omitted if interval math is
already tested independently; do not call WilsonInterval to derive its own expected
output.

Assign the full evaluation fixture repair to gpt-5.6-terra at high effort. Extend the
existing frozen fixture and assertions to cover LatestLow, SellH, and SellComplete,
including one thin-sell case where the sell values are nontrivial. Use committed literal
fixture values obtained from a deliberate baseline review, not values generated during
every test run. Do not add separate field-by-field tests when the existing full
evaluation contract is the appropriate home.

Assign sizing-test skip removal to gpt-5.6-luna at medium effort. Missing committed
fixture items or vanished fillability premises should call t.Fatal, because those
conditions mean the intended critical path is no longer tested. Preserve t.Skip only for
genuinely optional external experiment datasets. No new sizing cases are needed unless
converting a skip reveals that the existing fixture never exercised its stated branch.

### Final integration

Finish with a dedicated integration agent using gpt-5.6-terra at high effort. This agent
should review all fixture and golden diffs, ensure every behavioral rebaseline is
explained by an intentional model change, and run go test -count=1 ./internal/..., go
test -count=1 ./cmd/flip, go vet ./..., and the full e2e module. Run go test -race
specifically for internal/journal and internal/tradelog/web, where decision serialization
and scheduler concurrency matter. Run the seeded offline DB backtest and verify P&L
reconciliation. Do not run live API calibration as a release gate; the hermetic API
fixture should establish the command contract, while live backtests remain an evidence-
gathering step.
