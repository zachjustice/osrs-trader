# Plan: change how the plugin asks for recommendations

## About this plan

This plan changes the way the RuneLite plugin asks the server for trades. It
does not change the way the server scores items. It does not change the
recurring job that runs the pipeline.

Read `CLAUDE.md` first. Read `PLAN.md` if you touch a score or a filter. This
plan touches neither.

Do the changes in order. Each change is one commit.

## Words used in this plan

**Pipeline.** The pipeline is the full fetch step, prefilter step, and
evaluate step. It costs about 4 seconds of CPU and about 200 HTTP requests.

**Recurring job.** The recurring job is the background loop in
`internal/tradelog/web/shortlist.go`. It runs the pipeline every 300 seconds
and saves the result in memory.

**Evaluated set.** The evaluated set is the list of items the last pipeline
run scored. The server holds it in memory as `liveShortlistPicks`.

**Allocation.** Allocation is the step that turns the evaluated set into a
list of trades to place. `evaluate.AllocateLive` does this step. It walks the
ranked items. It subtracts gold and one slot for each item it picks.

**Portfolio.** The portfolio is the list of trades allocation returns. Each
trade in the portfolio assumes you place every trade above it.

**Skip.** A skip is the operator's choice not to trade an item now.

**Skip list.** The skip list is the set of item IDs the operator skipped in
this session.

**Session.** A session starts when the player logs in. A world hop does not
start a new session.

**Offer price.** The offer price is the price the operator types into the GE.
It is a limit. A buy offer fills at that price or below it.

**Fill price.** The fill price is the price the operator really pays or
receives. Divide the gold moved by the number of units filled.

## The problem

The server builds a portfolio. The plugin shows one item at a time from that
portfolio. These two things do not agree.

Allocation gives item 3 the gold that is left after items 1 and 2. So item 3
is small. If the operator skips items 1 and 2, item 3 stays small. The gold is
free, but no item uses it.

The plugin hides the skip from the server. `candidateIndex` is a pointer in
the plugin. The server never sees it. So the server cannot fix the size.

The result is bad advice late in a session. The tool suggests a cheap, slow
item like air runes. The operator has gold for a better item.

## The decision

Keep the recurring job. It is correct and it is cheap enough.

Change the query. The plugin sends its gold and its skip list to the server.
The server runs allocation again over the evaluated set, without the skipped
items. Every remaining item gets the right size.

This work is cheap. It does not fetch data. It does not score items. The
server already does the same re-fit in `refreshLiveBudget` after each offer.

## Shared rules for every change

Do not add a key to `internal/config`. `CLAUDE.md` forbids new knobs. Put a
new number in a named constant, in the package that owns it.

Update `conformance/` in the same commit. `CLAUDE.md` requires this for any
change to an HTTP shape.

Run these three commands before each commit:

```sh
go vet ./...
go test ./internal/...
cd conformance && go test ./...
```

Do not change the `semantics` value in `journal.db`. The meaning of each
suggestion column stays the same. Only the writer changes.

## Change 1 — Add the recommendations endpoint

### What is wrong now

`GET /api/live-shortlist` takes no input. The server decides the operator's
gold on its own. `resolveRemainingGold` reads `liveGold`. The plugin sets
`liveGold` through `POST /api/gold`.

`liveGold` never expires. Its own doc comment says so. The plugin also skips
the push when the coin count did not move, and it does not reset the count on
logout. So the server can size every trade against an old number for hours.

### What to do

Add `GET /api/recommendations`. Give it these query parameters:

- `gold` — the operator's coin count right now. Required.
- `slots` — the number of free GE slots. Optional. The server reads open
  offers when this is absent.

Run allocation with the gold from the request. Do not read `liveGold`.

Return the whole portfolio, in rank order. Use the same item shape
`/api/live-shortlist` returns today. Add `run_id` and `generated_at` so the
caller can see how old the scores are.

Return an error if `gold` is absent. Do not guess.

Keep `/api/live-shortlist` for now. Change 7 removes it.

### How to check

Add a conformance test. Ask for recommendations with a small `gold`. Ask again
with a large `gold`. The quantities must grow. The item order may change.

## Change 2 — Accept a skip list

### What is wrong now

The server cannot see a skip. So it cannot give the skipped gold to another
item.

### What to do

Add a `skip` query parameter to `GET /api/recommendations`. It holds item IDs,
separated by commas.

Remove every skipped item from the evaluated set before allocation. Then run
allocation. The items that remain share all the gold.

Also remove items the operator is already buying. The plugin sends these in
the same way, in a `holding` parameter. Today the plugin hides these items
after the fact, in `ensureCandidateEligible`. The server must not suggest them
at all.

