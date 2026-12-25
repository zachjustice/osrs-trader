-- version: 59
-- Golden dump of a fresh journal's schema; regenerate with
--   go test ./internal/journal -run TestSchemaGolden -update

CREATE TABLE users (
    user_id              TEXT NOT NULL PRIMARY KEY,
    email                TEXT NOT NULL,
    email_key            TEXT NOT NULL UNIQUE,
    display_name         TEXT NOT NULL,
    status               TEXT NOT NULL CHECK (status IN ('pending', 'active', 'deactivated', 'disabled')),
    role                 TEXT NOT NULL CHECK (role IN ('user', 'admin')),
    email_verified_at_ms INTEGER,
    created_at_ms        INTEGER NOT NULL,
    updated_at_ms        INTEGER NOT NULL,
    live_mode            INTEGER NOT NULL DEFAULT 1 CHECK (live_mode IN (0, 1)),
    activation_needs_password INTEGER NOT NULL DEFAULT 0 CHECK (activation_needs_password IN (0, 1))
);

CREATE TABLE password_credentials (
    user_id       TEXT NOT NULL PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
    password_hash TEXT NOT NULL,
    changed_at_ms INTEGER NOT NULL
);

CREATE TABLE security_events (
    event_id        TEXT NOT NULL PRIMARY KEY,
    occurred_at_ms  INTEGER NOT NULL,
    actor_user_id   TEXT REFERENCES users(user_id) ON DELETE SET NULL,
    subject_user_id TEXT REFERENCES users(user_id) ON DELETE SET NULL,
    event_type      TEXT NOT NULL,
    outcome         TEXT NOT NULL,
    request_id      TEXT,
    metadata_json   TEXT NOT NULL CHECK (json_valid(metadata_json))
);

CREATE TABLE bootstrap_state (
    singleton        INTEGER PRIMARY KEY CHECK (singleton = 1),
    completed_at_ms  INTEGER NOT NULL,
    initial_owner_id TEXT REFERENCES users(user_id) ON DELETE SET NULL
);

CREATE TABLE plugin_devices (
    device_id       TEXT NOT NULL PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    created_at_ms   INTEGER NOT NULL CHECK (created_at_ms >= 0),
    last_seen_at_ms INTEGER CHECK (last_seen_at_ms IS NULL OR last_seen_at_ms >= 0),
    revoked_at_ms   INTEGER CHECK (revoked_at_ms IS NULL OR revoked_at_ms >= 0),
    UNIQUE (user_id, device_id)
);

CREATE TABLE recommendations (
    recommendation_id                INTEGER PRIMARY KEY AUTOINCREMENT
                          CHECK (recommendation_id > 0 AND recommendation_id <= 9007199254740991),
    user_id               TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id          TEXT NOT NULL,
    created_at_ms         INTEGER NOT NULL CHECK (created_at_ms >= 0),
    score_generated_at_ms INTEGER CHECK (score_generated_at_ms IS NULL OR score_generated_at_ms >= 0),
    source                TEXT NOT NULL CHECK (source IN ('import', 'cli', 'recommendation')),
    git_sha               TEXT NOT NULL,
    semantics             INTEGER NOT NULL,
    config_json           TEXT NOT NULL CHECK (json_valid(config_json)),
    request_key           TEXT,
    request_hash          TEXT,
    response_json         TEXT CHECK (response_json IS NULL OR json_valid(response_json)),
    served_assignment_id  TEXT CHECK (served_assignment_id IS NULL OR request_key IS NOT NULL),
    UNIQUE (user_id, character_id, recommendation_id),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id)
);

CREATE TABLE suggestions (
    user_id       TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id  TEXT NOT NULL,
    recommendation_id        INTEGER NOT NULL,
    item_id       INTEGER NOT NULL,
    name          TEXT NOT NULL,
    buy_price     INTEGER NOT NULL CHECK (buy_price >= 0),
    sell_price    INTEGER NOT NULL CHECK (sell_price >= 0),
    qty           INTEGER NOT NULL CHECK (qty >= 0),
    net_unit      REAL NOT NULL,
    e_profit      REAL NOT NULL,
    p_buy         REAL NOT NULL CHECK (p_buy BETWEEN 0 AND 1),
    p_sell        REAL NOT NULL CHECK (p_sell BETWEEN 0 AND 1),
    p_buy_lcb     REAL CHECK (p_buy_lcb IS NULL OR p_buy_lcb BETWEEN 0 AND 1),
    p_sell_lcb    REAL CHECK (p_sell_lcb IS NULL OR p_sell_lcb BETWEEN 0 AND 1),
    ess_buy       REAL CHECK (ess_buy IS NULL OR ess_buy >= 0),
    ess_sell      REAL CHECK (ess_sell IS NULL OR ess_sell >= 0),
    q             REAL NOT NULL,
    horizon_hours REAL NOT NULL CHECK (horizon_hours > 0),
    sell_window_hours   REAL CHECK (sell_window_hours IS NULL OR sell_window_hours > 0),
    expected_hold_h     REAL CHECK (expected_hold_h IS NULL OR expected_hold_h >= 0),
    expected_buy_wait_h REAL CHECK (expected_buy_wait_h IS NULL OR expected_buy_wait_h >= 0),
    PRIMARY KEY (user_id, character_id, recommendation_id, item_id),
    FOREIGN KEY (user_id, character_id, recommendation_id)
        REFERENCES recommendations (user_id, character_id, recommendation_id) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE ge_offers (
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id    TEXT NOT NULL,
    uuid            TEXT NOT NULL,
    device_id       TEXT,
    item_id         INTEGER NOT NULL,
    item_name       TEXT NOT NULL,
    is_buy          INTEGER NOT NULL CHECK (is_buy IN (0, 1)),
    price           INTEGER NOT NULL CHECK (price >= 0),
    qty_filled      INTEGER NOT NULL CHECK (qty_filled >= 0),
    qty_total       INTEGER NOT NULL CHECK (qty_total >= 0),
    slot            INTEGER,
    state           TEXT NOT NULL,
    completed_at_ms INTEGER CHECK (completed_at_ms IS NULL OR completed_at_ms >= 0),
    posted_at_ms    INTEGER CHECK (posted_at_ms IS NULL OR posted_at_ms >= 0),
    imported_at_ms  INTEGER NOT NULL CHECK (imported_at_ms >= 0),
    spent           INTEGER CHECK (spent IS NULL OR spent >= 0),
    origin          TEXT NOT NULL DEFAULT 'imported' CHECK (origin IN ('posted', 'adopted', 'imported')),
    departed        INTEGER NOT NULL DEFAULT 0 CHECK (departed IN (0, 1)),
    pairing         TEXT NOT NULL DEFAULT 'none' CHECK (pairing IN ('none', 'paired', 'ambiguous')),
    duplicate_of    TEXT,
    first_state     TEXT,
    first_qty_filled INTEGER CHECK (first_qty_filled IS NULL OR first_qty_filled >= 0),
    PRIMARY KEY (user_id, character_id, uuid),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id),
    FOREIGN KEY (user_id, character_id, duplicate_of) REFERENCES ge_offers (user_id, character_id, uuid),
    CHECK ((pairing = 'paired') = (duplicate_of IS NOT NULL)),
    CHECK ((origin = 'adopted') = (first_state IS NOT NULL AND first_qty_filled IS NOT NULL)),
    CHECK ((first_state IS NULL) = (first_qty_filled IS NULL))
) WITHOUT ROWID;

