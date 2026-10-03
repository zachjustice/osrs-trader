# Database contract

Reference, not an executable plan. All tables live in `journal.db`; `market.db` is unchanged.

## Notation and policy

`T` TEXT, `I` INTEGER, `R` REAL, `B` BLOB; `?` nullable, everything else NOT NULL. `PK`/`UQ`/`FK` are real constraints. Timestamps are Unix milliseconds with an `_ms` suffix.

Ownership FKs reference `users(user_id) ON DELETE CASCADE`; compound FKs keep both ends in one Account. Enums, booleans, and ranges are CHECKs as well as DTO validation, and stored JSON is `json_valid`. Schema versions are allocated sequentially, and every merged schema change bumps the version. A journal newer than the binary, or non-empty with no version, is refused with `SchemaVersionError`; an older one is upgraded on open by ordered Go steps after a checked backup (see `docs/adr/0011-upgrade-journal-on-open.md`). Fresh installs create the target schema. Missing owners are never filled with the first user.

## Proof-of-concept baseline (schema v6)

```text
runs(run_id I PK [Unix seconds], git_sha T, semantics I, config_json T)
suggestions(run_id I FK, item_id I, name T, buy_price I, sell_price I, qty I,
  net_unit R, e_profit R, p_buy R, p_sell R, p_buy_lcb R?, p_sell_lcb R?,
  ess_buy R?, ess_sell R?, q R, horizon_hours R, sell_window_hours R?,
  expected_hold_h R?, expected_buy_wait_h R?, PK(run_id,item_id))
decisions(rowid, decided_at I [ms], run_id I FK, item_id I, action T, buy I,
  sell I, qty I, net_unit R, offer_uuid T?, decision_id T?)
ge_offers(uuid T PK, item_id I, item_name T, is_buy I, price I, qty_filled I,
  qty_total I, slot I?, state T, completed_at_ms I?, posted_at_ms I?,
  imported_at I, spent I?)
ge_offer_observations(event_id T PK, offer_uuid T FK, offer_seq I,
  observed_at_ms I, qty_filled I, spent I?, state T, kind T, imported_at I,
  UQ(offer_uuid,offer_seq))
flip_overrides(uuid T PK, override T, updated_at I)
notified_fills(uuid T PK, notified_at I)
```

No Account tables. `decision_id` is not unique, and overrides and notifications have no Offer FK, so check the data before adding constraints.

## Step 01: identity and bootstrap

```text
users(user_id T PK, email T, email_key T UQ, display_name T,
  status T [pending|active|deactivated|disabled], role T [user|admin],
  email_verified_at_ms I?, created_at_ms I, updated_at_ms I)
password_credentials(user_id T PK FK, password_hash T, changed_at_ms I)
security_events(event_id T PK, occurred_at_ms I, actor_user_id T?,
  subject_user_id T?, event_type T, outcome T, request_id T?, metadata_json T)
  FK actor/subject -> users ON DELETE SET NULL; INDEX(occurred_at_ms,event_id)
bootstrap_state(singleton I PK CHECK(=1), completed_at_ms I,
  initial_owner_id T? FK ON DELETE SET NULL)
```

Email is the login identifier: whitespace and case are normalized, with no provider alias rewriting. Security metadata is an allowlist.

## Step 02: owned shapes of existing tables

```text
runs(run_id I PK AUTOINCREMENT, user_id T FK, created_at_ms I,
  score_generated_at_ms I?, source T [import|cli|recommendation], git_sha T,
  semantics I, config_json T, request_key T?, request_hash T?,
  response_json T?, preferences_version I?, UQ(user_id,run_id))
  INDEX(user_id,created_at_ms,run_id); UQ(user_id,request_key) WHERE NOT NULL
suggestions(user_id, run_id, item_id, ...v6 columns..., PK(user_id,run_id,item_id),
  FK(user_id,run_id) -> runs ON DELETE CASCADE)
decisions(row_id I PK, user_id T FK, device_id T?, decided_at_ms I, run_id I,
  item_id I, action T, buy I, sell I, qty I, net_unit R, offer_uuid T?,
  decision_id T, UQ(user_id,decision_id), FK(user_id,run_id) -> runs,
  FK(user_id,offer_uuid) -> ge_offers, FK(user_id,device_id) -> plugin_devices)
flip_overrides(user_id, uuid, override, updated_at_ms, PK(user_id,uuid),
  FK(user_id,uuid) -> ge_offers ON DELETE CASCADE)
notified_fills(user_id, uuid, notified_at_ms, PK(user_id,uuid),
  FK(user_id,uuid) -> ge_offers ON DELETE CASCADE)
plugin_devices(device_id T PK, user_id T FK, name T, created_at_ms I,
  last_seen_at_ms I?, revoked_at_ms I?, UQ(user_id,device_id))
```

