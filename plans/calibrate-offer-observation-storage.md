# Offer observation storage and batch API

Status: COMPLETE (2026-09-09). Journal schema version 6 adds the append-only
`ge_offer_observations` table, its parent-offer foreign key, unique
`(offer_uuid, offer_seq)` identity, and the
`(offer_uuid, observed_at_ms, offer_seq)` reconstruction index. The server now
accepts normalized cross-offer batches at `POST /api/offer-observations`,
upserts all parent offers before validating and inserting observations in one
transaction, and returns durable acknowledgements only after commit. The
legacy `POST /api/offers` and `GET /api/offers` contracts remain unchanged.
Commit: this task's `Store append-only offer observations` commit.

## Goal

Add an append-only ledger of RuneLite observations for each GE offer. Store the
raw observations. Do not reduce them to the current trade horizons or to
five-minute aggregates when they enter the server. Later analysis must be able
to calculate new horizons and new bucket sizes without collecting the data
again.

One observation records what RuneLite knew at one time. It has:

- a stable `event_id` generated once by the plugin and reused on every retry;
- `offer_uuid`;
- `offer_seq`, a stable sequence number that increases within one offer;
- `observed_at_ms` from the RuneLite client;
- cumulative `qty_filled`;
- nullable cumulative `spent`;
- the observed GE `state`;
- `kind`: `posted`, `fill_change`, `snapshot`, or `terminal`;
- `imported_at` from the server.

Use cumulative quantities, not deltas. A later cumulative observation remains
useful if an earlier request is delayed, duplicated, or lost.

## Journal schema

Add `ge_offer_observations` to `journal.db`. Keep it in `internal/journal` next
to `ge_offers`, because both are irreplaceable operator data. Use `event_id` as
the primary key, a foreign key from `offer_uuid` to `ge_offers(uuid)`, and a
unique key on `(offer_uuid, offer_seq)`. Add an index on
`(offer_uuid, observed_at_ms, offer_seq)` for reconstructing one offer in time
order.

Bump `journal.SchemaVersion` from 5 to 6. Add and test an additive v5-to-v6
migration. A real v5-shaped database with existing offers must open without
losing or changing any row. Preserve the too-new downgrade guard.

Reject an observation whose cumulative quantity is negative or exceeds the
offer's total quantity. Events can arrive out of order after a retry, so compare
cumulative quantities in `offer_seq` order, not insertion order. Require
`observed_at_ms` to be nondecreasing with `offer_seq`. Accept a late-arriving
older observation when it fits between its sequence neighbors. Reject an event
only when its quantity would make the sequence-ordered history decrease.
Repeated delivery of the same `event_id` is an idempotent success. Never rewrite
an accepted historical observation from a newer snapshot of the parent offer.

## Batch API

Add `POST /api/offer-observations`. Its JSON object contains a `batch_id`, the
client's `sent_at_ms`, an `offers` array of current parent offer rows, and an
`observations` array of pending observations from every GE slot. The response
echoes `batch_id`, returns `acknowledged_event_ids`, and returns
`rejected_events` with an event id and reason. Document the normalized request
and response types in Swagger.

Keep the existing `POST /api/offers` contract working for older plugins. Keep
`GET /api/offers` unchanged. The new endpoint must:

1. upsert all parent offers before their observations in one transaction;
2. accept observations from many different `offer_uuid` values in one body;
3. return the exact accepted/already-present `event_id` values;
4. acknowledge an event only after the SQLite transaction commits;
5. make a retry of the whole batch harmless;
6. put each permanently malformed event in `rejected_events` without
   acknowledging it;
7. apply the existing HTTP body-size guard to the complete batch.

The response is the durable-outbox acknowledgement. The plugin will remove only
the event IDs named by a successful response. Valid events in a partially valid
batch may commit together. Validate every event first, insert the valid subset
in one transaction, and acknowledge it only after that transaction commits. A
request whose envelope cannot be parsed returns no event acknowledgements.

If a public HTTP shape changes, update the swag annotations, doc-only types,
generated OpenAPI files, and e2e contract in the same change.

## Tests

Pin these cases:

- a v5 database migrates to v6 and preserves its existing `ge_offers` rows;
- a fresh database creates the observation table and foreign key;
- cumulative zero, partial, and full observations round-trip;
- nullable `spent` round-trips;
- repeated `event_id` delivery does not duplicate a row;
- `(offer_uuid, offer_seq)` cannot identify two different events;
- out-of-order delivery is accepted when the sequence-ordered quantities remain
  monotonic;
- `observed_at_ms` cannot move backward with `offer_seq`;
- cumulative quantity cannot move backward in sequence order or exceed
  `qty_total`;
- one request stores observations for several offer UUIDs;
- parent offers are available before foreign-key-checked observations insert;
- the response acknowledges only committed event IDs;
- a partially valid batch acknowledges its committed events and reports its
  rejected events with reasons;
- retrying the complete response-lost batch is harmless;
- the legacy offer endpoint and legacy JSON remain unchanged.

## Validation

Run:

```sh
go test -count=1 ./internal/journal ./internal/tradelog/offers ./internal/tradelog/web
go vet ./...
cd e2e && go test ./...
```

Update this plan's status with the schema version, API route, tests, and commit.
Do not tune `BuyQueueShare`, `SellQueueShare`, `CandidateRates`, or calibration
thresholds.

## Implementation evidence

The v5-to-v6 migration test hand-builds a v5 database, preserves every field of
an existing `ge_offers` row, and inserts a foreign-keyed observation after
migration. Fresh-schema tests pin the foreign key and reconstruction index.
Store tests cover cumulative zero, partial, and full quantities; nullable
`spent`; immutable `event_id` retries; sequence-key conflicts; valid late
insertion between existing sequence neighbors; quantity and observation-time
monotonicity; parent quantity bounds; multiple offer UUIDs; and partially valid
batches. Handler and black-box e2e tests cover normalized parent-first writes,
per-event decode rejection, exact post-commit acknowledgement IDs, whole-batch
retry, the complete request-body limit, and an unchanged legacy offer response.
Swagger annotations, documentation-only request/response types, and all three
generated OpenAPI artifacts include the new route.

Verification (2026-09-09):

```sh
go test -count=1 ./internal/journal ./internal/tradelog/offers ./internal/tradelog/web
go vet ./...
cd e2e && go test -count=1 ./...
git diff --check
```

All commands pass. No RuneLite producer, `calibrate-fill`, queue-share,
candidate-rate, or calibration-threshold code changed.