CREATE TABLE ge_offer_observations (
    user_id           TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id      TEXT NOT NULL,
    event_id          TEXT NOT NULL,
    device_id         TEXT,
    offer_uuid        TEXT NOT NULL,
    offer_seq         INTEGER NOT NULL CHECK (offer_seq >= 0),
    observed_at_ms    INTEGER NOT NULL CHECK (observed_at_ms >= 0),
    qty_filled        INTEGER CHECK (qty_filled IS NULL OR qty_filled >= 0),
    spent             INTEGER CHECK (spent IS NULL OR spent >= 0),
    state             TEXT NOT NULL,
    kind              TEXT NOT NULL CHECK (kind IN ('posted', 'fill_change', 'snapshot', 'terminal', 'departed')),
    unresolved_reason TEXT CHECK (unresolved_reason IS NULL
                           OR unresolved_reason IN ('identity_mismatch', 'inconsistent_progress', 'ambiguous_duplicate')),
    submitted_parent  TEXT CHECK (submitted_parent IS NULL
                           OR (json_valid(submitted_parent) AND length(submitted_parent) <= 4096)),
    received_at_ms    INTEGER NOT NULL CHECK (received_at_ms >= 0),
    PRIMARY KEY (user_id, character_id, event_id),
    CHECK (kind = 'departed' OR qty_filled IS NOT NULL),
    CHECK (submitted_parent IS NULL OR unresolved_reason IS NOT NULL),
    FOREIGN KEY (user_id, character_id, offer_uuid) REFERENCES ge_offers (user_id, character_id, uuid) ON DELETE CASCADE,
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
) WITHOUT ROWID;

CREATE TABLE decisions (
    row_id        INTEGER PRIMARY KEY AUTOINCREMENT
                  CHECK (row_id > 0 AND row_id <= 9007199254740991),
    user_id       TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id  TEXT NOT NULL,
    device_id     TEXT,
    decided_at_ms INTEGER NOT NULL CHECK (decided_at_ms >= 0),
    recommendation_id        INTEGER NOT NULL,
    item_id       INTEGER NOT NULL,
    action        TEXT NOT NULL CHECK (action IN ('accept', 'skip')),
    buy           INTEGER NOT NULL CHECK (buy >= 0),
    sell          INTEGER NOT NULL CHECK (sell >= 0),
    qty           INTEGER NOT NULL CHECK (qty >= 0),
    net_unit      REAL NOT NULL,
    offer_uuid    TEXT,
    decision_id   TEXT NOT NULL CHECK (length(decision_id) BETWEEN 1 AND 128),
    FOREIGN KEY (user_id, character_id, recommendation_id)
        REFERENCES recommendations (user_id, character_id, recommendation_id) ON DELETE CASCADE,
    FOREIGN KEY (user_id, character_id, offer_uuid) REFERENCES ge_offers (user_id, character_id, uuid),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
);