`ge_offers` and `ge_offer_observations` reach their final shapes in step 06.

**Conversion rules**
- **Runs:** imported runs get new IDs, with references remapped. `created_at_ms` is the old `run_id × 1000`, and `score_generated_at_ms` is null unless it can be recovered.
- **Decisions:** missing or duplicate `decision_id`s get fresh UUIDs, recorded in the conversion report.
- **Orphans:** orphan overrides, notifications, or Offer references block the migration rather than being deleted.
- **Indexes:** there is no run-ID-only index.

## Step 03: browser sessions

```text
browser_sessions(session_id T PK, user_id T? FK, token_hash T UQ, data B,
  created_at_ms I, last_seen_at_ms I, expires_at_ms I, authenticated_at_ms I?,
  revoked_at_ms I?, user_agent_label T)
  INDEX(user_id,expires_at_ms); INDEX(expires_at_ms)
```

The token is stored only as a hash. A null owner means a pre-auth session. A revoked session stays tombstoned until its absolute expiry, so a save already in flight cannot resurrect it.

## Step 04: account actions

```text
account_actions(action_id T PK, user_id T FK, token_hash T UQ,
  purpose T [verify_email|reset_password|change_email|reactivate],
  target_email T?, target_email_key T?, created_at_ms I, expires_at_ms I,
  consumed_at_ms I?)
  INDEX(user_id,purpose,expires_at_ms)
```

A token is consumed in the same transaction as the status change. Mail is sent after commit, and there is no durable queue holding usable tokens.

## Step 05: Plugin authorization and sessions

```text
plugin_authorizations(request_id T PK, client_id T CHECK('flip-runelite'),
  redirect_uri T, code_challenge T, scope T, state T, device_name T,
  requested_device_id T?, user_id T? FK, device_id T?,
  status T [pending|approved|denied|consumed|revoked], created_at_ms I,
  request_expires_at_ms I, decided_at_ms I?, code_hash T? UQ,
  code_expires_at_ms I?, consumed_at_ms I?,
  FK(user_id,device_id) -> plugin_devices)
  INDEX(request_expires_at_ms); INDEX(user_id,status)
plugin_sessions(session_id T PK, user_id T FK, device_id T, scope T,
  created_at_ms I, last_seen_at_ms I?, expires_at_ms I, revoked_at_ms I?,
  revoke_reason T?, UQ(user_id,session_id), FK(user_id,device_id) -> plugin_devices)
plugin_access_tokens(token_hash T PK, user_id T FK, session_id T,
  created_at_ms I, expires_at_ms I,
  FK(user_id,session_id) -> plugin_sessions ON DELETE CASCADE)
  INDEX(expires_at_ms)
```

**Requests and codes**
- A request has no owner until a Browser user decides it.
- CHECK constraints tie each status to the fields that status requires.
- Only digests of codes and tokens are stored.

**Sessions**
- A session lasts a fixed 12 hours and is never refreshed.
- Each bearer request re-checks the token, its session, its device, and the Account.
- `last_seen_at_ms` advances at most once per short interval and never extends `expires_at_ms`.

**Device hint**
- `requested_device_id` is an untrusted hint and resolves only within the approving Account.
- Approving an owned device clears its `revoked_at_ms`. A missing hint creates a new device.

**Logout and revocation**
- Logout revokes one session. Device revocation revokes all of that device's sessions and keeps the device row.

## Step 06: Offer evidence ledger

> **Status: planned, not implemented.** `internal/journal` still has the pre-merge `ge_offers` and `ge_offer_observations` shapes; nothing below exists in `journal.go` yet.

