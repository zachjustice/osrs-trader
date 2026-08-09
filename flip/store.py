"""SQLite storage for full-market 5-minute price aggregates.

Phase 3 (plans/rewrite.md, "DB schemas") slims this store's remit to the ONE
re-derivable table it truly owns: `five_minute`. Coverage and missing-window
detection are now DERIVED from that table directly --

    SELECT ts, COUNT(*) FROM five_minute WHERE ts BETWEEN ? AND ?
    GROUP BY ts HAVING COUNT(*) >= :min_rows

-- with no `collected_windows` bookkeeping. `derived_coverage_summary` /
`derived_missing_windows` implement this and are what Phase 4's rewritten
collect/status path consumes. See divergence #8: derived `window_count`
counts only windows that actually have data, so on the baseline snapshot it
is exactly 3 LOWER than main's `collected_windows`-based count (which
included 3 phantom `row_count = 0` rows) -- 2,783 vs 2,786.

BRANCH-GREEN (transitional, until Phase 4): the old `collected_windows`-based
`coverage_summary` / `missing_windows`, and the `suggestions`-table methods
(`insert_suggestions` / `load_suggestions`), are STILL READ by the not-yet-
rewritten legacy consumers (`cli._collect`/`_print_status`, `grade.py`,
`backtest.py`). They are kept VESTIGIAL and unchanged here so the branch stays
green; Phase 4 deletes them (and drops `collected_windows`/`suggestions` from
the schema entirely) once those readers move to the derived path + journal.db.
"""

from __future__ import annotations

import sqlite3
import time
from pathlib import Path

BUCKET_SECONDS = 300

# The minimum row count for a 5-minute window to count as "covered" in the
# derived coverage/missing path. Was the `min_window_rows` operator knob on
# main; now a code constant (Rule 4). A window with at least this many rows in
# `five_minute` is present; anything below (incl. the phantom row_count=0
# windows main's collected_windows recorded) is a gap to re-offer.
MIN_WINDOW_ROWS = 1

SCHEMA = """
CREATE TABLE IF NOT EXISTS five_minute (
    ts        INTEGER NOT NULL,
    item_id   INTEGER NOT NULL,
    avg_high_price     INTEGER,
    avg_low_price      INTEGER,
    high_price_volume  INTEGER NOT NULL DEFAULT 0,
    low_price_volume   INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (ts, item_id)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS collected_windows (
    ts          INTEGER PRIMARY KEY,
    fetched_at  INTEGER NOT NULL,
    row_count   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS suggestions (
    run_ts        INTEGER NOT NULL,
    item_id       INTEGER NOT NULL,
    name          TEXT NOT NULL,
    buy_price     INTEGER NOT NULL,
    sell_price    INTEGER NOT NULL,
    qty           INTEGER NOT NULL,
    net_unit      REAL NOT NULL,
    e_profit      REAL NOT NULL,
    p_buy         REAL NOT NULL,
    p_sell        REAL NOT NULL,
    q             REAL NOT NULL,
    horizon_hours REAL NOT NULL,
    PRIMARY KEY (run_ts, item_id)
) WITHOUT ROWID;
"""

# Additive, idempotent journal migrations run at connect. Old-schema DBs gain
# these columns; existing rows read back as NULL/None without error. Each is
# (column, type). p_buy/p_sell keep the point estimates — calibration is judged
# on those; the LCB columns record the conservative values ranking used.
_SUGGESTION_MIGRATIONS = [
    ("p_buy_lcb", "REAL"),
    ("p_sell_lcb", "REAL"),
    ("ess_buy", "REAL"),
    ("ess_sell", "REAL"),
    # Phase 3: the sell window this row was scored under (the grader reads it to
    # bound the sell search; NULL falls back to horizon_hours) and the predicted
    # buy→sell hold (for realized-vs-predicted hold in the grade summary).
    ("sell_window_hours", "REAL"),
    ("expected_hold_h", "REAL"),
]


