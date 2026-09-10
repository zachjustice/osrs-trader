CREATE TABLE runs (
    run_id      INTEGER PRIMARY KEY,   -- unix ts of the run
    git_sha     TEXT NOT NULL,
    semantics   INTEGER NOT NULL,      -- see plans/done/2026_08_08-rewrite.md Definitions
    config_json TEXT NOT NULL          -- full resolved operator config
);
CREATE TABLE suggestions (
    run_id        INTEGER NOT NULL REFERENCES runs(run_id),
    item_id       INTEGER NOT NULL,
    name          TEXT NOT NULL,
    buy_price     INTEGER NOT NULL,
    sell_price    INTEGER NOT NULL,
    qty           INTEGER NOT NULL,
    net_unit      REAL NOT NULL,
    e_profit      REAL NOT NULL,
    p_buy         REAL NOT NULL,        -- point estimate
    p_sell        REAL NOT NULL,        -- point estimate
    p_buy_lcb     REAL,
    p_sell_lcb    REAL,
    ess_buy       REAL,
    ess_sell      REAL,
    q             REAL NOT NULL,
    horizon_hours REAL NOT NULL,
    sell_window_hours REAL,
    expected_hold_h   REAL,
    PRIMARY KEY (run_id, item_id)
) WITHOUT ROWID;
CREATE TABLE ge_offers (
    uuid              TEXT PRIMARY KEY,
    item_id           INTEGER NOT NULL,
    item_name         TEXT NOT NULL,
    is_buy            INTEGER NOT NULL,
    price             INTEGER NOT NULL,
    qty_filled        INTEGER NOT NULL,
    qty_total         INTEGER NOT NULL,
    slot              INTEGER,
    state             TEXT NOT NULL,
    completed_at_ms   INTEGER,
    posted_at_ms      INTEGER,
    imported_at       INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE flip_overrides (
    uuid        TEXT PRIMARY KEY,
    override    TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
    updated_at  INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE notified_fills (
    uuid          TEXT PRIMARY KEY,
    notified_at   INTEGER NOT NULL
) WITHOUT ROWID;
