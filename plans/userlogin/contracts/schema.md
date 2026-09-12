# Database contract: before and after

Reference, not an executable plan. All new tables live in `journal.db`. `market.db.five_minute` is unchanged. Baseline is `internal/journal/journal.go`, schema version 6, including ALTER-added columns (not only its v1 schema literal).

## Notation and migration policy

The following compact schema lists **every column**. `T` = TEXT, `I` = INTEGER, `R` = REAL, `B` = BLOB; `?` means nullable, all other columns are NOT NULL. `PK`, `UQ`, and `FK` name actual database constraints. Target identity keys are random UUID text except database-generated integer run/row keys. All target timestamps use Unix milliseconds and an `_ms` suffix. The before-schema below records the old units solely for conversion; no seconds-based aliases survive in the target API or schema.

Ownership FKs reference `users(user_id) ON DELETE CASCADE` unless explicitly stated. Compound FKs enforce the same user at both ends. Devices are soft-revoked, not physically deleted through the session API. Physical account deletion removes their dependent rows in one transaction. New status/enum/boolean/range constraints must be CHECKs as well as validated DTOs. Arrays/objects stored as text require `json_valid`; arrays also require array shape validation.

Allocate schema versions sequentially from the implementation's current version; do not reserve guessed versions across this plan series. Preserve the too-new refusal. Fresh installations create the target schema directly; an explicit converter imports the proof-of-concept database into that same schema. Old baselines/readers are migration-tool inputs only, not a runtime compatibility layer. Apply subsequent target-schema migrations transactionally and exactly once. Do not expose partially owned schemas or fill missing owners with the first registered user.

## Current version 6 tables

```text
runs(
  run_id I PK [Unix seconds], git_sha T, semantics I, config_json T)

suggestions(
  run_id I FK runs(run_id), item_id I, name T,
  buy_price I, sell_price I, qty I, net_unit R, e_profit R,
  p_buy R, p_sell R, p_buy_lcb R?, p_sell_lcb R?, ess_buy R?, ess_sell R?,
  q R, horizon_hours R, sell_window_hours R?, expected_hold_h R?,
  expected_buy_wait_h R?, PK(run_id,item_id)) WITHOUT ROWID

decisions(
  [implicit rowid], decided_at I [ms], run_id I FK runs(run_id),
  item_id I, action T [accept|skip], buy I, sell I, qty I, net_unit R,
  offer_uuid T?, decision_id T?)

ge_offers(
  uuid T PK, item_id I, item_name T, is_buy I, price I, qty_filled I,
  qty_total I, slot I?, state T, completed_at_ms I?, posted_at_ms I?,
  imported_at I, spent I?) WITHOUT ROWID

ge_offer_observations(
  event_id T PK, offer_uuid T FK ge_offers(uuid), offer_seq I,
  observed_at_ms I, qty_filled I, spent I?, state T,
  kind T [posted|fill_change|snapshot|terminal], imported_at I,
  UQ(offer_uuid,offer_seq)) WITHOUT ROWID
  INDEX ge_offer_observations_offer_time(offer_uuid,observed_at_ms,offer_seq)

flip_overrides(uuid T PK, override T [not_flip|force_flip], updated_at I)
  WITHOUT ROWID
notified_fills(uuid T PK, notified_at I) WITHOUT ROWID
```

There are no account/session/preferences tables today. `decision_id` currently has no uniqueness constraint. Overrides and notified fills currently have no offer FK. Do not assume historical data satisfies new constraints without checking it.

## Step 01: identity and bootstrap

```text
users(
  user_id T PK, email T, email_key T UQ, display_name T,
  status T [pending|active|deactivated|disabled], role T [user|admin],
  email_verified_at_ms I?, created_at_ms I, updated_at_ms I)
password_credentials(
  user_id T PK FK users, password_hash T, changed_at_ms I)
security_events(
  event_id T PK, occurred_at_ms I, actor_user_id T?, subject_user_id T?,
  event_type T, outcome T, request_id T?, metadata_json T)
  FK actor_user_id / subject_user_id -> users ON DELETE SET NULL
  INDEX(occurred_at_ms,event_id)
bootstrap_state(singleton I PK CHECK(singleton=1), completed_at_ms I,
  initial_owner_id T? FK users ON DELETE SET NULL)
```

Email is the unique login identifier; display names are not usernames and need not be unique. Normalize surrounding whitespace and case for the product's email identity policy; do not apply provider-specific dot/plus alias rewriting. Support a documented validated email format consistently at every endpoint. Security metadata is allowlisted, never arbitrary request bodies, email, credentials, or raw IP/cookies.