CREATE TABLE flip_overrides (
    user_id       TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id  TEXT NOT NULL,
    uuid          TEXT NOT NULL,
    override      TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
    updated_at_ms INTEGER NOT NULL CHECK (updated_at_ms >= 0),
    PRIMARY KEY (user_id, character_id, uuid),
    FOREIGN KEY (user_id, character_id, uuid) REFERENCES ge_offers (user_id, character_id, uuid) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE notified_fills (
    user_id        TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id   TEXT NOT NULL,
    uuid           TEXT NOT NULL,
    notified_at_ms INTEGER NOT NULL CHECK (notified_at_ms >= 0),
    PRIMARY KEY (user_id, character_id, uuid),
    FOREIGN KEY (user_id, character_id, uuid) REFERENCES ge_offers (user_id, character_id, uuid) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE browser_sessions (
    session_id          TEXT NOT NULL PRIMARY KEY,
    user_id              TEXT REFERENCES users(user_id) ON DELETE CASCADE,
    token_hash           TEXT NOT NULL UNIQUE,
    data                 BLOB NOT NULL,
    created_at_ms        INTEGER NOT NULL CHECK (created_at_ms >= 0),
    last_seen_at_ms      INTEGER NOT NULL CHECK (last_seen_at_ms >= 0),
    expires_at_ms        INTEGER NOT NULL CHECK (expires_at_ms >= 0),
    authenticated_at_ms  INTEGER CHECK (authenticated_at_ms IS NULL OR authenticated_at_ms >= 0),
    revoked_at_ms        INTEGER CHECK (revoked_at_ms IS NULL OR revoked_at_ms >= 0),
    user_agent_label     TEXT NOT NULL,
    CHECK ((user_id IS NULL AND authenticated_at_ms IS NULL)
        OR (user_id IS NOT NULL AND authenticated_at_ms IS NOT NULL))
);

CREATE TABLE account_actions (
    action_id        TEXT NOT NULL PRIMARY KEY,
    user_id          TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    token_hash       TEXT NOT NULL UNIQUE,
    purpose          TEXT NOT NULL CHECK (purpose IN
                         ('verify_email', 'reset_password', 'change_email', 'reactivate')),
    target_email     TEXT,
    target_email_key TEXT,
    created_at_ms    INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms    INTEGER NOT NULL CHECK (expires_at_ms >= created_at_ms),
    consumed_at_ms   INTEGER CHECK (consumed_at_ms IS NULL OR consumed_at_ms >= 0),
    superseded_by_action_id TEXT CHECK (superseded_by_action_id <> action_id),
    delivery_state TEXT NOT NULL DEFAULT 'accepted' CHECK (delivery_state IN ('pending', 'accepted', 'refused')),
    resend_key TEXT CHECK (resend_key IS NULL OR purpose = 'verify_email'),
    registration_hash TEXT CHECK (registration_hash IS NULL OR purpose = 'verify_email'),
    CHECK ((target_email IS NULL) = (target_email_key IS NULL)),
    CHECK ((purpose IN ('verify_email', 'change_email')) = (target_email IS NOT NULL))
);

CREATE TABLE plugin_sessions (
    session_id      TEXT NOT NULL PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    device_id       TEXT NOT NULL,
    scope           TEXT NOT NULL,
    created_at_ms   INTEGER NOT NULL CHECK (created_at_ms >= 0),
    last_seen_at_ms INTEGER CHECK (last_seen_at_ms IS NULL OR last_seen_at_ms >= 0),
    expires_at_ms   INTEGER NOT NULL CHECK (expires_at_ms >= created_at_ms),
    revoked_at_ms   INTEGER CHECK (revoked_at_ms IS NULL OR revoked_at_ms >= 0),
    revoke_reason   TEXT CHECK (revoke_reason IS NULL OR revoked_at_ms IS NOT NULL),
    UNIQUE (user_id, session_id),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
);

CREATE TABLE plugin_access_tokens (
    token_hash        TEXT NOT NULL PRIMARY KEY,
    user_id           TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    session_id        TEXT NOT NULL,
    created_at_ms     INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms     INTEGER NOT NULL CHECK (expires_at_ms >= created_at_ms),
    FOREIGN KEY (user_id, session_id) REFERENCES plugin_sessions (user_id, session_id) ON DELETE CASCADE
);

CREATE TABLE plugin_refresh_tokens (
    token_hash            TEXT NOT NULL PRIMARY KEY,
    user_id               TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    session_id            TEXT NOT NULL,
    created_at_ms         INTEGER NOT NULL CHECK (created_at_ms >= 0),
    consumed_at_ms        INTEGER CHECK (consumed_at_ms IS NULL OR consumed_at_ms >= 0),
    consumed_request_hash TEXT,
    CHECK ((consumed_at_ms IS NULL) = (consumed_request_hash IS NULL)),
    FOREIGN KEY (user_id, session_id) REFERENCES plugin_sessions (user_id, session_id) ON DELETE CASCADE
);

CREATE TABLE plugin_refresh_recoveries (
    consumed_hash        TEXT NOT NULL PRIMARY KEY,
    user_id              TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    session_id           TEXT NOT NULL,
    successor_hash       TEXT NOT NULL UNIQUE,
    access_expires_at_ms INTEGER NOT NULL CHECK (access_expires_at_ms >= 0),
    created_at_ms        INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms        INTEGER NOT NULL CHECK (expires_at_ms > created_at_ms),
    key_version          INTEGER NOT NULL CHECK (key_version > 0),
    key_check            TEXT NOT NULL,
    ciphertext           BLOB NOT NULL,
    FOREIGN KEY (user_id, session_id) REFERENCES plugin_sessions (user_id, session_id) ON DELETE CASCADE,
    FOREIGN KEY (user_id, session_id, consumed_hash) REFERENCES plugin_refresh_tokens (user_id, session_id, token_hash) ON DELETE CASCADE,
    FOREIGN KEY (user_id, session_id, successor_hash) REFERENCES plugin_refresh_tokens (user_id, session_id, token_hash) ON DELETE CASCADE
);

CREATE TABLE plugin_authorizations (
    request_id           TEXT NOT NULL PRIMARY KEY,
    client_id            TEXT NOT NULL CHECK (client_id = 'flip-runelite'),
    redirect_uri         TEXT NOT NULL,
    code_challenge       TEXT NOT NULL,
    scope                TEXT NOT NULL,
    state                TEXT NOT NULL,
    device_name          TEXT NOT NULL,
    requested_device_id  TEXT,
    user_id              TEXT REFERENCES users(user_id) ON DELETE CASCADE,
    device_id            TEXT,
    status               TEXT NOT NULL CHECK (status IN ('pending', 'approved', 'denied', 'consumed', 'revoked')),
    created_at_ms        INTEGER NOT NULL CHECK (created_at_ms >= 0),
    request_expires_at_ms INTEGER NOT NULL CHECK (request_expires_at_ms > created_at_ms),
    decided_at_ms        INTEGER CHECK (decided_at_ms IS NULL OR decided_at_ms >= created_at_ms),
    code_hash            TEXT UNIQUE,
    code_expires_at_ms   INTEGER CHECK (code_expires_at_ms IS NULL OR code_expires_at_ms > decided_at_ms),
    consumed_at_ms       INTEGER CHECK (consumed_at_ms IS NULL OR consumed_at_ms >= decided_at_ms),
    CHECK ((user_id IS NULL) = (device_id IS NULL)),
    CHECK ((status = 'pending' AND user_id IS NULL AND decided_at_ms IS NULL AND code_hash IS NULL AND code_expires_at_ms IS NULL AND consumed_at_ms IS NULL)
        OR (status = 'denied' AND user_id IS NULL AND decided_at_ms IS NOT NULL AND code_hash IS NULL AND code_expires_at_ms IS NULL AND consumed_at_ms IS NULL)
        OR (status = 'approved' AND user_id IS NOT NULL AND decided_at_ms IS NOT NULL AND code_hash IS NOT NULL AND code_expires_at_ms IS NOT NULL AND consumed_at_ms IS NULL)
        OR (status = 'consumed' AND user_id IS NOT NULL AND decided_at_ms IS NOT NULL AND code_hash IS NOT NULL AND code_expires_at_ms IS NOT NULL AND consumed_at_ms IS NOT NULL)
        OR (status = 'revoked' AND user_id IS NOT NULL AND decided_at_ms IS NOT NULL AND code_hash IS NOT NULL AND code_expires_at_ms IS NOT NULL AND consumed_at_ms IS NULL)),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
);

CREATE TABLE characters (
    character_id              TEXT NOT NULL PRIMARY KEY,
    user_id                   TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    account_hash              INTEGER NOT NULL CHECK (account_hash <> -1),
    display_name              TEXT CHECK (display_name IS NULL OR length(display_name) BETWEEN 1 AND 64),
    membership                TEXT NOT NULL CHECK (membership IN ('member', 'f2p', 'unknown')),
    membership_observed_at_ms INTEGER CHECK (membership_observed_at_ms IS NULL OR membership_observed_at_ms >= 0),
    linked_at_ms              INTEGER NOT NULL CHECK (linked_at_ms >= 0),
    offer_revision            INTEGER NOT NULL DEFAULT 0 CHECK (offer_revision >= 0),
    UNIQUE (user_id, character_id),
    UNIQUE (user_id, account_hash),
    CHECK ((membership = 'unknown') = (membership_observed_at_ms IS NULL))
);

CREATE TABLE primary_characters (
    user_id      TEXT NOT NULL PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
    character_id TEXT NOT NULL,
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id)
);

CREATE TABLE character_slots (
    slot_id             TEXT NOT NULL PRIMARY KEY,
    user_id             TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    kind                TEXT NOT NULL CHECK (kind IN ('free', 'purchased')),
    created_at_ms       INTEGER NOT NULL CHECK (created_at_ms >= 0),
    cooldown_ends_at_ms INTEGER CHECK (cooldown_ends_at_ms IS NULL OR (kind = 'purchased' AND cooldown_ends_at_ms > created_at_ms)),
    retired_at_ms       INTEGER CHECK (retired_at_ms IS NULL OR (kind = 'purchased' AND retired_at_ms >= created_at_ms)),
    UNIQUE (user_id, slot_id)
);

CREATE TABLE character_assignments (
    assignment_id  TEXT NOT NULL PRIMARY KEY,
    user_id        TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    slot_id        TEXT NOT NULL,
    character_id   TEXT NOT NULL,
    assigned_at_ms INTEGER NOT NULL CHECK (assigned_at_ms >= 0),
    ended_at_ms    INTEGER CHECK (ended_at_ms IS NULL OR ended_at_ms >= assigned_at_ms),
    FOREIGN KEY (user_id, slot_id) REFERENCES character_slots (user_id, slot_id),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id)
);

