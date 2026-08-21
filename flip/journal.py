"""The irreplaceable operator record: `data/journal.db`.

Phase 3 (plans/rewrite.md, "DB schemas"): two tables replace the old
`suggestions` table on `market.db` --

  - `runs`: one row per `flip run` invocation (`run_id` = its unix ts),
    carrying the git sha, the SEMANTICS version (Definitions), and the full
    resolved operator config as JSON. Calibration queries slice by
    `runs.semantics`, never by comparing run timestamps to git history.
  - `suggestions`: the shortlist that run produced, FK'd to `runs.run_id`.

`ge_offers`/`flip_overrides` (Flipping Utilities import + manual
reclassification) also live here now -- everything under `flip/tradelog/`
opens `cfg.journal_path`, never `cfg.db_path` (Rule 6: operator data is
sacred; keeping it in the re-derivable market cache file would risk losing it
to a market.db rebuild).

Rule 6 governs every write in this module:
  - `runs` rows are inserted `ON CONFLICT(run_id) DO NOTHING` -- a re-run in
    the same second reuses the existing row rather than erroring or
    silently overwriting a different config/semantics under the same id.
  - `suggestions` rows are value-preserving across the one-time migration
    from `market.db`'s old journal (see `migrate_journal` below): the only
    permitted change is the `run_ts` -> `run_id` column rename, same value.
  - No secondary indexes anywhere -- row counts are in the dozens; full
    table scans are instant. Do not add any.
  - `PRAGMA foreign_keys = ON` on EVERY connect (SQLite defaults it OFF,
    which would let orphan suggestions slip in silently under a
    non-existent `run_id`).
  - Migrations are additive `ALTER TABLE ... ADD COLUMN` at connect, guarded
    by `PRAGMA user_version` so a downgrade (an old binary opening a newer
    journal.db) fails loudly instead of silently reading a truncated view.
"""

from __future__ import annotations

import json
import sqlite3
from pathlib import Path

# Bumped whenever this module adds a migration. `PRAGMA user_version` on the
# DB file is set to this after every connect; if the file's stored version is
# ever HIGHER than this module's SCHEMA_VERSION, this code is older than the
# database it's opening (a downgrade) and must fail loudly rather than read a
# partial/mismatched view.
SCHEMA_VERSION = 1

RUNS_SCHEMA = """
CREATE TABLE IF NOT EXISTS runs (
    run_id      INTEGER PRIMARY KEY,   -- unix ts of the run
    git_sha     TEXT NOT NULL,
    semantics   INTEGER NOT NULL,      -- see plans/rewrite.md Definitions
    config_json TEXT NOT NULL          -- full resolved operator config
);
"""

SUGGESTIONS_SCHEMA = """
CREATE TABLE IF NOT EXISTS suggestions (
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
"""

# ge_offers / flip_overrides: DDL unchanged from the old flip/offers.py (now
# flip/tradelog/offers.py). Moved here so operator data lives in one
# irreplaceable file, never the re-derivable market cache.
GE_OFFERS_SCHEMA = """
CREATE TABLE IF NOT EXISTS ge_offers (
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
"""

FLIP_OVERRIDES_SCHEMA = """
CREATE TABLE IF NOT EXISTS flip_overrides (
    uuid        TEXT PRIMARY KEY,
    override    TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
    updated_at  INTEGER NOT NULL
) WITHOUT ROWID;
"""

NOTIFIED_FILLS_SCHEMA = """
CREATE TABLE IF NOT EXISTS notified_fills (
    uuid          TEXT PRIMARY KEY,
    notified_at   INTEGER NOT NULL
) WITHOUT ROWID;
"""

SCHEMA = (RUNS_SCHEMA + SUGGESTIONS_SCHEMA + GE_OFFERS_SCHEMA + FLIP_OVERRIDES_SCHEMA
          + NOTIFIED_FILLS_SCHEMA)