class MarketStore:
    def __init__(self, db_path: str = "data/market.db"):
        self.db_path = db_path
        path = Path(db_path)
        path.parent.mkdir(parents=True, exist_ok=True)
        self.conn = sqlite3.connect(db_path)
        self.conn.execute("PRAGMA journal_mode=WAL")
        self.conn.executescript(SCHEMA)
        self._migrate_suggestions()
        self.conn.commit()

    def _migrate_suggestions(self) -> None:
        """Add any missing journal columns. Idempotent: ADD COLUMN only when
        the column is absent, so re-running is a no-op and old rows survive."""
        cols = {row[1] for row in
                self.conn.execute("PRAGMA table_info(suggestions)").fetchall()}
        for name, coltype in _SUGGESTION_MIGRATIONS:
            if name not in cols:
                self.conn.execute(
                    f"ALTER TABLE suggestions ADD COLUMN {name} {coltype}")

    def close(self) -> None:
        self.conn.close()

    def __enter__(self) -> "MarketStore":
        return self

    def __exit__(self, *exc) -> None:
        self.close()

    def insert_window(self, ts: int, data: dict, min_rows: int = 1) -> int:
        cur = self.conn.cursor()
        rows = [
            (
                ts,
                int(item_id),
                v.get("avgHighPrice"),
                v.get("avgLowPrice"),
                v.get("highPriceVolume", 0) or 0,
                v.get("lowPriceVolume", 0) or 0,
            )
            for item_id, v in data.items()
        ]
        # INSERT OR REPLACE (not IGNORE): 5-minute windows are only ever
        # inserted once fully closed and are then immutable, but if a stale or
        # partial row for this (ts, item_id) already exists — e.g. from an
        # older collector that snapshotted a still-open bucket — a re-collect
        # heals it instead of silently keeping the truncated values.
        cur.executemany(
            """INSERT OR REPLACE INTO five_minute
               (ts, item_id, avg_high_price, avg_low_price, high_price_volume, low_price_volume)
               VALUES (?, ?, ?, ?, ?, ?)""",
            rows,
        )
        inserted = cur.rowcount if cur.rowcount and cur.rowcount > 0 else 0
        # Only mark the window collected when it carries a plausible number of
        # rows. An empty ({}) or severely degraded payload — e.g. a transient
        # API hiccup that returns 200 with little/no data — is deliberately
        # left out of collected_windows so missing_windows keeps offering it
        # for backfill, rather than freezing a permanent hole that
        # coverage_summary reports as "covered". Any partial rows are still
        # written above and get healed (INSERT OR REPLACE) by a good re-fetch.
        if len(rows) >= min_rows:
            cur.execute(
                """INSERT OR REPLACE INTO collected_windows (ts, fetched_at, row_count)
                   VALUES (?, ?, ?)""",
                (ts, int(time.time()), len(rows)),
            )
        self.conn.commit()
        return inserted

    def missing_windows(
        self, start_ts: int, end_ts: int, min_rows: int = 1
    ) -> list[int]:
        # VESTIGIAL (branch-green, until Phase 4): reads `collected_windows`.
        # The derived replacement is `derived_missing_windows`. Kept unchanged
        # because `cli._collect`/`_print_status` still call this today.
        start = start_ts - (start_ts % BUCKET_SECONDS)
        end = end_ts - (end_ts % BUCKET_SECONDS)
        expected = list(range(start, end + 1, BUCKET_SECONDS))
        if not expected:
            return []
        # A window only counts as covered if it was recorded with at least
        # min_rows rows. This also heals empty/degraded windows persisted by
        # older collector code (row_count below the threshold): they fall back
        # into the missing set and get re-offered for backfill.
        cur = self.conn.execute(
            "SELECT ts FROM collected_windows WHERE ts BETWEEN ? AND ? AND row_count >= ?",
            (start, end, min_rows),
        )
        present = {row[0] for row in cur.fetchall()}
        return [ts for ts in expected if ts not in present]

    def load_item_series(
        self,
        item_id: int,
        start_ts: int | None = None,
        end_ts: int | None = None,
    ) -> list[dict]:
        query = """SELECT ts, avg_high_price, avg_low_price, high_price_volume, low_price_volume
                   FROM five_minute WHERE item_id = ?"""
        params: list = [item_id]
        if start_ts is not None:
            query += " AND ts >= ?"
            params.append(start_ts)
        if end_ts is not None:
            query += " AND ts <= ?"
            params.append(end_ts)
        query += " ORDER BY ts ASC"
        cur = self.conn.execute(query, params)
        return [
            {
                "timestamp": ts,
                "avgHighPrice": avg_high,
                "avgLowPrice": avg_low,
                "highPriceVolume": high_vol,
                "lowPriceVolume": low_vol,
            }
            for ts, avg_high, avg_low, high_vol, low_vol in cur.fetchall()
        ]

    def load_all_series(
        self,
        item_ids: list[int] | None = None,
        start_ts: int | None = None,
        end_ts: int | None = None,
    ) -> dict[int, list[dict]]:
        query = """SELECT item_id, ts, avg_high_price, avg_low_price, high_price_volume, low_price_volume
                   FROM five_minute WHERE 1=1"""
        params: list = []
        if item_ids is not None:
            placeholders = ",".join("?" for _ in item_ids)
            query += f" AND item_id IN ({placeholders})"
            params.extend(item_ids)
        if start_ts is not None:
            query += " AND ts >= ?"
            params.append(start_ts)
        if end_ts is not None:
            query += " AND ts <= ?"
            params.append(end_ts)
        query += " ORDER BY item_id ASC, ts ASC"
        cur = self.conn.execute(query, params)
        out: dict[int, list[dict]] = {}
        for item_id, ts, avg_high, avg_low, high_vol, low_vol in cur.fetchall():
            out.setdefault(item_id, []).append({
                "timestamp": ts,
                "avgHighPrice": avg_high,
                "avgLowPrice": avg_low,
                "highPriceVolume": high_vol,
                "lowPriceVolume": low_vol,
            })
        return out

    def insert_suggestions(self, run_ts: int, rows: list[dict]) -> None:
        """Journal one run's shortlist so `flip grade` can score it later.

        VESTIGIAL (branch-green, until Phase 4): the journal now lives in
        `journal.db` (`flip.journal.Journal`). Kept because `cli run` still
        writes here today; Phase 4 repoints `cli run` at the Journal and drops
        this table from `market.db`."""
        self.conn.executemany(
            """INSERT OR REPLACE INTO suggestions
               (run_ts, item_id, name, buy_price, sell_price, qty, net_unit,
                e_profit, p_buy, p_sell, q, horizon_hours,
                p_buy_lcb, p_sell_lcb, ess_buy, ess_sell,
                sell_window_hours, expected_hold_h)
               VALUES (:run_ts, :item_id, :name, :buy_price, :sell_price, :qty,
                       :net_unit, :e_profit, :p_buy, :p_sell, :q, :horizon_hours,
                       :p_buy_lcb, :p_sell_lcb, :ess_buy, :ess_sell,
                       :sell_window_hours, :expected_hold_h)""",
            [{"p_buy_lcb": None, "p_sell_lcb": None, "ess_buy": None,
              "ess_sell": None, "sell_window_hours": None, "expected_hold_h": None,
              **r, "run_ts": run_ts} for r in rows],
        )
        self.conn.commit()

    def load_suggestions(
        self, start_ts: int | None = None, end_ts: int | None = None
    ) -> list[dict]:
        # VESTIGIAL (branch-green, until Phase 4): reads market.db's
        # `suggestions`. The journal now lives in journal.db
        # (`flip.journal.Journal.load_suggestions`). Kept because `grade.py`
        # still reads here today.
        query = "SELECT * FROM suggestions WHERE 1=1"
        params: list = []
        if start_ts is not None:
            query += " AND run_ts >= ?"
            params.append(start_ts)
        if end_ts is not None:
            query += " AND run_ts <= ?"
            params.append(end_ts)
        query += " ORDER BY run_ts ASC, e_profit DESC"
        cur = self.conn.execute(query, params)
        cols = [c[0] for c in cur.description]
        return [dict(zip(cols, row)) for row in cur.fetchall()]

    def coverage_summary(self) -> dict:
        # VESTIGIAL (branch-green, until Phase 4): reads `collected_windows`,
        # so it includes the 3 phantom row_count=0 windows (divergence #8).
        # The derived replacement is `derived_coverage_summary`. Kept unchanged
        # because `cli._print_status`/`backtest` still call this today.
        cur = self.conn.execute(
            "SELECT MIN(ts), MAX(ts), COUNT(*) FROM collected_windows"
        )
        first_ts, last_ts, window_count = cur.fetchone()
        row_count = self.conn.execute("SELECT COUNT(*) FROM five_minute").fetchone()[0]
        if first_ts is None:
            expected_count = 0
            coverage = 0.0
        else:
            expected_count = (last_ts - first_ts) // BUCKET_SECONDS + 1
            coverage = window_count / expected_count if expected_count else 0.0
        return {
            "first_ts": first_ts,
            "last_ts": last_ts,
            "window_count": window_count,
            "expected_window_count": expected_count,
            "coverage": coverage,
            "row_count": row_count,
        }

    def top_items_by_volume(self, start_ts: int, end_ts: int, n: int) -> list[int]:
        cur = self.conn.execute(
            """SELECT item_id, SUM(high_price_volume + low_price_volume) AS vol
               FROM five_minute
               WHERE ts BETWEEN ? AND ?
               GROUP BY item_id
               ORDER BY vol DESC
               LIMIT ?""",
            (start_ts, end_ts, n),
        )
        return [row[0] for row in cur.fetchall()]

    # -- Derived coverage (the Phase 3 END-state path; divergence #8) --------
    #
    # No `collected_windows` bookkeeping: a window is "covered" iff at least
    # MIN_WINDOW_ROWS rows exist for its ts in `five_minute`. This counts only
    # windows that actually have data, so it excludes the phantom row_count=0
    # windows main's collected_windows recorded -- on the baseline snapshot,
    # exactly 3 fewer (2,783 vs 2,786).

    def _present_windows(
        self, start_ts: int, end_ts: int, min_rows: int = MIN_WINDOW_ROWS
    ) -> set[int]:
        """The set of bucket timestamps in [start_ts, end_ts] whose row count
        in `five_minute` is at least `min_rows`."""
        cur = self.conn.execute(
            """SELECT ts FROM five_minute
               WHERE ts BETWEEN ? AND ?
               GROUP BY ts HAVING COUNT(*) >= ?""",
            (start_ts, end_ts, min_rows),
        )
        return {row[0] for row in cur.fetchall()}

    def derived_missing_windows(
        self, start_ts: int, end_ts: int, min_rows: int = MIN_WINDOW_ROWS
    ) -> list[int]:
        """Missing 5-minute windows over [start_ts, end_ts], derived from
        `five_minute` rather than `collected_windows`. A window is missing
        when fewer than `min_rows` rows exist for it (this preserves the
        degraded-window re-offer semantics with zero bookkeeping)."""
        start = start_ts - (start_ts % BUCKET_SECONDS)
        end = end_ts - (end_ts % BUCKET_SECONDS)
        expected = list(range(start, end + 1, BUCKET_SECONDS))
        if not expected:
            return []
        present = self._present_windows(start, end, min_rows)
        return [ts for ts in expected if ts not in present]

    def derived_coverage_summary(self, min_rows: int = MIN_WINDOW_ROWS) -> dict:
        """Coverage over the full `five_minute` span, derived from the data.

        `window_count` counts only windows with at least `min_rows` rows, so
        it excludes phantom empty windows (divergence #8). `expected_window_
        count` spans first->last observed ts on the 5-minute grid."""
        first_ts, last_ts = self.conn.execute(
            "SELECT MIN(ts), MAX(ts) FROM five_minute"
        ).fetchone()
        row_count = self.conn.execute("SELECT COUNT(*) FROM five_minute").fetchone()[0]
        if first_ts is None:
            return {
                "first_ts": None, "last_ts": None, "window_count": 0,
                "expected_window_count": 0, "coverage": 0.0, "row_count": row_count,
            }
        window_count = self.conn.execute(
            """SELECT COUNT(*) FROM (
                   SELECT ts FROM five_minute
                   WHERE ts BETWEEN ? AND ?
                   GROUP BY ts HAVING COUNT(*) >= ?
               )""",
            (first_ts, last_ts, min_rows),
        ).fetchone()[0]
        expected_count = (last_ts - first_ts) // BUCKET_SECONDS + 1
        coverage = window_count / expected_count if expected_count else 0.0
        return {
            "first_ts": first_ts,
            "last_ts": last_ts,
            "window_count": window_count,
            "expected_window_count": expected_count,
            "coverage": coverage,
            "row_count": row_count,
        }