CREATE TABLE character_connections (
    handle_digest   TEXT NOT NULL PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    account_hash    INTEGER NOT NULL CHECK (account_hash <> -1),
    display_name    TEXT CHECK (display_name IS NULL OR length(display_name) BETWEEN 1 AND 64),
    membership      TEXT NOT NULL CHECK (membership IN ('member', 'f2p', 'unknown')),
    created_at_ms   INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms   INTEGER NOT NULL CHECK (expires_at_ms > created_at_ms),
    confirmed_at_ms INTEGER CHECK (confirmed_at_ms IS NULL OR confirmed_at_ms >= created_at_ms),
    character_id    TEXT,
    outcome         TEXT CHECK (outcome IN ('assigned', 'inactive')),
    CHECK ((confirmed_at_ms IS NULL) = (character_id IS NULL) AND (confirmed_at_ms IS NULL) = (outcome IS NULL)),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id)
);

CREATE TABLE usage_windows (
    user_id      TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    opened_at_ms INTEGER NOT NULL CHECK (opened_at_ms >= 0),
    ends_at_ms   INTEGER NOT NULL,
    PRIMARY KEY (user_id, opened_at_ms),
    CHECK (ends_at_ms = opened_at_ms + 604800000)
) WITHOUT ROWID;

CREATE TABLE usage_ideas (
    user_id             TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    window_opened_at_ms INTEGER NOT NULL,
    character_id        TEXT NOT NULL,
    item_id             INTEGER NOT NULL CHECK (item_id > 0),
    first_served_at_ms  INTEGER NOT NULL,
    last_served_at_ms   INTEGER NOT NULL,
    PRIMARY KEY (user_id, window_opened_at_ms, character_id, item_id),
    FOREIGN KEY (user_id, window_opened_at_ms) REFERENCES usage_windows (user_id, opened_at_ms),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id),
    CHECK (window_opened_at_ms <= first_served_at_ms AND first_served_at_ms <= last_served_at_ms
        AND last_served_at_ms < window_opened_at_ms + 604800000)
) WITHOUT ROWID;

CREATE TABLE usage_uses (
    user_id             TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    window_opened_at_ms INTEGER NOT NULL,
    character_id        TEXT NOT NULL,
    item_id             INTEGER NOT NULL,
    recorded_at_ms      INTEGER NOT NULL CHECK (recorded_at_ms >= 0),
    PRIMARY KEY (user_id, window_opened_at_ms, character_id, item_id),
    FOREIGN KEY (user_id, window_opened_at_ms, character_id, item_id)
        REFERENCES usage_ideas (user_id, window_opened_at_ms, character_id, item_id)
) WITHOUT ROWID;