# Columns in `suggestions`, in insert order -- also the column set copied
# byte-for-byte (Rule 6) from the old market.db `suggestions` table during
# migration, save for the run_ts -> run_id rename.
SUGGESTION_COLUMNS = (
    "run_id", "item_id", "name", "buy_price", "sell_price", "qty",
    "net_unit", "e_profit", "p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb",
    "ess_buy", "ess_sell", "q", "horizon_hours", "sell_window_hours",
    "expected_hold_h",
)


class SchemaVersionError(RuntimeError):
    """Raised when journal.db's stored `user_version` is newer than this
    code's SCHEMA_VERSION -- i.e. this is an old binary opening a database
    written by a newer one (a downgrade). Failing loudly beats silently
    reading a partial/mismatched view."""


class Journal:
    """Connection + schema owner for `journal.db`."""

    def __init__(self, journal_path: str = "data/journal.db"):
        self.journal_path = journal_path
        path = Path(journal_path)
        path.parent.mkdir(parents=True, exist_ok=True)
        self.conn = sqlite3.connect(journal_path)
        # SQLite defaults foreign_keys OFF; without this an orphan suggestion
        # (run_id not present in runs) would insert silently.
        self.conn.execute("PRAGMA foreign_keys = ON")
        self.conn.execute("PRAGMA journal_mode=WAL")
        self._migrate()
        self.conn.commit()

    def _migrate(self) -> None:
        stored_version = self.conn.execute("PRAGMA user_version").fetchone()[0]
        if stored_version > SCHEMA_VERSION:
            raise SchemaVersionError(
                f"{self.journal_path} was written by a newer schema "
                f"(user_version={stored_version}) than this code supports "
                f"(SCHEMA_VERSION={SCHEMA_VERSION}). Refusing to open a "
                "journal.db that a downgrade could silently corrupt or "
                "misread -- upgrade this checkout before touching it."
            )
        self.conn.executescript(SCHEMA)
        # Additive-ALTER-at-connect migrations go here as SCHEMA_VERSION
        # increments; none yet beyond the Phase 3 baseline schema.
        self.conn.execute(f"PRAGMA user_version = {SCHEMA_VERSION}")

    def close(self) -> None:
        self.conn.close()

    def __enter__(self) -> "Journal":
        return self

    def __exit__(self, exc_type, exc, tb) -> None:
        # Commit pending writes on a clean exit so `with Journal(...) as j: ...`
        # persists (the individual insert_run/insert_suggestions no longer
        # self-commit). On an exception, close() rolls back the open transaction.
        try:
            if exc_type is None:
                self.conn.commit()
        finally:
            self.close()

    # -- runs -----------------------------------------------------------

    def insert_run(self, run_id: int, git_sha: str, semantics: int, config: dict) -> None:
        """Insert one `runs` row. `ON CONFLICT DO NOTHING`: a re-run in the
        same second (same run_id) reuses the existing row rather than
        erroring or overwriting a possibly-different config/semantics."""
        self.conn.execute(
            """INSERT INTO runs (run_id, git_sha, semantics, config_json)
               VALUES (?, ?, ?, ?)
               ON CONFLICT(run_id) DO NOTHING""",
            (run_id, git_sha, semantics, json.dumps(config, sort_keys=True, default=str)),
        )

    def get_run(self, run_id: int) -> dict | None:
        cur = self.conn.execute(
            "SELECT run_id, git_sha, semantics, config_json FROM runs WHERE run_id = ?",
            (run_id,),
        )
        row = cur.fetchone()
        if row is None:
            return None
        return {
            "run_id": row[0], "git_sha": row[1], "semantics": row[2],
            "config": json.loads(row[3]),
        }

    def all_runs(self) -> list[dict]:
        cur = self.conn.execute(
            "SELECT run_id, git_sha, semantics, config_json FROM runs ORDER BY run_id ASC"
        )
        return [
            {"run_id": r[0], "git_sha": r[1], "semantics": r[2], "config": json.loads(r[3])}
            for r in cur.fetchall()
        ]

    # -- suggestions ------------------------------------------------------

    def insert_suggestions(self, run_id: int, rows: list[dict]) -> None:
        """Journal one run's shortlist. `run_id` must already exist in
        `runs` (insert the run row first) -- `PRAGMA foreign_keys = ON`
        rejects an orphan insert."""
        defaults = {
            "p_buy_lcb": None, "p_sell_lcb": None, "ess_buy": None,
            "ess_sell": None, "sell_window_hours": None, "expected_hold_h": None,
        }
        placeholders = ", ".join(f":{c}" for c in SUGGESTION_COLUMNS)
        self.conn.executemany(
            f"""INSERT OR REPLACE INTO suggestions
                ({", ".join(SUGGESTION_COLUMNS)})
                VALUES ({placeholders})""",
            [{**defaults, **r, "run_id": run_id} for r in rows],
        )

    def record_run(self, run_id: int, git_sha: str, semantics: int,
                   config: dict, rows: list[dict]) -> None:
        """Insert the run row and its suggestions in ONE transaction. A failure
        while writing the suggestions rolls back the run too, so `flip run` never
        leaves a `runs` row with no `suggestions` (atomic journaling). The
        individual insert_run / insert_suggestions no longer self-commit; this
        (and `migrate_journal`'s final commit) is where the transaction closes."""
        with self.conn:  # commits on success, rolls back on any exception
            self.insert_run(run_id, git_sha, semantics, config)
            self.insert_suggestions(run_id, rows)

    def load_suggestions(
        self, start_run_id: int | None = None, end_run_id: int | None = None
    ) -> list[dict]:
        query = "SELECT * FROM suggestions WHERE 1=1"
        params: list = []
        if start_run_id is not None:
            query += " AND run_id >= ?"
            params.append(start_run_id)
        if end_run_id is not None:
            query += " AND run_id <= ?"
            params.append(end_run_id)
        query += " ORDER BY run_id ASC, e_profit DESC"
        cur = self.conn.execute(query, params)
        cols = [c[0] for c in cur.description]
        return [dict(zip(cols, row)) for row in cur.fetchall()]


