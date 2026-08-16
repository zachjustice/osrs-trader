"""SQLite storage for full-market 5-minute price aggregates.

Phase 3 (plans/rewrite.md, "DB schemas") slimmed this store's remit to the
ONE re-derivable table it truly owns: `five_minute`. Coverage and
missing-window detection are DERIVED from that table directly --

    SELECT ts, COUNT(*) FROM five_minute WHERE ts BETWEEN ? AND ?
    GROUP BY ts HAVING COUNT(*) >= :min_rows

-- with no `collected_windows` bookkeeping. `derived_coverage_summary` /
`derived_missing_windows` implement this and are what `cli.py`'s collect/
status path consumes (Phase 4). See divergence #8: derived `window_count`
counts only windows that actually have data, so on the baseline snapshot it
is exactly 3 LOWER than the old `collected_windows`-based count would have
been (that count included 3 phantom `row_count = 0` rows) -- 2,783 vs 2,786.

Phase 4 dropped `collected_windows` and `suggestions` from the schema
entirely (old DB files still have them on disk; this code just never reads/
writes them again) along with their VESTIGIAL methods
(`coverage_summary`, `missing_windows`, `insert_suggestions`,
`load_suggestions`) -- their last legacy readers (the pre-rewrite cli.py/
grade.py/backtest.py bodies) are gone; suggestions now live in journal.db
(`flip.journal`).
"""

from __future__ import annotations

import sqlite3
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
"""
# `collected_windows` and `suggestions` are GONE from the schema (Phase 4):
# coverage/missing-windows derive from `five_minute` directly (see the module
# docstring); suggestions live in journal.db (`flip.journal`). Old DB files on
# disk may still carry those tables -- this code just never touches them.


class MarketStore:
    def __init__(self, db_path: str = "data/market.db"):
        self.db_path = db_path
        path = Path(db_path)
        path.parent.mkdir(parents=True, exist_ok=True)
        self.conn = sqlite3.connect(db_path)
        self.conn.execute("PRAGMA journal_mode=WAL")
        self.conn.executescript(SCHEMA)
        self.conn.commit()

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
        self.conn.commit()
        return inserted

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

    def hourly_metrics(
        self, start_ts: int, end_ts: int, item_ids: list[int] | None = None
    ) -> dict[int, list[tuple[float | None, float | None, int]]]:
        """Per-item, per-hour ``(ask_vwap, bid_vwap, volume)`` over
        ``[start_ts, end_ts]``, rolling the 5-minute grid up to whole hours.

        Used by the multi-hour prefilter (Change 1, 2026-08-15): it judges an
        item's persistence over a window of recent hours instead of one live
        ``/1h`` snapshot. The VWAP per side is ``Σ(price·vol)/Σ(vol)`` over the
        hour's buckets (a side with no trades that hour yields ``None``); volume
        is both sides summed. The 5m→1h aggregation runs in SQL so the whole
        market's window is one grouped scan, not thousands of Python rollups.
        Only hours that actually have data appear (the caller counts them as the
        item's history depth and falls back to the live 1h gate below its
        ``PREFILTER_MIN_HISTORY_HOURS`` floor)."""
        query = """SELECT item_id,
                          ts - (ts % 3600) AS hour,
                          SUM(high_price_volume) AS hv,
                          SUM(low_price_volume) AS lv,
                          SUM(avg_high_price * high_price_volume) AS hp_wsum,
                          SUM(avg_low_price * low_price_volume) AS lp_wsum
                   FROM five_minute
                   WHERE ts BETWEEN ? AND ?"""
        params: list = [start_ts, end_ts]
        if item_ids is not None:
            placeholders = ",".join("?" for _ in item_ids)
            query += f" AND item_id IN ({placeholders})"
            params.extend(item_ids)
        query += " GROUP BY item_id, hour ORDER BY item_id ASC, hour ASC"
        cur = self.conn.execute(query, params)
        out: dict[int, list[tuple[float | None, float | None, int]]] = {}
        for item_id, _hour, hv, lv, hp_wsum, lp_wsum in cur.fetchall():
            hv = hv or 0
            lv = lv or 0
            high = hp_wsum / hv if hv and hp_wsum is not None else None
            low = lp_wsum / lv if lv and lp_wsum is not None else None
            out.setdefault(item_id, []).append((high, low, hv + lv))
        return out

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

    # -- Derived coverage (divergence #8) ------------------------------------
    #
    # No `collected_windows` bookkeeping: a window is "covered" iff at least
    # MIN_WINDOW_ROWS rows exist for its ts in `five_minute`. This counts only
    # windows that actually have data, so it excludes the phantom
    # row_count=0 windows the pre-rewrite collected_windows table recorded --
    # on the baseline snapshot, exactly 3 fewer (2,783 vs 2,786).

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