CREATE TABLE usage_allocated_buys (
    user_id             TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id        TEXT NOT NULL,
    offer_uuid          TEXT NOT NULL,
    window_opened_at_ms INTEGER NOT NULL,
    item_id             INTEGER NOT NULL,
    allocated_at_ms     INTEGER NOT NULL CHECK (allocated_at_ms >= 0),
    PRIMARY KEY (user_id, character_id, offer_uuid),
    FOREIGN KEY (user_id, character_id, offer_uuid) REFERENCES ge_offers (user_id, character_id, uuid),
    FOREIGN KEY (user_id, window_opened_at_ms, character_id, item_id)
        REFERENCES usage_uses (user_id, window_opened_at_ms, character_id, item_id)
) WITHOUT ROWID;

CREATE TABLE billing_accounts (
 user_id TEXT PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
 customer_id TEXT UNIQUE,
 subscription_id TEXT UNIQUE,
 subscription_status TEXT,
 interval TEXT CHECK (interval IS NULL OR interval IN ('monthly','annual')),
 capacity INTEGER NOT NULL DEFAULT 0 CHECK (capacity IN (0,1,3,5,7)),
 period_end_ms INTEGER,
 reconciliation_seq INTEGER NOT NULL DEFAULT 0,
 stripe_period_end_ms INTEGER NOT NULL DEFAULT 0,
 stripe_invoice_created INTEGER NOT NULL DEFAULT 0,
 stripe_invoice_id TEXT NOT NULL DEFAULT '',
 stripe_stage INTEGER NOT NULL DEFAULT 0,
 future_revision INTEGER NOT NULL DEFAULT 0,
 grace_period_end_ms INTEGER,
 grace_deadline_ms INTEGER,
 grace_expired_at_ms INTEGER,
 restored_at_ms INTEGER,
 restored_character_ids TEXT NOT NULL DEFAULT '[]'
);

CREATE TABLE billing_purchases (
 purchase_id TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
 mutation_key TEXT NOT NULL,
 characters INTEGER NOT NULL CHECK (characters IN (1,3,5,7)),
 interval TEXT NOT NULL CHECK (interval IN ('monthly','annual')),
 target_character_id TEXT,
 session_id TEXT UNIQUE,
 checkout_url TEXT,
 status TEXT NOT NULL CHECK (status IN ('pending','completed','abandoned','failed')),
 created_at_ms INTEGER NOT NULL,
 checkout_origin TEXT NOT NULL DEFAULT '',
 checkout_expires_at_ms INTEGER NOT NULL DEFAULT 0,
 target_superseded INTEGER NOT NULL DEFAULT 0,
 context_digest TEXT NOT NULL DEFAULT '',
 FOREIGN KEY (user_id,target_character_id) REFERENCES characters(user_id,character_id),
 UNIQUE (user_id,mutation_key)
);

CREATE TABLE billing_events (
 event_id TEXT PRIMARY KEY,
 customer_id TEXT,
 applied_at_ms INTEGER NOT NULL
);

CREATE TABLE billing_contexts (
 handle_digest BLOB PRIMARY KEY,
 characters INTEGER NOT NULL CHECK(characters IN (1,3,5,7)),
 interval TEXT NOT NULL CHECK(interval IN ('monthly','annual')),
 target_character_id TEXT,
 expires_at_ms INTEGER NOT NULL
);

CREATE TABLE billing_increases (
 increase_id TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
 mutation_key TEXT NOT NULL,
 characters INTEGER NOT NULL CHECK(characters IN (3,5,7)),
 target_character_id TEXT,
 subscription_id TEXT NOT NULL,
 invoice_id TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL CHECK(status IN ('pending','completed','failed','failed_unsent')),
 created_at_ms INTEGER NOT NULL,
 proration_date INTEGER NOT NULL DEFAULT 0,
 target_state TEXT NOT NULL DEFAULT 'open' CHECK (target_state IN ('open','assigned','superseded','retired')),
 FOREIGN KEY (user_id,target_character_id) REFERENCES characters(user_id,character_id),
 UNIQUE(user_id,mutation_key)
);

CREATE TABLE billing_futures (user_id TEXT PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE, subscription_id TEXT NOT NULL, quantity INTEGER NOT NULL CHECK(quantity BETWEEN 1 AND 4), interval TEXT NOT NULL CHECK(interval IN ('monthly','annual')), renew INTEGER NOT NULL CHECK(renew IN (0,1)), effective_at_ms INTEGER NOT NULL, kept_character_ids TEXT NOT NULL DEFAULT '[]', reduction INTEGER NOT NULL DEFAULT 0 CHECK(reduction IN (0,1)));

CREATE TABLE billing_reduction_mutations (user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE, mutation_key TEXT NOT NULL, revision INTEGER NOT NULL, quantity INTEGER NOT NULL, kept_character_ids TEXT NOT NULL, result_revision INTEGER NOT NULL, result_json TEXT NOT NULL DEFAULT '', PRIMARY KEY(user_id,mutation_key));

CREATE TABLE billing_future_mutations (user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE, mutation_key TEXT NOT NULL, revision INTEGER NOT NULL, renew INTEGER NOT NULL CHECK(renew IN (0,1)), result_revision INTEGER NOT NULL, PRIMARY KEY(user_id,mutation_key));

CREATE TABLE billing_interval_mutations (user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE, mutation_key TEXT NOT NULL, revision INTEGER NOT NULL, interval TEXT NOT NULL CHECK(interval IN ('monthly','annual')), result_revision INTEGER NOT NULL, PRIMARY KEY(user_id,mutation_key));

CREATE TABLE billing_grace_assignments (
 user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
 slot_id TEXT NOT NULL,
 character_id TEXT NOT NULL,
 cooldown_ends_at_ms INTEGER,
 PRIMARY KEY (user_id,slot_id),
 UNIQUE (user_id,character_id),
 FOREIGN KEY (user_id,slot_id) REFERENCES character_slots(user_id,slot_id),
 FOREIGN KEY (user_id,character_id) REFERENCES characters(user_id,character_id)
);