# ---------------------------------------------------------------------------
# One-time migration: market.db's old `suggestions` table -> journal.db
# ---------------------------------------------------------------------------
#
# The 9 historical runs and their SEMANTICS version, hardcoded per
# plans/rewrite.md "Phase 3 -- Persistence". The live journal (frozen in
# data/snapshots/rewrite-baseline.db) contains strata 1, 3, and 4 only -- no
# run was journaled while only Phase 1 (semantics 2) was deployed.
#
# Historical runs get sentinel git_sha '(pre-migration)' and config_json '{}'
# -- no source exists for either, and calibration slices by semantics, so the
# sentinels are safe.
#
# The assignment is COLUMN-EVIDENCED, and the migration ASSERTS the source's
# per-run column pattern matches this table before writing anything:
#   semantics 4  <=>  sell_window_hours NOT NULL  (Phase 3 sell window)
#   semantics 3  <=>  p_buy_lcb NOT NULL          (Phase 2 LCB columns)
#   semantics 1  <=>  neither                     (pre-overhaul)
HISTORICAL_RUNS: dict[int, int] = {
    1786060617: 1, 1786061156: 1, 1786061961: 1, 1786062536: 1,
    1786062689: 1, 1786159808: 1, 1786159909: 1,  # semantics 1 (38 rows total)
    1786197182: 3,                                 # semantics 3 (2 rows)
    1786198042: 4,                                 # semantics 4 (8 rows)
}
PRE_MIGRATION_SHA = "(pre-migration)"
PRE_MIGRATION_CONFIG = "{}"

# The `suggestions` columns that must survive migration byte-equal (Rule 6):
# every column except the run_ts -> run_id rename. Order-independent -- copied
# by NAME, never by position.
_PRESERVED_SUGGESTION_COLUMNS = tuple(c for c in SUGGESTION_COLUMNS if c != "run_id")


class MigrationError(RuntimeError):
    """Raised when the source DB doesn't match the hardcoded expectation --
    the column-evidence pattern, the run set, or a post-copy byte-equality
    check. The migration writes nothing when this fires (it asserts before
    writing), so the journal is never left half-populated."""


