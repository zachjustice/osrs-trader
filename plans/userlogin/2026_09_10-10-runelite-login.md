# RuneLite browser login and account-bound delivery

Status: NOT STARTED
Dependencies: 05, 06, 08, 09
Model: `gpt-6-astra`
Reasoning effort: `xhigh`
Estimated scope: XL (implementation, tests, migration/docs where applicable)

```sh
./code-afk.sh 1 plans/userlogin/2026_09_10-10-runelite-login.md --tool codex --model gpt-6-astra --effort xhigh
```

Read `plans/userlogin/README.md` and its shared schema/API contracts before work. Implement only this feature after its dependencies are COMPLETE. The effort covers cross-cutting state, concurrency and data-isolation invariants.

## Outcome

Let RuneLite connect to the remote service through browser approval, securely maintain credentials, and preserve the correct owner's durable outbox across failures and account switches.

Read `runelite-plugin/CLAUDE.md`, FlipApiClient, OfferTracker, OfferPusher, outbox/sequences classes, and existing ledger tests before editing.

## Implementation

- Add remote server-origin configuration and a clear Log in / active account / Log out UI. Require HTTPS except explicit loopback development; reject URLs containing credentials/query/fragment. Changing origin clears in-memory auth and selects a separate credential/outbox partition.
- Reuse OkHttp/Gson and RuneLite browser utilities. Implement RFC device request/polling against step 05, respect pending/slow_down/expiry/denial and cancellation. Never ask for a website password inside RuneLite.
- Verify Java 11/RuneLite packaging compatibility of java-keyring (or a vetted equivalent OS-store library). Pin the dependency. Store refresh token by normalized origin and device/account identity in the OS store. Access tokens are memory-only. If secure storage fails, explicitly disclose memory-only login and require relink after restart; never save plaintext or use an encryption key beside the encrypted file.
- Fetch /api/me after token exchange to bind user_id/device_id. Attach access credentials to recommendations, quote, decisions, uploads, observations, last-buy and preferences. Never attach credentials to another origin or redirect; disable cross-origin auth redirects.
- Serialize refresh: one in-flight refresh shared by concurrent 401s, then retry a request at most once. Persist replacement refresh token atomically before allowing dependent durable work. On lost refresh response or reuse failure, stop personal requests and prompt for relink.
- Implement generation/cancellation guards on login/logout/account/server/character switches. Late responses cannot update another session's panel or remove another partition's events.
- Bind every outbox event and parent snapshot to immutable (origin,user_id,device_id,capture_version) when recorded; each request contains one epoch. Preserve event UUIDs/sequences and atomic/fsync behavior. Keep sequence high-water marks per offer/epoch. Never relabel pending events when rebatching, refreshing credentials or reclaiming capture.
- Persist the non-secret device ID with the account/origin partition. After same-account reauthorization verify /api/me and GET /api/capture before resuming uploads. Current-state delivery resumes only when device and epoch remain current; otherwise send unchanged observations through the historical endpoint under valid same-device credentials. A different account uses a separate device binding; revoked families stay invalid.
- On an active game login for the bound character, fetch capture state and claim its version, including when another device owns a partial offer. After game slots initialize, use the versioned occupancy snapshot (including terminal-but-uncollected offers) to strictly match slot/item/side/typed-price/total-quantity and compatible cumulative quantities/state. Continue the server UUID; allocate sequences above the server and local high-water marks for that offer in the current epoch. Preserve pending event sequences. A higher cumulative fill or terminal state is an update to that offer, not a new offer.
- Submit all eight observed slots through PUT /api/capture/slots before history delivery and on subsequent slot changes. Serialize replacements using slots_revision; after a lost response/conflict fetch state and reconcile the latest initialized game snapshot. Collection clears occupancy; a different observed offer gets a new UUID. The detached offer retains its last known history without invented cancellation/completion. Pause uncertain identity matches and expose them to the user. Never submit transient login/loading empty slots as evidence of collection.
- The A → B switch requires no release or successful outbox drain on A. B may upload the terminal completion immediately after reconciliation. Before claiming/recording, require the matching active RuneScape game session; observing an HTTP auth response alone does not start capture. Preserve raw client timestamps across devices; sequence continuity does not require B's clock to be ahead of A's.
- On 409 `stale_capture`, stop current-state uploads and route that epoch's unchanged observations and original parent evidence to the historical endpoint. Do not auto-reclaim in response to an upload failure, relabel old events, or clear the outbox as though it were acknowledged. A later actual game login may claim a new epoch, but old-epoch events remain historical submissions. Cancel pending claims/new capture work on game logout/account switch; the server fence also rejects any in-flight old request after takeover.
- On game logout, durably enqueue the last observations already seen, stop capture, and immediately attempt to drain all pending batches for that account/device/epoch instead of waiting for the five-minute boundary. Use bounded asynchronous requests and normal body limits; never block the RuneLite client thread or infer slot clearance from logout. Remove only durably acknowledged events; keep unacknowledged work after timeout, network failure, shutdown or takeover. Never claim capture just to flush. Website-account logout clears credentials immediately and sends no further personal uploads; this differs from game logout while plugin authentication remains valid.
- Existing unowned trades/outboxes undergo one explicit conversion tied to the known owner; keep source backups and show record counts. Null-device provenance linking follows step 06. Normal plugin startup reads only the new partition format; no dual writer or ongoing old-format support. Do not upload historical files merely because a new user logged in.
- Bind one local OSRS character profile to each active website portfolio. On a character change pause remote ingestion/recommendations, clear live state, and require selecting the matching website account/portfolio. Treat pre-login captured events as unassigned local records. No raw game account identifier is needed in the API.
- Logout cancels jobs, clears local credentials/UI immediately, and attempts server family revocation while online. Explain offline logout cannot guarantee remote revocation; website session management can revoke later. Do not promise offline requests invalidated remote state.
- Generate a fresh Idempotency-Key per logical recommendation poll; retries keep it. Preserve decision IDs. Keep five-minute cross-offer batches with immediate best-effort game-logout flushing and per-event durable acknowledgements.
- Load the active user's notification preferences and honor fills/sound switches in plugin alerts. Clear these settings on account changes; one user's choices must not become another user's defaults.

