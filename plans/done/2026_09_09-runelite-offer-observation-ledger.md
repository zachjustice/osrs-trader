# RuneLite offer observation ledger

Status: COMPLETE (2026-09-09). The prerequisite server storage/API plan is
complete, and the RuneLite producer now records cumulative observations in a
durable local outbox, snapshots active offers on the fixed UTC five-minute
grid, and sends one acknowledged cross-offer batch. Commit: this task's
`Record RuneLite offer observations` commit.

## Goal

Record the most detailed offer history RuneLite can actually observe. Preserve
each cumulative fill change and a five-minute proof that every active offer was
still observed. Send one batch across all offers after each five-minute market
boundary.

Do not hard-code the current trade-horizon tiers into the data. Do not save only
15, 30, 120, and 240-minute checkpoints. Later code must be able to evaluate a
new horizon without changing the producer first.

## Observation contract

For each tracked offer, append an observation when:

- the plugin sees the offer posted;
- cumulative `qty_filled` changes;
- cumulative `spent` changes;
- the GE state changes;
- the offer reaches a terminal state;
- a five-minute boundary arrives while the offer remains active, even if none
  of its values changed.

`GrandExchangeOfferChanged` reports cumulative state. It does not promise one
callback for each individual unit. Describe the records as observed cumulative
changes, not exact game-server trade timestamps.

Give every observation a stable `event_id` and an `offer_seq` that increases
within its offer. Preserve both values across retries and restarts. Store the
client observation time, cumulative fill quantity, cumulative spent gold,
state, and observation kind. Suppress exact duplicate callbacks. Do not collapse
distinct cumulative changes into one horizon-specific record.

Create five-minute snapshots on the RuneLite client thread. Align them to the
same UTC `:00`, `:05`, `:10`, and similar boundaries used by Wiki market data.
Snapshot every active offer, including offers with no new fills. An unchanged
snapshot proves that RuneLite was present and still saw the same quantity.

An offer adopted after login keeps its unknown post time. Record later
observations, but do not invent a post event or activity during the offline gap.
Reattach the prior uuid when the existing strict slot/item/side/price/quantity
match succeeds.

## Durable outbox

Observation delivery is irreplaceable. Add a durable local outbox separate from
the current compacted offer snapshot. An event enters the outbox before it can
be sent. A crash, plugin restart, server outage, or lost HTTP response must not
lose it.

Do not clear the outbox during ordinary `trades.json` compaction. Remove only
event IDs that the server explicitly acknowledges after commit. Replay the
remaining events on startup. Preserve event IDs across every retry.

When the server names an event in `rejected_events`, append the complete event
and rejection reason to a durable dead-letter JSONL file before removing it from
the normal outbox. Log the rejection. Do not retry a permanently rejected event
forever. An HTTP failure, an unreadable response, or an event absent from both
response lists is not a permanent rejection and stays in the normal outbox.

Keep the existing current/final offer history behavior for FIFO flip matching.
The observation ledger supplements `trades.json`; it does not replace the parent
offer record.

## Cross-offer API batching

Use one scheduled observation request after each five-minute boundary. Put all
pending observations from all eight GE slots into that one request. Include any
parent offer rows the server needs for the same transaction.

Do not send one request per offer. Do not send one request for each fill callback.
Replace the current immediate post/terminal offer-event push with this shared
schedule. Parent offer updates and observations use the same cross-offer batch.
A terminal event joins the next shared batch. The resulting web and decision-link
state can lag by up to five minutes; that is an accepted tradeoff. A normal plugin
shutdown may try one final shared flush, but a failed shutdown flush must leave
the outbox intact.

If a batch fails, keep every unacknowledged event and retry it with the next
five-minute batch. If a response accepts only part of a batch, remove only the
named event IDs. Put a measured safety bound on one request body if necessary;
carry excess pending events into a later shared batch instead of dropping them.

Log the observation count, offer count, encoded byte size, and remaining outbox
count for each batch. Warn on a named high-water mark. These measurements decide
whether a later coalescing design is necessary. Do not discard or merge distinct
fill changes before real callback volume demonstrates a problem.