CREATE TABLE billing_cancellations (
 customer_id TEXT PRIMARY KEY,
 subscription_id TEXT,
 retained_at_ms INTEGER NOT NULL,
 keep_until_ms INTEGER NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0,
 next_attempt_at_ms INTEGER NOT NULL
);

CREATE INDEX security_events_time
    ON security_events (occurred_at_ms, event_id);

CREATE INDEX recommendations_character_time
    ON recommendations (user_id, character_id, created_at_ms, recommendation_id);

CREATE UNIQUE INDEX recommendations_character_request
    ON recommendations (user_id, character_id, request_key) WHERE request_key IS NOT NULL;

CREATE INDEX offers_character_item
    ON ge_offers (user_id, character_id, item_id, completed_at_ms);

CREATE INDEX offers_character_item_last_move
    ON ge_offers (user_id, character_id, item_id, is_buy, COALESCE(completed_at_ms, posted_at_ms, 0))
    WHERE pairing = 'none';

CREATE UNIQUE INDEX observations_character_device_offer_seq
    ON ge_offer_observations (user_id, character_id, device_id, offer_uuid, offer_seq) WHERE device_id IS NOT NULL;

CREATE UNIQUE INDEX observations_character_offer_seq_no_device
    ON ge_offer_observations (user_id, character_id, offer_uuid, offer_seq) WHERE device_id IS NULL;

CREATE INDEX observations_character_offer_time
    ON ge_offer_observations (user_id, character_id, offer_uuid, observed_at_ms, offer_seq);

CREATE UNIQUE INDEX decisions_character_decision
    ON decisions (user_id, character_id, decision_id);

CREATE INDEX decisions_character_recommendation
    ON decisions (user_id, character_id, recommendation_id);

CREATE INDEX browser_sessions_user_expiry
    ON browser_sessions (user_id, expires_at_ms);

CREATE INDEX browser_sessions_expiry
    ON browser_sessions (expires_at_ms);

CREATE INDEX account_actions_user_purpose_expiry
    ON account_actions (user_id, purpose, expires_at_ms);

CREATE INDEX plugin_sessions_user_device
    ON plugin_sessions (user_id, device_id);

CREATE INDEX plugin_access_tokens_expiry
    ON plugin_access_tokens (expires_at_ms);

CREATE UNIQUE INDEX plugin_refresh_tokens_one_live
    ON plugin_refresh_tokens (session_id) WHERE consumed_at_ms IS NULL;

CREATE UNIQUE INDEX plugin_refresh_tokens_family_hash
    ON plugin_refresh_tokens (user_id, session_id, token_hash);

CREATE INDEX plugin_refresh_recoveries_expiry
    ON plugin_refresh_recoveries (expires_at_ms);

CREATE INDEX plugin_refresh_recoveries_session
    ON plugin_refresh_recoveries (user_id, session_id);

CREATE INDEX plugin_authorizations_expiry ON plugin_authorizations (request_expires_at_ms);

CREATE INDEX plugin_authorizations_user_status ON plugin_authorizations (user_id, status);

CREATE UNIQUE INDEX character_slots_one_free
    ON character_slots (user_id) WHERE kind = 'free';

CREATE UNIQUE INDEX character_assignments_one_per_character
    ON character_assignments (user_id, character_id) WHERE ended_at_ms IS NULL;

CREATE UNIQUE INDEX character_assignments_one_per_slot
    ON character_assignments (user_id, slot_id) WHERE ended_at_ms IS NULL;

CREATE INDEX character_connections_by_expiry
    ON character_connections (user_id, expires_at_ms);

CREATE INDEX usage_ideas_by_item
    ON usage_ideas (user_id, character_id, item_id, first_served_at_ms);

CREATE UNIQUE INDEX billing_one_pending_purchase ON billing_purchases(user_id) WHERE status='pending';

CREATE INDEX billing_contexts_expiry ON billing_contexts(expires_at_ms);

CREATE UNIQUE INDEX billing_one_pending_increase ON billing_increases(user_id) WHERE status='pending';

CREATE TRIGGER users_active_insert_verified
    BEFORE INSERT ON users
    WHEN NEW.status = 'active' AND NEW.email_verified_at_ms IS NULL
BEGIN
    SELECT RAISE(ABORT, 'an active Account needs email_verified_at_ms');
END;

CREATE TRIGGER users_active_update_verified
    BEFORE UPDATE OF status, email_verified_at_ms ON users
    WHEN NEW.status = 'active' AND NEW.email_verified_at_ms IS NULL
BEGIN
    SELECT RAISE(ABORT, 'an active Account needs email_verified_at_ms');
END;

CREATE TRIGGER users_pending_insert_unverified
    BEFORE INSERT ON users
    WHEN NEW.status = 'pending' AND NEW.email_verified_at_ms IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'a pending Account cannot have email_verified_at_ms');
END;

CREATE TRIGGER users_pending_update_unverified
    BEFORE UPDATE OF status, email_verified_at_ms ON users
    WHEN NEW.status = 'pending' AND NEW.email_verified_at_ms IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'a pending Account cannot have email_verified_at_ms');
END;

CREATE TRIGGER ge_offers_origin_immutable
    BEFORE UPDATE OF origin ON ge_offers
    WHEN NEW.origin IS NOT OLD.origin
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.origin is immutable');
END;

CREATE TRIGGER ge_offers_departed_one_way
    BEFORE UPDATE OF departed ON ge_offers
    WHEN OLD.departed = 1 AND NEW.departed = 0
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.departed cannot be cleared');
END;

CREATE TRIGGER ge_offers_pairing_set_once
    BEFORE UPDATE OF pairing, duplicate_of ON ge_offers
    WHEN OLD.pairing <> 'none'
     AND (NEW.pairing IS NOT OLD.pairing OR NEW.duplicate_of IS NOT OLD.duplicate_of)
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.pairing is set once');
END;