def _semantics_from_columns(rows: list[dict]) -> int:
    """Derive a run's semantics from its suggestion rows' column pattern.

      4 <=> every row has sell_window_hours NOT NULL
      3 <=> every row has p_buy_lcb NOT NULL (but no sell window)
      1 <=> neither

    A run whose rows disagree internally (some NULL, some not, on the
    evidencing column) is a corruption we refuse to guess through -- raise.
    """
    has_sell_window = [r["sell_window_hours"] is not None for r in rows]
    has_lcb = [r["p_buy_lcb"] is not None for r in rows]
    if all(has_sell_window):
        return 4
    if any(has_sell_window):
        raise MigrationError(
            "Run has a mix of NULL and non-NULL sell_window_hours across its "
            "rows -- cannot assign a single semantics version."
        )
    if all(has_lcb):
        return 3
    if any(has_lcb):
        raise MigrationError(
            "Run has a mix of NULL and non-NULL p_buy_lcb across its rows -- "
            "cannot assign a single semantics version."
        )
    return 1


def _source_suggestions_by_run(source_conn: sqlite3.Connection) -> dict[int, list[dict]]:
    """Read the source `suggestions` table into {run_ts: [row dicts]}.

    Rows come back keyed by source column name so the copy is by NAME, never
    positional -- the old and new column SETS are identical but the ORDER
    differs (old: run_ts, ..., p_buy_lcb late; new: run_id, ..., p_buy_lcb
    grouped with the other estimate columns)."""
    cur = source_conn.execute("SELECT * FROM suggestions")
    cols = [c[0] for c in cur.description]
    by_run: dict[int, list[dict]] = {}
    for row in cur.fetchall():
        d = dict(zip(cols, row))
        by_run.setdefault(d["run_ts"], []).append(d)
    return by_run


def _table_exists(conn: sqlite3.Connection, name: str) -> bool:
    return conn.execute(
        "SELECT 1 FROM sqlite_master WHERE type='table' AND name=?", (name,)
    ).fetchone() is not None