## Tests

Use deterministic clock and client-thread seams. Pin these cases:

- post, zero fill, partial fills, full fill, cancel, and terminal observations;
- several filled units reported in one cumulative callback;
- `offer_seq` increases per offer and survives restart and retry;
- identical repeated callbacks do not create new events;
- an unchanged active offer receives a snapshot at every five-minute boundary;
- boundaries use the fixed UTC five-minute grid;
- all observations from several slots enter one API request;
- no callback causes an immediate per-offer observation request;
- post and terminal parent-offer updates wait for the same shared batch;
- a failed batch remains in the durable outbox;
- a partial acknowledgement removes only named event IDs;
- a permanently rejected event moves to the durable dead-letter file and stops
  retrying;
- transport and response failures never move an event to dead-letter;
- restart replays unacknowledged events with the same IDs;
- `trades.json` compaction cannot clear the observation outbox;
- an adopted offer does not gain a fabricated post time;
- slot replacement cannot attach an old offer's observations to a new uuid;
- normal shutdown tries one shared flush without losing a failed batch;
- batch metrics report observation count, offer count, encoded bytes, and
  remaining outbox count without changing the payload.

Update the `OfferTracker`, outbox, and pusher design comments. Update the root
offer-history documentation to distinguish the final offer snapshot from the
append-only observation ledger.

## Validation

Run the RuneLite plugin's full Gradle test suite and documented plugin build.
Record the exact commands and results in this plan or a companion log.

Do not change `calibrate-fill` or either queue-share constant in this task.

## Implementation evidence

`OfferTracker` preserves the existing compact post/terminal `trades.json`
history while recording a separate append-only observation for a watched post,
each cumulative fill/spent/state change, terminal state, and every unchanged
active-offer boundary snapshot. A deterministic clock/grid seam pins the UTC
schedule. Adopted offers retain an unknown post time and start with a snapshot,
not a fabricated post. Strict slot identity checks prevent a replacement offer
from inheriting the prior uuid.

`OfferObservationOutbox` fsyncs each complete event and normalized parent row
before its client callback returns. It is independent of both `trades.json` and
`trades.wal.jsonl`. `OfferObservationSequences` retains per-offer sequence high
water marks after acknowledged events leave the outbox; startup also reconciles
against any pending events. Stable event IDs and sequences therefore survive
transport retry, response loss, compaction, acknowledgement, and restart.

`OfferPusher` no longer sends callback-local `/api/offers` requests. The first
RuneLite `GameTick` after a five-minute boundary schedules one bounded
`POST /api/offer-observations` request containing pending observations and the
latest parent for every represented offer. The 1 MiB request bound carries
excess events forward. It removes only named acknowledgement IDs. Named
permanent rejections are fsynced with the complete event and reason to
`offer-observations.dead-letter.jsonl` before removal. Transport errors,
unreadable/malformed responses, mismatched batch IDs, and unnamed events remain
pending. Each attempt logs observation count, offer count, encoded bytes, and
remaining outbox count; 10,000 pending events is the named high-water warning.
A normal shutdown attempts one final shared flush without clearing a failed
batch.

Tests cover zero/partial/multi-unit/full/cancel/terminal observations, spent and
state changes, duplicate callbacks, sequence restart and retry, UTC boundaries,
unchanged snapshots, cross-slot batching, deferred parent updates, partial
acknowledgement, dead-letter rules, response/transport failure, restart replay,
compaction independence, adoption, slot replacement, shutdown, request size,
and metrics.

Verification (2026-09-09):

```sh
cd runelite-plugin && ./gradlew test --no-daemon
cd runelite-plugin && ./gradlew build --no-daemon
git diff --check
```

All commands pass. The full Gradle suite ran 114 tests with zero failures or
errors, and the documented build produced `build/libs/flip-copilot.jar`.
`calibrate-fill`, `BuyQueueShare`, and `SellQueueShare` were not changed.