Guard the empty case. If the skip list removes every item, ignore the skip
list and allocate again. An empty panel is worse than a repeated suggestion.

### How to check

Add a conformance test. Ask for recommendations. Note the second item and its
quantity. Ask again with the first item in `skip`. The second item must move
to the front. Its quantity must be the same or larger.

Add a second test. Put every returned item in `skip`. The response must not be
empty.

## Change 3 — Change when the plugin asks

### What is wrong now

`FlipCopilotPlugin` polls every 12 seconds (`SHORTLIST_POLL_SECONDS`). It polls
whether or not anything changed. It also holds the skip pointer itself, in
`candidateIndex`.

### What to do

Hold the skip list in the plugin, as a set of item IDs. Clear it at login. Use
the same login test the Stats card uses, in `lastGameState`. A world hop must
not clear it.

Ask the server for recommendations on these events:

- The operator opens the panel.
- The operator skips an item.
- The operator places an offer.
- An offer fills or the operator cancels it.
- The player logs in.

Also ask every 10 minutes while the panel is idle. This catches a new score
run when the operator does nothing.

Send the live coin count on every request. Read it from the inventory, the
same place `onItemContainerChanged` reads it now.

Delete `candidateIndex`. The plugin shows the first item the server returns.
A skip adds an ID to the skip list and asks again.

### How to check

Log in. Open the panel. Skip the first item. The second item must move to the
front, and its quantity must grow. Do the same test again with an empty
inventory. The panel must show fewer items or none.

## Change 4 — Keep the item on screen

### What is wrong now

Nothing is wrong yet. This change protects the behaviour the operator wants
after change 3 lands.

### What to do

Never remove the item on screen. A new response must not replace it.

If the new response holds the same item, update its numbers in place. Use a
small animation. Update `buy`, `sell`, `qty`, `net_unit`, and `e_profit`.

Also update the failure reason. If the item now fails a filter, show the
reason next to the numbers. Do not remove the card. The operator sees the bad
margin in the numbers and decides.

Show a "stale" mark when `generated_at` is more than 300 seconds old. Read the
age from the response. Do not guess it from the poll interval.

Update the rest of the list without a mark and without an animation.

### How to check

Open the panel. Wait for a score run. The item on screen must stay. Its
numbers must change. Check that a rejected item shows its reason and stays.

## Change 5 — Write the live path to the journal

### What is wrong now

Only `cmd/flip/run.go` calls `journal.RecordRun`. The recurring job writes
nothing.

So `flip grade` grades only the runs the operator types by hand. It never
grades the advice the plugin gives. The improvement loop in `CLAUDE.md` misses
the path the operator actually trades from.

### What to do

Call `journal.RecordRun` at the end of `RunPipelineTick`. Write one `runs` row
and one `suggestions` row for each item in the evaluated set that passed.

Use the same `journal.Suggestion` fields `flip run` uses. Do not add a column.
Do not change `semantics`.

Write the rows before allocation. Allocation depends on the operator's gold,
and the same score run serves many requests with different gold. Journal the
score, not the size.

Keep the row count sane. One run every 300 seconds is 288 rows a day. This is
more than `flip run` writes, but the tables hold no index and the reads are
range scans. Watch the file size after a week.

### How to check

Start `flip web`. Wait for two score runs. Query `journal.db`. There must be
two `runs` rows with the correct `semantics`. Run `flip grade` after the
horizon and the sell window pass. It must score those rows.

## Change 6 — Record the real fill price

### What is wrong now

`ge_offers.price` holds the offer price. It does not hold the fill price.

`OfferTracker.persist` writes `offer.getPrice()`. That is the price the
operator typed. The GE fills a buy offer at that price or below it. It refunds
the difference. So the real cost can be lower than the stored price.

RuneLite gives the real number. `GrandExchangeOffer.getSpent()` returns the
gold moved so far. The plugin never reads it.

This error spreads past the journal. `MatchedLot.Profit()` in
`internal/tradelog/matching` computes profit from `BuyPrice` and `SellPrice`.
Both come from `ge_offers.price`. So the flip log and the Stats card report
profit from the offer price, not from the fill price.

### What to do

Read `offer.getSpent()` in `OfferTracker.persist`. Store it in a new
`OfferRecord` field. Name the JSON key `sp`.

Add a `spent` column to `ge_offers`. Allow NULL. Old rows have no value, and
the plugin cannot rebuild one.

Raise `journal.SchemaVersion` by one. `journal.db` is the irreplaceable
operator record. A schema change needs the version bump.

Add a `FillPrice()` method to `matching.Offer`. Return `spent / qty_filled`
when `spent` is present. Return `price` when it is absent. Use `FillPrice()`
in `MatchedLot`, not `Price`.