CREATE TRIGGER ge_offers_insert_pairing_target
    BEFORE INSERT ON ge_offers
    WHEN NEW.duplicate_of IS NOT NULL
     AND (NEW.duplicate_of = NEW.uuid OR EXISTS (SELECT 1 FROM ge_offers t
         WHERE t.user_id = NEW.user_id AND t.character_id = NEW.character_id
           AND t.uuid = NEW.duplicate_of AND t.pairing <> 'none'))
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.duplicate_of needs a distinct counted Offer');
END;

CREATE TRIGGER ge_offers_insert_target_stays_counted
    BEFORE INSERT ON ge_offers
    WHEN (NEW.pairing <> 'none' OR EXISTS (SELECT 1 FROM ge_offers target
         WHERE target.user_id = NEW.user_id AND target.character_id = NEW.character_id AND target.uuid = NEW.uuid))
     AND EXISTS (SELECT 1 FROM ge_offers d
         WHERE d.user_id = NEW.user_id AND d.character_id = NEW.character_id AND d.duplicate_of = NEW.uuid)
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.pairing target stays counted and cannot be replaced');
END;

CREATE TRIGGER ge_offers_insert_pairing_set_once
    BEFORE INSERT ON ge_offers
    WHEN EXISTS (SELECT 1 FROM ge_offers old
        WHERE old.user_id = NEW.user_id AND old.character_id = NEW.character_id AND old.uuid = NEW.uuid
          AND old.pairing <> 'none'
          AND (NEW.pairing IS NOT old.pairing OR NEW.duplicate_of IS NOT old.duplicate_of))
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.pairing is set once');
END;

CREATE TRIGGER ge_offers_update_pairing_target
    BEFORE UPDATE OF pairing, duplicate_of, user_id, character_id ON ge_offers
    WHEN NEW.duplicate_of IS NOT NULL
     AND (OLD.pairing = 'none' OR NEW.user_id <> OLD.user_id OR NEW.character_id <> OLD.character_id)
     AND (NEW.duplicate_of = NEW.uuid OR EXISTS (SELECT 1 FROM ge_offers t
         WHERE t.user_id = NEW.user_id AND t.character_id = NEW.character_id
           AND t.uuid = NEW.duplicate_of AND t.pairing <> 'none'))
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.duplicate_of needs a distinct counted Offer');
END;

CREATE TRIGGER ge_offers_pairing_target_stays_counted
    BEFORE UPDATE OF pairing, user_id, character_id, uuid ON ge_offers
    WHEN NEW.pairing <> 'none'
     AND (OLD.pairing = 'none' OR NEW.user_id <> OLD.user_id
          OR NEW.character_id <> OLD.character_id OR NEW.uuid <> OLD.uuid)
     AND EXISTS (SELECT 1 FROM ge_offers d
         WHERE d.user_id = NEW.user_id AND d.character_id = NEW.character_id AND d.duplicate_of = NEW.uuid)
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.pairing target stays counted');
END;

CREATE TRIGGER ge_offers_update_replace_pairing_guard
    BEFORE UPDATE OF user_id, character_id, uuid ON ge_offers
    WHEN (NEW.user_id IS NOT OLD.user_id OR NEW.character_id IS NOT OLD.character_id OR NEW.uuid IS NOT OLD.uuid)
     AND EXISTS (SELECT 1 FROM ge_offers target
         WHERE target.user_id = NEW.user_id AND target.character_id = NEW.character_id AND target.uuid = NEW.uuid
           AND (target.pairing <> 'none' OR EXISTS (SELECT 1 FROM ge_offers d
               WHERE d.user_id = target.user_id AND d.character_id = target.character_id
                 AND d.duplicate_of = target.uuid)))
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.pairing target or established pair cannot be replaced');
END;

CREATE TRIGGER ge_offers_first_progress_set_once
    BEFORE UPDATE OF first_state, first_qty_filled ON ge_offers
    WHEN NEW.first_state IS NOT OLD.first_state OR NEW.first_qty_filled IS NOT OLD.first_qty_filled
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.first_progress is set once');
END;

CREATE TRIGGER ge_offers_insert_valid
    BEFORE INSERT ON ge_offers
    WHEN NEW.state NOT IN ('BUYING', 'SELLING', 'BOUGHT', 'SOLD', 'CANCELLED_BUY', 'CANCELLED_SELL')
      OR NEW.qty_filled > NEW.qty_total
BEGIN
    SELECT RAISE(ABORT, 'ge_offers needs a known state and qty_filled <= qty_total');
END;

CREATE TRIGGER ge_offers_update_valid
    BEFORE UPDATE OF state, qty_filled, qty_total ON ge_offers
    WHEN NEW.state NOT IN ('BUYING', 'SELLING', 'BOUGHT', 'SOLD', 'CANCELLED_BUY', 'CANCELLED_SELL')
      OR NEW.qty_filled > NEW.qty_total
BEGIN
    SELECT RAISE(ABORT, 'ge_offers needs a known state and qty_filled <= qty_total');
END;

CREATE TRIGGER ge_offer_observations_immutable
    BEFORE UPDATE ON ge_offer_observations
BEGIN
    SELECT RAISE(ABORT, 'ge_offer_observations rows are immutable');
END;

CREATE TRIGGER decisions_insert_offer_needs_accept
    BEFORE INSERT ON decisions
    WHEN NEW.offer_uuid IS NOT NULL AND NEW.action <> 'accept'
BEGIN
    SELECT RAISE(ABORT, 'only an accepted decision can link an offer');
END;

CREATE TRIGGER decisions_update_offer_needs_accept
    BEFORE UPDATE OF action, offer_uuid ON decisions
    WHEN NEW.offer_uuid IS NOT NULL AND NEW.action <> 'accept'
BEGIN
    SELECT RAISE(ABORT, 'only an accepted decision can link an offer');
END;

CREATE TRIGGER recommendations_insert_request_key_hash
    BEFORE INSERT ON recommendations
    WHEN (NEW.request_key IS NULL) <> (NEW.request_hash IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'recommendations: a request key needs its hash');
END;

