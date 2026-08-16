"""Derived coverage / missing-window path (Phase 3, divergence #8).

`derived_coverage_summary` / `derived_missing_windows` compute coverage from
`five_minute` directly (COUNT(*) >= MIN_WINDOW_ROWS per ts), with NO
`collected_windows` bookkeeping. Divergence #8: the derived window_count
counts only windows with data, so on the baseline snapshot it is exactly 3
lower than main's collected_windows-based count (2,783 vs 2,786), which
included 3 phantom row_count=0 rows.
"""

from __future__ import annotations

from pathlib import Path

import pytest

from flip.store import BUCKET_SECONDS, MIN_WINDOW_ROWS, MarketStore

SNAPSHOT = Path("data/snapshots/rewrite-baseline.db")
BASE_TS = 1_752_000_000 - (1_752_000_000 % BUCKET_SECONDS)


def _win(item="1", vol=1):
    return {item: {"avgHighPrice": 100, "avgLowPrice": 90,
                   "highPriceVolume": vol, "lowPriceVolume": vol}}


class TestMinWindowRowsConstant:
    def test_default_is_one(self):
        assert MIN_WINDOW_ROWS == 1


class TestDerivedMissingWindows:
    def test_gap_detection(self, tmp_path):
        db = str(tmp_path / "m.db")
        with MarketStore(db) as store:
            for ts in (BASE_TS, BASE_TS + BUCKET_SECONDS, BASE_TS + 3 * BUCKET_SECONDS):
                store.insert_window(ts, _win())
            missing = store.derived_missing_windows(BASE_TS, BASE_TS + 4 * BUCKET_SECONDS)
            assert missing == [BASE_TS + 2 * BUCKET_SECONDS, BASE_TS + 4 * BUCKET_SECONDS]

    def test_no_gaps(self, tmp_path):
        db = str(tmp_path / "m.db")
        with MarketStore(db) as store:
            for i in range(3):
                store.insert_window(BASE_TS + i * BUCKET_SECONDS, _win())
            assert store.derived_missing_windows(BASE_TS, BASE_TS + 2 * BUCKET_SECONDS) == []

    def test_all_missing_on_empty_store(self, tmp_path):
        db = str(tmp_path / "m.db")
        with MarketStore(db) as store:
            assert store.derived_missing_windows(BASE_TS, BASE_TS + 2 * BUCKET_SECONDS) == [
                BASE_TS, BASE_TS + BUCKET_SECONDS, BASE_TS + 2 * BUCKET_SECONDS
            ]

    def test_empty_window_is_a_gap(self, tmp_path):
        # A window with NO five_minute rows (empty payload -> insert_window
        # writes nothing) is derived-missing, with zero bookkeeping.
        db = str(tmp_path / "m.db")
        with MarketStore(db) as store:
            store.insert_window(BASE_TS, {})
            assert store.derived_missing_windows(BASE_TS, BASE_TS) == [BASE_TS]

    def test_degraded_window_reoffered_by_min_rows(self, tmp_path):
        # A window with 1 row is present at min_rows=1, a gap at min_rows=2.
        db = str(tmp_path / "m.db")
        with MarketStore(db) as store:
            store.insert_window(BASE_TS, _win())
            assert store.derived_missing_windows(BASE_TS, BASE_TS, min_rows=1) == []
            assert store.derived_missing_windows(BASE_TS, BASE_TS, min_rows=2) == [BASE_TS]

    def test_strict_gap_path(self, tmp_path):
        # The --strict / collect gap path: a hole in the last window range is
        # reported as a gap by the derived path (used by `flip collect
        # --strict` after Phase 4 repoints it; proven here on the derived API).
        db = str(tmp_path / "m.db")
        with MarketStore(db) as store:
            store.insert_window(BASE_TS, _win())
            # BASE_TS+300 absent -> a gap in the range.
            gaps = store.derived_missing_windows(BASE_TS, BASE_TS + BUCKET_SECONDS)
            assert gaps == [BASE_TS + BUCKET_SECONDS]
            assert len(gaps) > 0  # what --strict tests for


