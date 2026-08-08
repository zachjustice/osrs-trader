"""SQLite storage for full-market 5-minute price aggregates."""

from __future__ import annotations

import sqlite3
import time
from pathlib import Path

BUCKET_SECONDS = 300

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
        """Journal one run's shortlist so `flip grade` can score it later."""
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