## Step 02: final owned shapes of all existing tables

The target retains meaningful operator facts, normalizes timestamps, and replaces obsolete identity/idempotency representations. Old column spellings and IDs are not a contract.

```text
runs(
  run_id I PRIMARY KEY AUTOINCREMENT, user_id T FK users,
  created_at_ms I, score_generated_at_ms I?, source T [import|cli|recommendation],
  git_sha T, semantics I, config_json T,
  request_key T?, request_hash T?, response_json T?, preferences_version I?,
  UQ(user_id,run_id))
  INDEX runs_user_time(user_id,created_at_ms,run_id)
  UNIQUE INDEX runs_user_request(user_id,request_key) WHERE request_key IS NOT NULL

suggestions(
  user_id T FK users, run_id I, item_id I, name T,
  buy_price I, sell_price I, qty I, net_unit R, e_profit R,
  p_buy R, p_sell R, p_buy_lcb R?, p_sell_lcb R?, ess_buy R?, ess_sell R?,
  q R, horizon_hours R, sell_window_hours R?, expected_hold_h R?,
  expected_buy_wait_h R?, PK(user_id,run_id,item_id),
  FK(user_id,run_id) -> runs(user_id,run_id) ON DELETE CASCADE) WITHOUT ROWID

decisions(
  row_id I PRIMARY KEY, user_id T FK users, device_id T?,
  decided_at_ms I, run_id I, item_id I, action T [accept|skip],
  buy I, sell I, qty I, net_unit R, offer_uuid T?, decision_id T,
  FK(user_id,run_id) -> runs(user_id,run_id) ON DELETE CASCADE,
  FK(user_id,offer_uuid) -> ge_offers(user_id,uuid),
  FK(user_id,device_id) -> plugin_devices(user_id,device_id))
  UNIQUE INDEX decisions_user_id(user_id,decision_id)
  INDEX decisions_user_run(user_id,run_id)

ge_offers(
  user_id T FK users, uuid T, device_id T?, item_id I, item_name T,
  is_buy I, price I, qty_filled I, qty_total I, slot I?, state T,
  completed_at_ms I?, posted_at_ms I?, imported_at_ms I, spent I?,
  PK(user_id,uuid), FK(user_id,device_id) -> plugin_devices(user_id,device_id))
  WITHOUT ROWID
  INDEX offers_user_item(user_id,item_id,completed_at_ms)

ge_offer_observations(
  user_id T FK users, event_id T, device_id T?, offer_uuid T, offer_seq I,
  observed_at_ms I, qty_filled I, spent I?, state T,
  kind T [posted|fill_change|snapshot|terminal], imported_at_ms I,
  PK(user_id,event_id), UQ(user_id,offer_uuid,offer_seq),
  FK(user_id,offer_uuid) -> ge_offers(user_id,uuid) ON DELETE CASCADE,
  FK(user_id,device_id) -> plugin_devices(user_id,device_id)) WITHOUT ROWID
  INDEX observations_user_offer_time(user_id,offer_uuid,observed_at_ms,offer_seq)

flip_overrides(user_id T FK users, uuid T,
  override T [not_flip|force_flip], updated_at_ms I, PK(user_id,uuid),
  FK(user_id,uuid) -> ge_offers(user_id,uuid) ON DELETE CASCADE) WITHOUT ROWID

notified_fills(user_id T FK users, uuid T, notified_at_ms I, PK(user_id,uuid),
  FK(user_id,uuid) -> ge_offers(user_id,uuid) ON DELETE CASCADE) WITHOUT ROWID

plugin_devices(
  device_id T PK, user_id T FK users, name T,
  created_at_ms I, last_seen_at_ms I?, revoked_at_ms I?,
  UQ(user_id,device_id))
```

Create `plugin_devices` in step 02 so provenance FKs are real from the start; step 05 adds behavior. Legacy/explicit CLI imports have null device provenance. Network writes require a device; this is a repository-operation invariant, not a blanket NOT NULL that fabricates legacy provenance.

Allocate target run IDs for imported rows and rewrite suggestion/decision references using a transaction-local mapping. Set `source='import'` and `created_at_ms = old run_id * 1000` to preserve the historical effective grading start. Set `score_generated_at_ms=NULL` unless a recorded timestamp or independently established tick/tier mapping recovers it; the old scheduler's tier-offset IDs are not score timestamps. Record any recovered mapping in the conversion report. Target readers use explicit time. Historical semantics and nullable predictions remain provenance for selecting compatible calibration samples.