def migrate_journal(source_db_path: str, journal_path: str) -> dict:
    """Migrate the old market.db journal (`suggestions`) + operator ledgers
    (`ge_offers`/`flip_overrides`, if present) into a fresh `journal.db`.

    Rule 6 (operator data is sacred) governs every write:
      - `runs` is backfilled from the hardcoded HISTORICAL_RUNS table AFTER
        asserting the source's per-run column-evidence pattern matches it.
      - `suggestions` is copied VALUE-PRESERVING: the only change is
        run_ts -> run_id (same value); every other column is copied by name
        and asserted byte-equal to the source after the write.
      - `runs` is written BEFORE `suggestions` (foreign_keys = ON would
        otherwise reject the suggestion inserts).
      - `ge_offers`/`flip_overrides` are moved if the source has them; both
        are absent in the live/snapshot DB today, so they are created empty
        (correct).

    Idempotent: re-running produces identical counts with no duplicate rows
    (`runs` uses ON CONFLICT DO NOTHING; `suggestions` uses INSERT OR REPLACE
    on the (run_id, item_id) PK; the offer/override moves upsert by PK).

    Returns a reconciliation dict for the printed table.
    """
    source_conn = sqlite3.connect(source_db_path)
    try:
        by_run = _source_suggestions_by_run(source_conn)

        # -- ASSERT the source matches the hardcoded table BEFORE any write. --
        src_run_ids = set(by_run)
        expected_run_ids = set(HISTORICAL_RUNS)
        if src_run_ids != expected_run_ids:
            missing = sorted(expected_run_ids - src_run_ids)
            extra = sorted(src_run_ids - expected_run_ids)
            raise MigrationError(
                "Source suggestions run set does not match the hardcoded "
                f"HISTORICAL_RUNS table. Missing: {missing}. Unexpected: {extra}."
            )
        for run_id, expected_sem in HISTORICAL_RUNS.items():
            evidenced = _semantics_from_columns(by_run[run_id])
            if evidenced != expected_sem:
                raise MigrationError(
                    f"Run {run_id}: column evidence implies semantics "
                    f"{evidenced}, but the hardcoded table says {expected_sem}. "
                    "Refusing to migrate -- the source does not match the "
                    "plan's Phase 3 backfill table."
                )

        src_suggestion_total = sum(len(rows) for rows in by_run.values())

        # -- Move operator ledgers (both absent today -> created empty). --
        source_has_offers = _table_exists(source_conn, "ge_offers")
        source_has_overrides = _table_exists(source_conn, "flip_overrides")
        source_offers = (
            [dict(zip([c[0] for c in cur.description], r)) for r in cur.fetchall()]
            if source_has_offers and (cur := source_conn.execute("SELECT * FROM ge_offers"))
            else []
        )
        source_overrides = (
            [dict(zip([c[0] for c in cur.description], r)) for r in cur.fetchall()]
            if source_has_overrides and (cur := source_conn.execute("SELECT * FROM flip_overrides"))
            else []
        )
    finally:
        source_conn.close()

    # -- Write journal.db: runs, then suggestions, then ledgers. --
    with Journal(journal_path) as journal:
        conn = journal.conn

        for run_id, semantics in HISTORICAL_RUNS.items():
            journal.insert_run(run_id, PRE_MIGRATION_SHA, semantics, {})

        runs_created = conn.execute("SELECT COUNT(*) FROM runs").fetchone()[0]

        # Copy suggestions by column NAME (run_ts -> run_id, same value).
        for run_ts, rows in by_run.items():
            payload = []
            for src in rows:
                out = {"run_id": run_ts}
                for col in _PRESERVED_SUGGESTION_COLUMNS:
                    out[col] = src[col]
                payload.append(out)
            journal.insert_suggestions(run_ts, payload)

        suggestions_out = conn.execute("SELECT COUNT(*) FROM suggestions").fetchone()[0]

        # -- ASSERT every non-renamed column byte-equal to the source, and
        #    run_id == the source run_ts, for every migrated row (Rule 6). --
        migrated = journal.load_suggestions()
        migrated_by_key = {(r["run_id"], r["item_id"]): r for r in migrated}
        for run_ts, rows in by_run.items():
            for src in rows:
                key = (run_ts, src["item_id"])
                dst = migrated_by_key.get(key)
                if dst is None:
                    raise MigrationError(
                        f"Row {key} present in source but missing after migration."
                    )
                if dst["run_id"] != src["run_ts"]:
                    raise MigrationError(
                        f"Row {key}: run_id {dst['run_id']} != source run_ts "
                        f"{src['run_ts']} (the rename must preserve the value)."
                    )
                for col in _PRESERVED_SUGGESTION_COLUMNS:
                    if dst[col] != src[col]:
                        raise MigrationError(
                            f"Row {key} column {col!r} changed in migration: "
                            f"source {src[col]!r} != journal {dst[col]!r} "
                            "(Rule 6: suggestions survive value-equivalent)."
                        )

        # -- Move operator ledgers (upsert by PK -> idempotent). --
        offers_moved = 0
        for o in source_offers:
            conn.execute(
                """INSERT OR REPLACE INTO ge_offers
                   (uuid, item_id, item_name, is_buy, price, qty_filled, qty_total,
                    slot, state, completed_at_ms, posted_at_ms, imported_at)
                   VALUES (:uuid, :item_id, :item_name, :is_buy, :price, :qty_filled,
                           :qty_total, :slot, :state, :completed_at_ms, :posted_at_ms,
                           :imported_at)""",
                o,
            )
            offers_moved += 1
        overrides_moved = 0
        for ov in source_overrides:
            conn.execute(
                """INSERT OR REPLACE INTO flip_overrides (uuid, override, updated_at)
                   VALUES (:uuid, :override, :updated_at)""",
                ov,
            )
            overrides_moved += 1
        conn.commit()

    if suggestions_out != src_suggestion_total:
        raise MigrationError(
            f"Suggestion count mismatch: {src_suggestion_total} in source, "
            f"{suggestions_out} in journal after migration."
        )

    return {
        "suggestions_in": src_suggestion_total,
        "suggestions_out": suggestions_out,
        "runs_created": runs_created,
        "offers_moved": offers_moved,
        "overrides_moved": overrides_moved,
        "source_had_offers": source_has_offers,
        "source_had_overrides": source_has_overrides,
    }