## HTTP contract

No new endpoints beyond the shared contracts. Historical observation delivery uses the original epoch and payloads; acknowledged unresolved events are durably stored and may leave the outbox, without implying inclusion in trade totals. Use API steps 05/06/08 exactly, including form-encoded token calls, JSON POST recommendations, normalized offers with required capture_version, capture-state/claim/slot-replacement, millisecond timestamps, gold/slots, scopes and idempotency header. On 401 try serialized refresh; 403 pauses authorization, 409 stale_capture switches pending observations to historical delivery without automatic takeover, 409 slots_revision_conflict refetches/reconciles current occupancy, 429 honors Retry-After, and 5xx/network retains the outbox. Only named permanent per-event rejections enter dead letter.

## Schema contract

Server unchanged. Local file envelopes distinguish format_version from capture_version and include origin/user/device/character-binding metadata. Epoch is fixed at recording time. Credentials stay in the OS store. Migration preserves originals and cannot silently claim old events.

## Acceptance

- Mock HTTP integration covers browser login, approval expiry, polling backoff, refresh rotation, concurrency, revocation and server-origin changes.
- A → logout → B switch with pending events/replies never uploads/displays/removes A data under B.
- Character switch pauses capture for the prior portfolio and leaves its retry partition intact.
- Restart/lost response/outbox partial acknowledgement/dead-letter behavior retains event identities and correct owner.
- Reauthorize after expiry/lost refresh with pending observations: same-current-epoch data resumes with unchanged identities; a superseded epoch uses historical delivery with valid credentials, never current-state replay.
- A observes a partial fill, then logs out as B logs into the same character. B claims the next version, reattaches A's UUID, and uploads terminal completion using B's epoch-local sequence without waiting for A. Later A uploads are rejected without double-counting or losing its retained local evidence.
- Terminal-but-uncollected takeover retains the UUID; observing collection clears only occupancy. An offline cancellation/collection followed by a replacement admits the new UUID while preserving the unresolved predecessor. Loading placeholders never clear slots; lost slot-update responses cannot replay stale occupancy.
- B's clock lags A's while its cumulative fill advances: upload retains the raw timestamp, same UUID and B's epoch-local sequence without dead-lettering the valid event.
- Game logout immediately flushes multiple bounded batches while authenticated; lost response, offline logout, process shutdown and simultaneous B takeover preserve all unacknowledged events. Account logout cancels uploads and late replies cannot clear a different partition.
- On A → B → A, the new A epoch never rebatches first-epoch events under its new version. A stale-capture failure causes no automatic reclaim loop. Missing/changed slot identity does not fabricate completion.
- After A crashes before initial upload, B records the trade under its own UUID. A later submits original evidence through history, clears only durable acknowledgements, and displays unresolved status without trying to merge UUIDs. Historical delivery works while game-logged-out but authenticated; revoked credentials pause it.
- Refresh token storage failure uses memory-only behavior; no token reaches RuneLite ConfigManager, plaintext files or logs.
- Quote/recommendations requests include real spendable gold/free slots and correct idempotency; zero budget is handled.
- Gradle test/build pass. Verify OS credential-store behavior on available platforms and document actual evidence for macOS/Windows/Linux separately; do not claim untested OS support. Manual RuneLite smoke test covers browser opening, account display and logout.

## Completion

Record implementation and test evidence in the companion log. Keep this plan as the current design. After acceptance passes, mark COMPLETE, move the plan and log to `plans/done/`, and commit the feature. Test migration and deployment tooling on isolated fixtures.