Use one required unique per-user `decision_id`, without a second compatibility request key. During conversion retain valid unique IDs; assign fresh UUIDs to missing or duplicate IDs and record old-to-new mappings by source rowid in the conversion report. Preserve every distinct source decision record; never silently merge them. Allocate target row_id normally. Current clients must use the target IDs after cutover.

Preflight orphan overrides/notifications/decision-offer references before installing FKs. An orphan report blocks migration without mutating the source; do not silently delete rows or invent parent offers. Provide a documented repair/export path on a copy. Equal offer/event UUIDs across two users are permitted and independently owned; every lookup and conflict target includes user_id.

No redundant secondary `(run_id)` index. The new user/time index is necessary because IDs cease to be time and records interleave between users; update AGENTS rationale to explain this justified change.

## Step 03: durable browser sessions

```text
browser_sessions(
  session_id T PK, user_id T? FK users, token_hash T UQ, data B,
  created_at_ms I, last_seen_at_ms I, expires_at_ms I,
  authenticated_at_ms I?, revoked_at_ms I?, user_agent_label T)
  INDEX(user_id,expires_at_ms)
  INDEX(expires_at_ms)
```

The SQLite SCS store adapter hashes the presented session token before lookup/write; never store a usable cookie token. `data` is library-encoded non-secret session state. Nullable owner is for short-lived pre-auth CSRF/login sessions only. Authenticated sessions require an owner and authentication timestamp. The metadata and payload must be saved/revoked atomically; an in-flight save cannot resurrect a revoked session. Use a revocation tombstone until absolute expiry. No raw user agent or full IP required.

## Step 04: single-use account actions

```text
account_actions(
  action_id T PK, user_id T FK users, token_hash T UQ,
  purpose T [verify_email|reset_password|change_email|reactivate],
  target_email T?, target_email_key T?, created_at_ms I, expires_at_ms I,
  consumed_at_ms I?)
  INDEX(user_id,purpose,expires_at_ms)
```

Email changes do not replace `users.email` until proof succeeds. Account status and token consumption are updated in one transaction. Password reset invalidates outstanding reset tokens, browser sessions, and all plugin sessions. Expired/unconsumed tokens can be purged after expiry. No plaintext token in this table. Send email after commit through the transport; if sending fails, generic request results stay identical and resend is possible. Do not introduce a durable plaintext email queue containing usable tokens.

## Step 05: device grants and token families

```text
device_authorizations(
  authorization_id T PK, device_code_hash T UQ, user_code_hash T UQ,
  client_id T, device_name T, scope T, requested_device_id T?,
  user_id T? FK users, device_id T?, status T [pending|approved|denied|consumed],
  created_at_ms I, expires_at_ms I, poll_interval_seconds I,
  last_polled_at_ms I?, consumed_at_ms I?, library_data_json T,
  FK(user_id,device_id) -> plugin_devices(user_id,device_id))
  INDEX(expires_at_ms)
plugin_sessions(
  session_id T PK, user_id T FK users, device_id T,
  scope T, created_at_ms I, last_seen_at_ms I?, expires_at_ms I,
  revoked_at_ms I?, revoke_reason T?,
  UQ(user_id,session_id),
  FK(user_id,device_id) -> plugin_devices(user_id,device_id))
  INDEX(user_id,device_id)
plugin_refresh_tokens(
  token_hash T PK, user_id T FK users, session_id T,
  parent_token_hash T?, created_at_ms I, expires_at_ms I,
  used_at_ms I?, revoked_at_ms I?, library_data_json T,
  FK(user_id,session_id) -> plugin_sessions(user_id,session_id) ON DELETE CASCADE)
  INDEX(user_id,session_id)
plugin_access_tokens(
  token_hash T PK, user_id T FK users, session_id T,
  created_at_ms I, expires_at_ms I, library_data_json T,
  FK(user_id,session_id) -> plugin_sessions(user_id,session_id) ON DELETE CASCADE)
  INDEX(expires_at_ms)
```

Opaque tokens are sufficient for one process and allow immediate revocation checks. Hash or library-signature storage must not permit replaying DB contents as bearer credentials. Keep used refresh hashes until family expiry so replay remains detectable. Family revocation is committed even when the refresh response is an error. Check account, device, and family state on **every** bearer request; token expiry alone does not implement immediate revocation. The library adapter may add non-secret protocol fields with an explicit migration; never serialize raw credentials in `library_data_json`.