Do not delete the `price` column. Keep both. The gap between the offer price
and the fill price is a real signal. It says the operator's buy price was
higher than the market needed.

### How to check

Place a buy offer above the current insta-sell price. Let it fill. Query
`ge_offers`. The `spent` value divided by `qty_filled` must be lower than
`price`.

Add a unit test in `internal/tradelog/matching`. Build one lot with `spent`
and one without. The profit must differ.

## Change 7 — Record what the operator does

### What is wrong now

The tool records what it suggested. It does not record what the operator
chose. So `/tune` cannot learn that the operator always skips a class of item.

Nothing links an offer to the run that suggested it. So you cannot join a
prediction to its outcome. You can only guess from the item ID and the time.

### What to do

Add a `decisions` table to `journal.db`. Give it these columns:

- `decided_at` — the unix time in milliseconds.
- `run_id` — the score run the operator saw. Add a foreign key to `runs`.
- `item_id` — the item.
- `action` — the text `accept` or `skip`.
- `buy`, `sell`, `qty`, `net_unit` — the numbers on screen at that moment.
- `offer_uuid` — the offer this decision produced. Allow NULL.

Add `POST /api/decisions`. Accept one decision for each request.

Send `accept` when the operator places an offer for the item on screen. Send
`skip` when the operator skips.

Fill `offer_uuid` in a second step. The plugin does not know the UUID at the
moment of the click. `OfferTracker` assigns it when the offer appears in a GE
slot. So the plugin sends the UUID with the next offer push. The server
matches it to the newest `accept` row for that item with no UUID.

Do not block the panel on this request. A failed decision write must not stop
a recommendation.

Raise `journal.SchemaVersion` by one again, or fold this table into the bump
from change 6 if you ship both together.

### How to check

Skip three items. Place one offer. Query the `decisions` table. There must be
three `skip` rows and one `accept` row. Each row must hold the numbers that
were on screen.

Wait for the offer to reach a GE slot. Query the table again. The `accept` row
must now hold an `offer_uuid`. Join that UUID to `ge_offers`. The join must
return one row.

## Change 8 — Remove the old path

### What to do

Delete `POST /api/gold`, `liveGold`, and `resolveRemainingGold`. Nothing reads
them after change 1 and change 3.

Delete `GET /api/live-shortlist` after the plugin stops calling it. Move the
web SPA to `GET /api/recommendations` first. The SPA sends the gold figure
from the config.

Delete `lastReportedGold` from the plugin.

Remove the conformance tests for the deleted routes. Add the new routes to the
golden files. Re-baseline the golden files as `conformance/README.md` says.

### How to check

Grep for `liveGold`, `handlePushGold`, and `live-shortlist`. There must be no
hits outside a changelog. Run the full conformance suite.

## Not in this plan

These ideas came up and this plan drops them. Do not build them.

Do not make the pipeline run on an event. The recurring job is correct.

Do not build a queue of three items with a refill step. The server returns the
whole portfolio, so a queue adds nothing.

Do not hold a session on the server. The plugin sends its state in each
request.

Do not add a cheap re-score step from `/latest` or `/5m`. The suggested prices
come from the cleaned 5-minute series, not from `/latest`. A refresh from
`/latest` returns the same prices.

Do not add a risk setting or a trade-time setting yet. The next section says
how to add them later.

## Later — per-operator settings

The operator may want a risk level or a target trade time later. One recurring
job still serves this. The pipeline splits in a useful way.

These steps do not depend on the operator: the three market fetches, the
prefilter, the 200 timeseries fetches, the Hampel clean, the Theil-Sen slope,
and the OU fit. The prefilter reads only `MinNetMargin`, `BlacklistIDs`, and
`Members`.

These steps do depend on the operator: the q-grid loop in `quoteAt`, which
reads `HorizonHours` and `SellWindowHours`, and allocation, which reads gold
and slots. Both are pure CPU over data already in memory.

So cache the cleaned series and the fitted values. Run the q-grid and the
allocation for each request. Measure the q-grid cost first. If it is slow, the
job can score each of the few horizon values ahead of time.

## Open question — why the tool suggests air runes

The cause is not known. Measure it after change 5, change 6, and change 7
land. The journal then holds the score run, the operator's choice, and the
real fill price.

These are the candidates, in the order of suspicion:

1. `liveGold` was frozen, so the gold figure was too small. Change 1 removes
   this cause.
2. `CapQuoteToBudget` returned nil for the better items, so allocation dropped
   them with `continue` and no record.
3. The trailing 4-hour buy limit was spent on the better items.
4. The fill probability for a fast, thin item is too high, so the score is
   wrong. This one is a `/tune` job, not a code change here.

Do not tune the model before the measurement. Cause 1 and cause 2 look like
cause 4 in the shortlist.