CREATE TRIGGER recommendations_update_request_key_hash
    BEFORE UPDATE OF request_key, request_hash ON recommendations
    WHEN (NEW.request_key IS NULL) <> (NEW.request_hash IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'recommendations: a request key needs its hash');
END;

CREATE TRIGGER account_actions_insert_consumed_inside_interval
    BEFORE INSERT ON account_actions
    WHEN NEW.consumed_at_ms IS NOT NULL
        AND (NEW.consumed_at_ms < NEW.created_at_ms OR NEW.consumed_at_ms >= NEW.expires_at_ms)
BEGIN
    SELECT RAISE(ABORT, 'consumed_at_ms must lie in [created_at_ms, expires_at_ms)');
END;

CREATE TRIGGER account_actions_update_consumed_inside_interval
    BEFORE UPDATE OF created_at_ms, expires_at_ms, consumed_at_ms ON account_actions
    WHEN NEW.consumed_at_ms IS NOT NULL
        AND (NEW.consumed_at_ms < NEW.created_at_ms OR NEW.consumed_at_ms >= NEW.expires_at_ms)
BEGIN
    SELECT RAISE(ABORT, 'consumed_at_ms must lie in [created_at_ms, expires_at_ms)');
END;

CREATE TRIGGER plugin_authorizations_insert_timing
    BEFORE INSERT ON plugin_authorizations
    WHEN NEW.decided_at_ms >= NEW.request_expires_at_ms OR NEW.consumed_at_ms >= NEW.code_expires_at_ms
BEGIN
    SELECT RAISE(ABORT, 'plugin authorization decided after its request or consumed after its code expired');
END;

CREATE TRIGGER plugin_authorizations_update_timing
    BEFORE UPDATE OF request_expires_at_ms, decided_at_ms, code_expires_at_ms, consumed_at_ms ON plugin_authorizations
    WHEN NEW.decided_at_ms >= NEW.request_expires_at_ms OR NEW.consumed_at_ms >= NEW.code_expires_at_ms
BEGIN
    SELECT RAISE(ABORT, 'plugin authorization decided after its request or consumed after its code expired');
END;

CREATE TRIGGER ge_offers_insert_revision
    AFTER INSERT ON ge_offers
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE user_id = NEW.user_id AND character_id = NEW.character_id;
END;

CREATE TRIGGER ge_offers_update_revision
    AFTER UPDATE ON ge_offers
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE (user_id = NEW.user_id AND character_id = NEW.character_id)
       OR (user_id = OLD.user_id AND character_id = OLD.character_id);
END;

CREATE TRIGGER ge_offers_delete_revision
    AFTER DELETE ON ge_offers
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE user_id = OLD.user_id AND character_id = OLD.character_id;
END;

CREATE TRIGGER ge_offer_observations_insert_revision
    AFTER INSERT ON ge_offer_observations
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE user_id = NEW.user_id AND character_id = NEW.character_id;
END;

CREATE TRIGGER ge_offer_observations_delete_revision
    AFTER DELETE ON ge_offer_observations
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE user_id = OLD.user_id AND character_id = OLD.character_id;
END;

CREATE TRIGGER character_assignments_insert_retired_slot
    BEFORE INSERT ON character_assignments
    WHEN NEW.ended_at_ms IS NULL AND EXISTS (SELECT 1 FROM character_slots
        WHERE user_id = NEW.user_id AND slot_id = NEW.slot_id AND retired_at_ms IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT, 'character_assignments: a retired slot takes no open assignment');
END;

CREATE TRIGGER character_assignments_update_retired_slot
    BEFORE UPDATE OF slot_id, ended_at_ms ON character_assignments
    WHEN NEW.ended_at_ms IS NULL AND EXISTS (SELECT 1 FROM character_slots
        WHERE user_id = NEW.user_id AND slot_id = NEW.slot_id AND retired_at_ms IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT, 'character_assignments: a retired slot takes no open assignment');
END;

CREATE TRIGGER character_slots_retire_assigned
    BEFORE UPDATE OF retired_at_ms ON character_slots
    WHEN NEW.retired_at_ms IS NOT NULL AND EXISTS (SELECT 1 FROM character_assignments
        WHERE user_id = NEW.user_id AND slot_id = NEW.slot_id AND ended_at_ms IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'character_slots: a slot with an open assignment cannot retire');
END;

CREATE TRIGGER usage_windows_never_overlap
    BEFORE INSERT ON usage_windows
    WHEN EXISTS (SELECT 1 FROM usage_windows w WHERE w.user_id = NEW.user_id
        AND w.opened_at_ms < NEW.ends_at_ms AND NEW.opened_at_ms < w.ends_at_ms)
BEGIN
    SELECT RAISE(ABORT, 'usage windows never overlap');
END;

CREATE TRIGGER usage_allocated_buys_counted_buy
    BEFORE INSERT ON usage_allocated_buys
    WHEN NOT EXISTS (SELECT 1 FROM ge_offers o WHERE o.user_id = NEW.user_id
        AND o.character_id = NEW.character_id AND o.uuid = NEW.offer_uuid
        AND o.is_buy = 1 AND o.pairing = 'none' AND o.item_id = NEW.item_id)
BEGIN
    SELECT RAISE(ABORT, 'an allocated buy is a counted buy Offer of its use''s item');
END;

CREATE TRIGGER billing_accounts_insert_expired_grace
    BEFORE INSERT ON billing_accounts
    WHEN NEW.grace_expired_at_ms IS NOT NULL AND (NEW.capacity > 0 OR NEW.grace_deadline_ms IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'billing_accounts: an expired grace needs capacity 0 and its deadline');
END;

CREATE TRIGGER billing_accounts_update_expired_grace
    BEFORE UPDATE OF capacity, grace_deadline_ms, grace_expired_at_ms ON billing_accounts
    WHEN NEW.grace_expired_at_ms IS NOT NULL AND (NEW.capacity > 0 OR NEW.grace_deadline_ms IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'billing_accounts: an expired grace needs capacity 0 and its deadline');
END;