`requested_device_id` is an untrusted reauthorization hint, not a foreign key or identity proof. Browser approval resolves it against the authenticated user's devices before setting user_id/device_id. Explicit same-account approval reuses that device, clears its revoked_at_ms if needed, revokes all prior device families, and creates a new family at token exchange. A missing hint creates a new device. Foreign/unknown hints fail without creating or rebinding a device. Neither token expiry nor logout changes installation identity.

## Step 06: ingestion

```text
portfolio_capture(
  user_id T PK FK users, device_id T?, version I, slots_revision I DEFAULT 0,
  updated_at_ms I,
  FK(user_id,device_id) -> plugin_devices(user_id,device_id))

ge_slot_occupancy(
  user_id T FK users, slot I CHECK(slot BETWEEN 0 AND 7), offer_uuid T,
  PK(user_id,slot), UQ(user_id,offer_uuid),
  FK(user_id,offer_uuid) -> ge_offers(user_id,uuid) ON DELETE CASCADE)
  WITHOUT ROWID

capture_epochs(
  user_id T FK users, version I, device_id T, started_at_ms I, ended_at_ms I?,
  PK(user_id,version), UQ(user_id,version,device_id),
  FK(user_id,device_id) -> plugin_devices(user_id,device_id)) WITHOUT ROWID
```

One row per portfolio serializes claims and current-state uploads; create it with device_id=NULL and version=1 on first access. A claim compares the supplied version and atomically replaces the device/increments version when ownership changes, closes the prior capture_epochs row and inserts the new one. An already-owned claim at the current version is a no-op. No release or empty-portfolio precondition exists. Current-state uploads check device/version before any effect; history uploads instead verify immutable epoch ownership plus current account/device authorization. Epoch times are server authorization boundaries, not proof of client event times. Preserve epoch ownership for historical delivery; device revocation does not delete it. The version remains monotonic across A → B → A.

Step 06 rebuilds the step-02 observation table into this unified evidence ledger. Current and historical delivery share event-id deduplication.

```text
ge_offer_observations(
  user_id T FK users, event_id T, device_id T?, capture_version I?,
  original_offer_uuid T, offer_uuid T?, offer_seq I,
  observed_at_ms I, qty_filled I, spent I?, state T, kind T,
  original_parent_json T?, resolution T CHECK(resolution IN ('associated','unresolved')),
  unresolved_reason T?, received_as T CHECK(received_as IN ('current','history','import')),
  imported_at_ms I,
  PK(user_id,event_id),
  FK(user_id,offer_uuid) -> ge_offers(user_id,uuid) ON DELETE CASCADE,
  FK(user_id,capture_version,device_id) -> capture_epochs(user_id,version,device_id),
  FK(user_id,device_id) -> plugin_devices(user_id,device_id))
  WITHOUT ROWID
  UNIQUE(user_id,original_offer_uuid,capture_version,offer_seq)
    WHERE capture_version IS NOT NULL
  UNIQUE(user_id,original_offer_uuid,offer_seq) WHERE capture_version IS NULL
  INDEX(user_id,offer_uuid,capture_version,offer_seq)
```

Network rows require nonnull device/epoch and persist the original Parent evidence; original_offer_uuid is the submitted UUID and never changes. offer_uuid is the nullable resolved server reference; associated rows require it and no unresolved_reason, unresolved rows require a reason. Payload/provenance are immutable; association metadata is separate. Unknown UUIDs remain unresolved without creating an authoritative parent. Contradictory historical evidence is retained but excluded from derived analysis. No automatic cross-UUID merge or resolution endpoint is included. Copy imported records with original_offer_uuid=offer_uuid, resolution=associated, null epoch and unknown parent evidence left null; retain their existing device FK as well. Update export, deletion and retention to include unresolved evidence and epoch records. Raw-event retention also bounds original_parent_json; do not prune epoch ownership while referenced by retained evidence.

Offer UUID identifies an established trade across devices. `ge_offers.device_id` is its latest accepted current-state snapshot writer; historical submission never changes it. B may continue A's same-user offer after strict live-slot reconciliation. Sequence uniqueness is scoped to original offer and epoch; event-id uniqueness remains user-wide across both delivery paths. Replay comparison includes original payload, device and epoch. Two independently created UUIDs are not merged merely because their trade fields match.

Occupancy is independent of historical outcome. ge_slot_occupancy contains occupied slots, including terminal offers until collection is observed; absent rows represent empty slots. ge_offers.slot remains historical metadata, not a uniqueness constraint on nonterminal parents. The fenced, revision-checked full-slot replacement atomically upserts observed parents and replaces occupancy. A detached parent's outcome and cumulative values stay unchanged; missing terminal evidence does not reserve a slot forever. Ordinary history uploads never change occupancy. slots_revision is monotonic across takeovers and serializes replacements within an epoch. Capture reads join occupancy to parents and sequence high-water marks, returning all eight slots. Conversion seeds occupancy only from an explicitly reconciled slot snapshot, not every historical nonterminal parent.

