# Authenticated offer uploads and account-local Refresh

Status: NOT STARTED
Dependencies: 05
Model: `gpt-6-astra`
Reasoning effort: `high`
Estimated scope: L (implementation, tests, migration/docs where applicable)

```sh
./code-afk.sh 1 plans/userlogin/2026_09_10-06-owned-offer-ingestion.md --tool codex --model gpt-6-astra --effort high
```

Read `plans/userlogin/README.md` and its shared schema/API contracts before work. Implement only this feature after its dependencies are COMPLETE. The selected effort reflects bounded integration with security-sensitive persistence.

## Outcome

Make plugin uploads the multi-user source of offer history while preserving immutable observations and durable acknowledgements.

## Implementation

- Enable POST offers and offer-observations through verified bearer identity with offers:write scope. Use a device-bound repository method; reject payload ownership fields.
- Add portfolio_capture and GET state / POST claim endpoints from API step 06. A claim may replace another device while offers are open, atomically incrementing version. Serialize claims with current-state uploads and verify device/epoch before any effect. Stale current-state batches receive 409 `stale_capture`; historical delivery checks recorded epoch ownership instead. No release endpoint or cooperation from the former device is required.
- Return occupied slots, including terminal-but-uncollected offers, and next committed sequence numbers in the claim response. After takeover B continues the same offer by strict slot/item/side/typed-price/total-quantity matching with compatible cumulative quantities/state, even when fill/state has advanced.
- Add ge_slot_occupancy and the fenced, revision-checked PUT /api/capture/slots full-snapshot transaction. Only this endpoint changes current occupancy. Clearing/replacing an occupant preserves its history without inventing a terminal outcome; a different observed offer may occupy the slot while its predecessor remains historically unresolved. Parent.slot is historical metadata, not a nonterminal uniqueness constraint. Return all eight slots and serialize replacements with slots_revision.
- Use one normalized Parent type for both snapshot uploads and observation-batch parents, with typed schemas and durable per-event acknowledgements. Remove abbreviated offer parsing from live HTTP handlers; the one-time converter alone reads the old format. Snapshot validation is atomic, not silent skip-and-count.
- Qualify all event-id, sequence, offer UUID conflicts by user. Identical retries are acknowledged after commit; changed immutable events are rejected. Parent updates must not regress current state when old batches arrive.
- Add the historical-observation endpoint and immutable capture_epochs ownership records. Authenticated devices may submit evidence from their own old epochs without changing parents, occupancy, notifications or trade totals. Use one evidence ledger for cross-path event deduplication. Associate consistent known UUIDs; retain unknown or contradictory evidence as unresolved without cross-UUID guessing.
- Order associated network observations by capture epoch and per-offer epoch-local sequence. Preserve raw timestamps, including regressions. Repeated cumulative fills are not additive. Timing/calibration consumers exclude and count unresolved evidence, cross-epoch durations and clock-regressing samples; receipt time is not a fill timestamp.
- Keep user ownership fixed across takeover. The parent's device_id becomes its latest accepted snapshot writer; new observations record the authenticated device and capture epoch. Existing observations/decisions retain their provenance. Device A may originate an offer that B later completes; device equality with its creator is not a write-permission check. A cross-user UUID collision stays within the caller's namespace.
- Legacy imports retain null device provenance. Add an explicit operator link/import path for attaching known legacy parents to a chosen user's device with dry-run and audit; arbitrary upload cannot claim them.
- Recheck account/device authorization and the delivery path's epoch rule in the write transaction so revocation cannot race into either upload path. Persist the verified epoch on new observations; never rewrite an old event to fit a new epoch.
- Remove all startup local-file reads and the /api/import handler/Swagger registration. Do not retain a 410 compatibility stub. Website Refresh reloads its scoped GET APIs.
- Implement explicit CLI import command from the API contract, using existing parser. No HTTP path parameter for filesystem import. Do not move or delete user's original local files.
- Apply 1 MiB body and element-count bounds plus 12 upload requests/min/device (burst 4) and 60/min/user. No network/notification side effect runs before commit. Disable server desktop notifications for shared accounts; web/plugin honor personal notification settings later.

## HTTP contract

Implement API step 06's capture-state/claim/slot-replacement endpoints, historical-observation delivery and normalized current offer uploads with required capture_version in each upload envelope. Remove /api/import entirely. No query parameters or user/device authority in bodies. Port plugin callers and e2e payloads to the target contract now; step 10 completes game-login takeover and reconciliation. Test missing epochs and abbreviated payloads are rejected.

## Schema contract

Implement schema step 06: portfolio_capture, capture_epochs, ge_slot_occupancy and the rebuilt observation ledger with epoch-local sequences, original offer references and explicit association status. Historical imports retain null epochs. Parent device_id is the latest current snapshot writer; observation provenance is immutable. Port ledger readers, migration, export and deletion to the target schema.

## Acceptance

- Retry after lost response yields the same durable events with no duplicate history or decision linkage.
- Equal IDs from two users are isolated; same-user conflicting event content is refused without overwriting.
- A posts and partially fills an offer; B logs into the same character, claims the next capture version, reattaches the same UUID, and uploads completion in B's epoch with its own sequence. No release, duplicate parent, or double-counted fill occurs.
- A's delayed current-state batch and identical retry after takeover return 409 without effects; historical resubmission durably acknowledges unchanged evidence. A batch committed before takeover appears in B's returned parent state; B starts a separate epoch-local sequence. Concurrent claims using the same version have one winner.
- A → B → A produces increasing versions; A's first-epoch outbox can be stored only as historical evidence, even when A owns capture again. Foreign-user offers remain inaccessible throughout.
- Same-device reconnect within the current epoch retains pending event IDs/sequences. Duplicate slot entries/occupant UUIDs are rejected. Initial conversion links imported offers and capture ownership together; occupancy requires an explicit reconciled snapshot.
- A uploads a terminal offer but leaves it uncollected; B claims and reuses its UUID. Collection clears occupancy without deleting the parent or counting another fill.
- A cancels/collects offline and B sees an empty slot or a different replacement offer. B's full snapshot detaches the stale occupant and admits the replacement without fabricating the old terminal outcome. Stale epochs/revisions and delayed history batches cannot restore old occupancy; invalid full snapshots roll back atomically.
- B's clock is behind A's: a completion in B's later epoch is accepted with its original timestamp. History remains epoch/sequence-ordered; cross-epoch durations are excluded and counted rather than becoming negative timing samples. Clock regressions retain raw evidence but exclude affected timing samples; inconsistent historical quantities remain unresolved.
- Revocation and upload ordering have deterministic tests; rejected auth never acknowledges/discards local work.
- Mixed valid/malformed observations retain existing per-event acknowledgements; DB rollback returns no acknowledgements.
- Import requires explicit owner and cannot overwrite another owner; shared startup and Refresh read no local path.
- A's late 50-filled snapshot and B's later 50-filled snapshot are retained without adding 100 purchases. Identical delivery retries across current/history paths create one event. Changed event content and foreign epochs are rejected; revoked devices cannot submit history.
- A crashes before its offer UUID reaches the server and B creates another UUID: A's late evidence is durably acknowledged as unresolved without a duplicate authoritative parent or guessed merge. Contradictory same-UUID evidence is retained without overwriting B's state or altering totals.
- Full Go tests, vet, e2e, Swagger checks pass.

## Completion

Record implementation and test evidence in the companion log. Keep this plan as the current design. After acceptance passes, mark COMPLETE, move the plan and log to `plans/done/`, and commit the feature. Test migration and deployment tooling on isolated fixtures.
