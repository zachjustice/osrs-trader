# Shared scoring with personal allocation and journaling

Status: NOT STARTED
Dependencies: 06, 07
Model: `gpt-6-astra`
Reasoning effort: `xhigh`
Estimated scope: XL (implementation, tests, migration/docs where applicable)

```sh
./code-afk.sh 1 plans/userlogin/2026_09_10-08-personal-recommendations.md --tool codex --model gpt-6-astra --effort xhigh
```

Read `plans/userlogin/README.md` and its shared schema/API contracts before work. Implement only this feature after its dependencies are COMPLETE. The effort covers cross-cutting state, concurrency and data-isolation invariants.

## Outcome

Deliver recommendations and quotes that depend only on the caller's portfolio and preferences while sharing market work. Persist the exact returned recommendations before success.

Read `docs/model.md`, the relevant ADRs, `cmd/flip/pipeline.go`,
`internal/tradelog/web/shortlist.go`, recommendations.go,
`internal/evaluate/prefilter.go`, the evaluate check table, allocation, and
grade readers before edits.

## Implementation

- Replace global live budgets and cached serialized personal shortlist fields with immutable market evaluation snapshots keyed by configured tier. Reuse the existing one-fetch/multiple-tier scheduler.
- Build global admission using server strategy safety checks and the least restrictive permitted personal floors, all members items, no personal blacklist, and no account recent-buy/budget state. Preserve robust prefilter history statistics so personal min-margin admission can be tested from cached data. Do not drop an item globally because one user's config rejects it.
- Extract account-dependent gates into auditable reusable Evaluate checks over cached measurements. Personal request work may apply gates, choose among cached candidate quotes, cap/re-size and allocate with existing Quote.Score, but must not refetch history, fit models, or rebuild fill curves. Retain the quote alternatives needed when a user's floor changes which candidate passes.
- Verify every gate for config dependence; do not merely remove the blacklist and assume all evaluated values are neutral. Prove default-profile results match the existing model using frozen market fixtures.
- Each recommendation request builds an immutable personal config snapshot, reads only that user's recent buys/open offers/holdings, merges request state, applies exclusions with no restore-all fallback, and allocates. Do not mutate shared slices, maps, evaluations or nested ladders.
- Require current spendable gold and available slots; values are already net of live commitments. Derive current-offer exclusions and conservative slot cap from ge_slot_occupancy, including terminal-but-uncollected occupants, not historical nonterminal parents. Detached unresolved offers do not reserve slots; known acquired inventory still informs holdings. Do not charge budget twice. No account-specific gold cached globally.
- Persist request run and exactly returned suggestion quantities/config/predictions atomically. Store request hash and replayable response for required Idempotency-Key. Empty results also journal. Return 500 on failed persistence; stop swallowing recommendation journal failures.
- Use created_at_ms for suggestion grade windows and score_generated_at_ms for freshness. Introduce a semantics value for request-derived samples; imported predictions retain provenance and are selected only when compatible with the analysis. Do not retain historical scheduler/grading implementations. Multiple polls must not accidentally be treated as independent strategy evidence: report/deduplicate calibration by user/item/score snapshot when the analysis requires independent exposures, and retain actual decisions.
- Stop scheduler writing personal runs for a global/default user. Unrequested shared scores have no personal owner. CLI still journals explicitly selected user's runs through step 02.
- Quotes keep bounded on-demand evaluation using per-item/tier/snapshot singleflight and global concurrency 2, with maximum 256 cached entries per tick. Personal quantities/history never enter that cache. Preserve quote behavior for items outside prefilter.
- Limits: recommendations 60/min/user (burst 10), quotes 12/min/user (burst 4), decisions 60/min/user. Maximum cache age twice scheduler interval; missing/stale snapshot is 503. Profile changes cannot force new pipeline work.
- Enable owned decisions with database idempotency and returned-suggestion ownership checks. Backfill offer UUID within the user's ledger using the existing trade-matching rules. Preserve the decision's original device; a later snapshot writer after capture takeover need not be that device.

## HTTP contract

Enable POST /api/recommendations and GET /api/quote/{item_id}; port POST /api/decisions. Implement the JSON recommendation body, mandatory headers, quote queries, target millisecond response timestamps, errors and schemas in API step 08. Port all clients/tests now, including plugin transport DTOs; step 10 adds interactive login. No GET recommendation handler, old timestamp aliases, or optional decision IDs remain.

## Schema contract

Populate step-02 run request_key/hash/response/preference/time columns. No extra global score journal table. Store source=recommendation and versioned semantics. Existing FK/key schema stays unchanged.

## Acceptance

- Two concurrent users with different gold/slots, floors, membership, blacklists, holdings, recent buys and horizons get independently correct results from one scheduler fetch.
- A restrictive user's inputs cannot remove candidates for a permissive user; no shared objects mutate (race test plus deep snapshot equality).
- Recommendation requests and preferences updates execute zero fetch/evaluate hooks; bounded quote calls use singleflight and never execute full pipeline.
- Excluding every item returns [] instead of reintroducing excluded items.
- Same millisecond requests get distinct run IDs; repeated idempotency key/input returns original response; changed input/key reuse is 409.
- Each returned item/quantity matches persisted suggestions and config; decision cannot reference B's run or a missing item.
- Failed journal commit cannot return 200; stale cache cannot be disguised with a fresh timestamp.
- Grading starts from explicit request time, selects compatible semantics and never interprets a target run ID as time; imported records retain their factual timestamps and predictions.
- Full internal suite, race tests for scheduler/HTTP, vet, e2e and Swagger checks pass. Record fixture-based default-profile comparison; this is architectural isolation, not strategy tuning.

## Completion

Record implementation and test evidence in the companion log. Keep this plan as the current design. After acceptance passes, mark COMPLETE, move the plan and log to `plans/done/`, and commit the feature. Test migration and deployment tooling on isolated fixtures.