Read associated network history in (offer_uuid, capture_version, offer_seq) order. Preserve raw observed_at_ms even when clocks regress. Cumulative consistency is checked in epoch/sequence order; repeated cumulative fills are not additive. received_as records the first durable ingestion path and never changes on retry. Historical evidence cannot veto an otherwise valid current-state update: mark conflicting historical associations unresolved, preserving payloads. Timing consumers exclude and count unresolved evidence, cross-epoch durations and clock-regressing samples. Do not substitute imported_at_ms for observation time. Imported null-epoch history remains separately sequence-ordered. Historical ingestion never changes current parent values or FIFO totals, even when evidence is associated.

## Step 07: preferences

```text
user_preferences(
  user_id T PK FK users, version I, default_horizon_minutes I,
  members I CHECK(members IN (0,1)), blacklist_ids_json T,
  min_profit_per_slot I, min_net_margin R,
  display_json T, notifications_json T, updated_at_ms I)
```

Defaults are copied once from safe deployment defaults at account creation. Existing owner's values are imported explicitly from YAML by step 07. Never persist server paths, global strategy constants, live gold/slots, or held/skip lists here. Step 08 uses these values; step 07 provides CRUD without pretending existing scoring already honors them.

## Step 08: recommendations

Use the step-02 run columns, no extra table. Every successful recommendation request atomically writes one personal run plus exactly its returned suggestions, including empty lists. Identical retries with the same request key/hash return the saved response. Conflicting reuse is 409. `created_at_ms` is recommendation time; `score_generated_at_ms` is the scheduler snapshot time. Shared scored snapshots live in bounded memory and contain no personal data. Browser/plugin gold and slots remain per-request; no global live budget or unbounded per-user cache.

## Steps 09–10: UI and plugin

No server schema changes. Plugin local files gain an envelope with `server_origin`, `user_id`, `device_id`, `capture_version`, `format_version`, and local character-binding identity. Each snapshot/event is bound to its epoch when recorded; a batch contains one epoch. Persist sequence high-water marks per offer/epoch. Deliver current-epoch data through current-state APIs and old observations through history without relabeling. Credentials live in the OS store. Old unowned files require explicit migration.

## Steps 11–13: lifecycle, operations, retention

```text
deletion_receipts(
  receipt_id T PK, user_id T, requested_at_ms I, completed_at_ms I?,
  expires_at_ms I)
  -- intentionally no FK: needed to reapply deletion after restoring an old backup
  INDEX(expires_at_ms)
```

Step 11 adds receipts and documents them as minimal retained personal metadata. A deletion transaction revokes access, removes every user-owned table row (including library payloads), and nulls security-event identities. Remove subject-identifying metadata as well. Keep a UUID deletion tombstone for 35 days. Create backups through a consistent SQLite snapshot, then encrypt the journal artifact and deletion-receipt stream separately with a pinned `age` release using recipient encryption. The application host holds public recipients only; private identities remain off-host and are supplied explicitly for restore. Permit overlapping recipients for rotation. Upload uniquely named artifacts to versioned S3-compatible off-host storage, retaining hourly journal snapshots for 48 hours and one daily snapshot for 30 days. The application-host credential may create new objects but cannot read, overwrite or delete stored artifacts; bucket lifecycle rules perform retention expiry, and restore uses separate operator-held read credentials. Provider Object Lock is optional, not required. Publish the encrypted deletion-receipt stream immediately through a durable retry path; do not defer it to the hourly backup. The operator keeps the private identity in a password manager plus one separate offline recovery copy. The separately protected deletion-receipt stream ensures restoring an older backup cannot resurrect erased data or credentials. Restore must reapply receipts and revoke all sessions before serving traffic. Operations target a database recovery point no older than one hour and a rehearsed recovery time of at most four hours.

Live parent offers, decisions, suggestions, and observations are retained while the account exists. Raw observations: default keep-all to preserve the irreplaceable calibration ledger; enforce upload size/rate quotas instead of silent data loss. Any later finite raw-event retention requires an explicit operator policy change and export/archive design. Security events expire after 90 days; failed anonymous events contain no submitted email. Expired pre-auth sessions/actions/grants are cleaned daily; refresh tombstones live through family expiry. Account data exports are streamed with no retained server artifact. Global market cache survives account deletion.