class TestDerivedCoverageSummary:
    def test_empty_store(self, tmp_path):
        db = str(tmp_path / "m.db")
        with MarketStore(db) as store:
            s = store.derived_coverage_summary()
            assert s["first_ts"] is None
            assert s["last_ts"] is None
            assert s["window_count"] == 0
            assert s["expected_window_count"] == 0
            assert s["coverage"] == 0.0
            assert s["row_count"] == 0

    def test_partial_coverage_counts_only_windows_with_data(self, tmp_path):
        db = str(tmp_path / "m.db")
        with MarketStore(db) as store:
            store.insert_window(BASE_TS, _win())
            store.insert_window(BASE_TS + 2 * BUCKET_SECONDS, _win())
            s = store.derived_coverage_summary()
            assert s["first_ts"] == BASE_TS
            assert s["last_ts"] == BASE_TS + 2 * BUCKET_SECONDS
            assert s["window_count"] == 2
            assert s["expected_window_count"] == 3
            assert s["coverage"] == pytest.approx(2 / 3)
            assert s["row_count"] == 2


class TestDerivedVsSnapshotDivergence8:
    """The hard anchor: derived == 2783 (== golden 2786 - 3 phantom),
    expected == 7038, rows == 4,395,081, on the frozen snapshot."""

    def _store(self):
        if not SNAPSHOT.exists():
            pytest.skip(f"frozen snapshot absent: {SNAPSHOT}")
        return MarketStore(str(SNAPSHOT))

    def test_derived_coverage_anchor(self):
        with self._store() as store:
            s = store.derived_coverage_summary()
            assert s["window_count"] == 2783
            assert s["expected_window_count"] == 7038
            assert s["row_count"] == 4_395_081

    def test_derived_is_three_below_legacy(self):
        # Divergence #8: exactly 3 phantom row_count=0 windows are excluded.
        # The legacy collected_windows-based coverage_summary() (which counted
        # those 3 phantom rows) was deleted in Phase 4 along with the
        # collected_windows table itself; the golden count it reported on
        # this frozen snapshot -- 2,786, per plans/rewrite-log.md's Phase 0
        # entry and tests/golden/coverage.txt -- is the frozen literal
        # reference here.
        LEGACY_WINDOW_COUNT = 2786
        with self._store() as store:
            derived = store.derived_coverage_summary()["window_count"]
            assert derived == 2783
            assert LEGACY_WINDOW_COUNT - derived == 3


class TestHourlyMetrics:
    """`hourly_metrics` rolls the 5m grid up to per-hour (ask_vwap, bid_vwap,
    volume) tuples for the multi-hour prefilter (Change 1, 2026-08-15)."""

    def test_rolls_5m_into_hours_with_vwap_and_volume(self, tmp_path):
        db = str(tmp_path / "m.db")
        hour = BASE_TS - (BASE_TS % 3600)
        with MarketStore(db) as store:
            # Two 5m buckets in the same hour: ask VWAP is volume-weighted,
            # bid VWAP likewise; volume is both sides summed over the hour.
            store.insert_window(hour, {
                "1": {"avgHighPrice": 100, "avgLowPrice": 90,
                      "highPriceVolume": 10, "lowPriceVolume": 5}})
            store.insert_window(hour + 300, {
                "1": {"avgHighPrice": 120, "avgLowPrice": 80,
                      "highPriceVolume": 30, "lowPriceVolume": 15}})
            out = store.hourly_metrics(hour, hour + 3600)
        assert list(out) == [1]
        (high, low, vol), = out[1]
        # ask VWAP = (100*10 + 120*30) / 40 = 115; bid VWAP = (90*5 + 80*15)/20 = 82.5
        assert high == pytest.approx(115.0)
        assert low == pytest.approx(82.5)
        assert vol == 60  # 10+5 + 30+15

    def test_one_sided_hour_yields_none_for_the_absent_side(self, tmp_path):
        db = str(tmp_path / "m.db")
        hour = BASE_TS - (BASE_TS % 3600)
        with MarketStore(db) as store:
            store.insert_window(hour, {
                "1": {"avgHighPrice": 100, "avgLowPrice": None,
                      "highPriceVolume": 7, "lowPriceVolume": 0}})
            out = store.hourly_metrics(hour, hour + 3600)
        (high, low, vol), = out[1]
        assert high == pytest.approx(100.0)
        assert low is None
        assert vol == 7

    def test_only_hours_with_data_appear(self, tmp_path):
        db = str(tmp_path / "m.db")
        h0 = BASE_TS - (BASE_TS % 3600)
        with MarketStore(db) as store:
            store.insert_window(h0, _win())              # hour 0
            store.insert_window(h0 + 2 * 3600, _win())   # hour 2 (hour 1 empty)
            out = store.hourly_metrics(h0, h0 + 3 * 3600)
        assert len(out[1]) == 2  # only the two hours with data