```text
ge_offers(user_id T FK, uuid T, device_id T?, origin T [posted|adopted|imported],
  item_id I, item_name T, is_buy I, price I, qty_filled I, qty_total I,
  slot I?, state T, completed_at_ms I?, posted_at_ms I?, imported_at_ms I,
  spent I?, departed I CHECK(0,1), pairing T [none|paired|ambiguous],
  duplicate_of T?,
  PK(user_id,uuid), FK(user_id,device_id) -> plugin_devices,
  FK(user_id,duplicate_of) -> ge_offers(user_id,uuid),
  CHECK((pairing='paired') = (duplicate_of IS NOT NULL)))
  INDEX(user_id,item_id,completed_at_ms); INDEX(user_id,slot) WHERE departed=0
ge_offer_observations(user_id T FK, event_id T, device_id T?, offer_uuid T,
  offer_seq I, observed_at_ms I, kind T [posted|fill_change|snapshot|terminal|departed],
  state T, qty_filled I?, spent I?,
  unresolved_reason T? [identity_mismatch|inconsistent_progress|ambiguous_duplicate],
  submitted_parent T?, received_at_ms I,
  PK(user_id,event_id), FK(user_id,offer_uuid) -> ge_offers ON DELETE CASCADE,
  FK(user_id,device_id) -> plugin_devices,
  CHECK(kind='departed' OR qty_filled IS NOT NULL))
  UQ(user_id,device_id,offer_uuid,offer_seq) WHERE device_id IS NOT NULL
  UQ(user_id,offer_uuid,offer_seq) WHERE device_id IS NULL
  INDEX(user_id,offer_uuid,device_id,offer_seq)
```

**Merge**
- The merge is a pure, order-independent function applied in the write transaction.
- Fixed identity and slot never change.
- `qty_filled` and `spent` take the furthest value.
- State goes from open to terminal once.
- `departed` and `pairing` move away from their initial value once.
- Timestamps keep their earliest non-null value.
- `device_id` is the device that last advanced the Offer.

**Observations**
- Observations are immutable.
- `submitted_parent` holds the bounded Parent JSON and is kept only on unresolved rows.
- Network rows require a device. Imported rows have a null device and keep their original sequence.

**Occupancy**
- Slot occupancy is derived and not stored: an Offer occupies its slot while `slot IS NOT NULL AND departed=0 AND pairing='none'`.
- Matching, totals, occupancy, and timing exclude unresolved rows and any Offer whose `pairing` is not `none`.

**Migration**
- Existing Offers become `origin=imported`, `pairing=none`, and `departed=(state is terminal)`.
- A migration-inferred departure is not reported by a device, so it does not block pairing.
- Existing observations keep their sequences under the imported uniqueness rule.

## Step 07: preferences

```text
user_preferences(user_id T PK FK, version I, default_horizon_minutes I,
  members I CHECK(0,1), blacklist_ids_json T, min_profit_per_slot I,
  min_net_margin R, display_json T, notifications_json T, updated_at_ms I)
```

Defaults are copied from deployment defaults when an Account is created. The table never stores server paths, strategy constants, live gold or slots, or held/skip lists.

## Step 08: recommendations

No new table. Each successful request atomically writes one run plus exactly its returned suggestions; a retry with the same key and hash returns the saved response, and reusing a key differently is 409. Scored snapshots live in bounded memory with no personal data.

## Steps 09–10: UI and Plugin

No server schema changes. Plugin outbox files are partitioned by server origin, Account, Linked device, and character binding, carry a format version, and persist device-local sequence high-water marks per Offer. Every queued observation keeps its original event ID, sequence, Parent, and device. The credential is never written to disk. Authenticated mode starts from empty partitions and never reads the unowned proof-of-concept outbox.

## Steps 11–13: lifecycle, operations, retention

```text
deletion_receipts(receipt_id T PK, user_id T, requested_at_ms I,
  completed_at_ms I?, expires_at_ms I)
  -- no FK: reapplied after restoring an older backup
  INDEX(expires_at_ms)
```

**Deletion**
- One transaction revokes access, removes every Account-owned row, and nulls identities in security events.
- A deletion tombstone is kept for 35 days.

**Backups**
- Backups are consistent SQLite snapshots, encrypted with a pinned `age` release to recipients whose private keys are kept off the host.
- They go to versioned S3-compatible storage, where the host can only write new objects. Hourly snapshots are kept 48 hours and daily snapshots 30 days.
- Deletion receipts are published separately and immediately.
- A restore reapplies the receipts and revokes all sessions before serving traffic.
- Target recovery point: one hour. Target recovery time: four hours.

**Retention**
- Offers, decisions, suggestions, and observations are kept while the Account exists; raw observations are bounded by quotas, never silent pruning.
- Security events are kept 90 days.
- Expired pre-auth sessions, account actions, and authorization requests are cleaned up daily.
- No export artifact is kept. Market data survives Account deletion.
