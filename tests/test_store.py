import pytest

from flip.store import BUCKET_SECONDS, MarketStore

BASE_TS = 1_752_000_000 - (1_752_000_000 % BUCKET_SECONDS)


class TestInsertAndLoad:
    def test_roundtrip_preserves_none(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            data = {
                "1": {"avgHighPrice": 110, "avgLowPrice": 100,
                      "highPriceVolume": 50, "lowPriceVolume": 60},
                "2": {"avgHighPrice": None, "avgLowPrice": None,
                      "highPriceVolume": 0, "lowPriceVolume": 0},
            }
            inserted = store.insert_window(BASE_TS, data)
            assert inserted == 2

            series1 = store.load_item_series(1)
            assert series1 == [{
                "timestamp": BASE_TS, "avgHighPrice": 110, "avgLowPrice": 100,
                "highPriceVolume": 50, "lowPriceVolume": 60,
            }]

            series2 = store.load_item_series(2)
            assert series2 == [{
                "timestamp": BASE_TS, "avgHighPrice": None, "avgLowPrice": None,
                "highPriceVolume": 0, "lowPriceVolume": 0,
            }]

    def test_duplicate_window_no_duplicate_rows(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            data = {"1": {"avgHighPrice": 110, "avgLowPrice": 100,
                          "highPriceVolume": 50, "lowPriceVolume": 60}}
            store.insert_window(BASE_TS, data)
            store.insert_window(BASE_TS, data)
            # Re-collecting a window never creates a duplicate (ts, item_id) row.
            assert len(store.load_item_series(1)) == 1

    def test_recollect_heals_partial_row(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            # Simulate a partial/truncated snapshot of a still-open bucket.
            store.insert_window(BASE_TS, {"1": {
                "avgHighPrice": 100, "avgLowPrice": 90,
                "highPriceVolume": 1, "lowPriceVolume": 1,
            }})
            # Re-collecting the now-finalized window overwrites the stale row
            # instead of being ignored (INSERT OR REPLACE, not IGNORE).
            store.insert_window(BASE_TS, {"1": {
                "avgHighPrice": 111, "avgLowPrice": 99,
                "highPriceVolume": 42, "lowPriceVolume": 37,
            }})
            series = store.load_item_series(1)
            assert series == [{
                "timestamp": BASE_TS, "avgHighPrice": 111, "avgLowPrice": 99,
                "highPriceVolume": 42, "lowPriceVolume": 37,
            }]

    def test_load_item_series_ascending_and_shape(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            for i, ts in enumerate([BASE_TS + 600, BASE_TS, BASE_TS + 300]):
                store.insert_window(ts, {"1": {
                    "avgHighPrice": 100 + i, "avgLowPrice": 90 + i,
                    "highPriceVolume": 1, "lowPriceVolume": 1,
                }})
            series = store.load_item_series(1)
            timestamps = [b["timestamp"] for b in series]
            assert timestamps == sorted(timestamps)
            assert set(series[0].keys()) == {
                "timestamp", "avgHighPrice", "avgLowPrice",
                "highPriceVolume", "lowPriceVolume",
            }

    def test_load_item_series_range_filter(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            for i in range(5):
                ts = BASE_TS + i * BUCKET_SECONDS
                store.insert_window(ts, {"1": {
                    "avgHighPrice": 100, "avgLowPrice": 90,
                    "highPriceVolume": 1, "lowPriceVolume": 1,
                }})
            series = store.load_item_series(
                1, start_ts=BASE_TS + BUCKET_SECONDS, end_ts=BASE_TS + 2 * BUCKET_SECONDS
            )
            assert [b["timestamp"] for b in series] == [
                BASE_TS + BUCKET_SECONDS, BASE_TS + 2 * BUCKET_SECONDS
            ]

    def test_load_all_series(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            store.insert_window(BASE_TS, {
                "1": {"avgHighPrice": 110, "avgLowPrice": 100,
                      "highPriceVolume": 5, "lowPriceVolume": 5},
                "2": {"avgHighPrice": 210, "avgLowPrice": 200,
                      "highPriceVolume": 3, "lowPriceVolume": 3},
            })
            all_series = store.load_all_series()
            assert set(all_series.keys()) == {1, 2}
            assert all_series[1][0]["avgHighPrice"] == 110

            filtered = store.load_all_series(item_ids=[2])
            assert set(filtered.keys()) == {2}


class TestMissingWindows:
    def test_gap_detection(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            windows = [BASE_TS, BASE_TS + BUCKET_SECONDS, BASE_TS + 3 * BUCKET_SECONDS]
            for ts in windows:
                store.insert_window(ts, {"1": {
                    "avgHighPrice": 100, "avgLowPrice": 90,
                    "highPriceVolume": 1, "lowPriceVolume": 1,
                }})
            missing = store.missing_windows(BASE_TS, BASE_TS + 4 * BUCKET_SECONDS)
            assert missing == [BASE_TS + 2 * BUCKET_SECONDS, BASE_TS + 4 * BUCKET_SECONDS]

    def test_no_gaps(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            for i in range(3):
                ts = BASE_TS + i * BUCKET_SECONDS
                store.insert_window(ts, {"1": {
                    "avgHighPrice": 100, "avgLowPrice": 90,
                    "highPriceVolume": 1, "lowPriceVolume": 1,
                }})
            missing = store.missing_windows(BASE_TS, BASE_TS + 2 * BUCKET_SECONDS)
            assert missing == []

    def test_all_missing_on_empty_store(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            missing = store.missing_windows(BASE_TS, BASE_TS + 2 * BUCKET_SECONDS)
            assert missing == [BASE_TS, BASE_TS + BUCKET_SECONDS, BASE_TS + 2 * BUCKET_SECONDS]

    def test_empty_window_not_marked_collected(self, tmp_path):
        # A transient API hiccup returning `data: {}` must NOT mark the window
        # covered — otherwise the gap is masked forever.
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            inserted = store.insert_window(BASE_TS, {})
            assert inserted == 0
            missing = store.missing_windows(BASE_TS, BASE_TS)
            assert missing == [BASE_TS]
            # Coverage summary must not count the empty window either.
            assert store.coverage_summary()["window_count"] == 0

    def test_recollect_heals_empty_window(self, tmp_path):
        # After a good re-fetch, the previously-empty window becomes covered.
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            store.insert_window(BASE_TS, {})
            assert store.missing_windows(BASE_TS, BASE_TS) == [BASE_TS]
            store.insert_window(BASE_TS, {"1": {
                "avgHighPrice": 100, "avgLowPrice": 90,
                "highPriceVolume": 1, "lowPriceVolume": 1,
            }})
            assert store.missing_windows(BASE_TS, BASE_TS) == []

    def test_min_rows_threshold_treats_degraded_as_missing(self, tmp_path):
        # A degraded window (fewer rows than min_rows) is re-offered even
        # though it was recorded, healing older partial collections.
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            store.insert_window(BASE_TS, {"1": {
                "avgHighPrice": 100, "avgLowPrice": 90,
                "highPriceVolume": 1, "lowPriceVolume": 1,
            }})
            # 1 row recorded; with a threshold of 2 it counts as degraded.
            assert store.missing_windows(BASE_TS, BASE_TS, min_rows=1) == []
            assert store.missing_windows(BASE_TS, BASE_TS, min_rows=2) == [BASE_TS]


class TestTopItemsByVolume:
    def test_ordering(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            store.insert_window(BASE_TS, {
                "1": {"avgHighPrice": 1, "avgLowPrice": 1, "highPriceVolume": 10, "lowPriceVolume": 10},
                "2": {"avgHighPrice": 1, "avgLowPrice": 1, "highPriceVolume": 100, "lowPriceVolume": 100},
                "3": {"avgHighPrice": 1, "avgLowPrice": 1, "highPriceVolume": 50, "lowPriceVolume": 50},
            })
            top = store.top_items_by_volume(BASE_TS, BASE_TS, n=2)
            assert top == [2, 3]

    def test_sums_across_windows(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            store.insert_window(BASE_TS, {
                "1": {"avgHighPrice": 1, "avgLowPrice": 1, "highPriceVolume": 10, "lowPriceVolume": 0},
            })
            store.insert_window(BASE_TS + BUCKET_SECONDS, {
                "1": {"avgHighPrice": 1, "avgLowPrice": 1, "highPriceVolume": 10, "lowPriceVolume": 0},
                "2": {"avgHighPrice": 1, "avgLowPrice": 1, "highPriceVolume": 5, "lowPriceVolume": 0},
            })
            top = store.top_items_by_volume(BASE_TS, BASE_TS + BUCKET_SECONDS, n=5)
            assert top == [1, 2]


class TestCoverageSummary:
    def test_empty_store(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            summary = store.coverage_summary()
            assert summary["window_count"] == 0
            assert summary["row_count"] == 0
            assert summary["coverage"] == 0.0
            assert summary["first_ts"] is None
            assert summary["last_ts"] is None

    def test_partial_coverage(self, tmp_path):
        db_path = str(tmp_path / "market.db")
        with MarketStore(db_path) as store:
            for ts in [BASE_TS, BASE_TS + 2 * BUCKET_SECONDS]:
                store.insert_window(ts, {"1": {
                    "avgHighPrice": 100, "avgLowPrice": 90,
                    "highPriceVolume": 1, "lowPriceVolume": 1,
                }})
            summary = store.coverage_summary()
            assert summary["first_ts"] == BASE_TS
            assert summary["last_ts"] == BASE_TS + 2 * BUCKET_SECONDS
            assert summary["window_count"] == 2
            assert summary["expected_window_count"] == 3
            assert summary["coverage"] == pytest.approx(2 / 3)
            assert summary["row_count"] == 2


# Pre-Phase-2 journal schema (no LCB/ESS columns), to seed an old DB.
_OLD_SUGGESTIONS_SCHEMA = """
CREATE TABLE suggestions (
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


class TestSuggestionMigration:
    def _seed_old_db(self, db_path):
        import sqlite3
        conn = sqlite3.connect(db_path)
        conn.executescript(_OLD_SUGGESTIONS_SCHEMA)
        conn.execute(
            """INSERT INTO suggestions (run_ts, item_id, name, buy_price,
               sell_price, qty, net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
               VALUES (100, 1, 'Old item', 90, 110, 5, 15.0, 75.0, 0.9, 0.8, 0.2, 12.0)""")
        conn.commit()
        conn.close()

    def test_migration_adds_columns_and_old_rows_read_none(self, tmp_path):
        db_path = str(tmp_path / "old.db")
        self._seed_old_db(db_path)
        # Opening through MarketStore runs the additive migration.
        with MarketStore(db_path) as store:
            rows = store.load_suggestions()
            assert len(rows) == 1
            old = rows[0]
            # Point estimates preserved; new columns present but NULL/None.
            assert old["p_buy"] == pytest.approx(0.9)
            assert old["p_sell"] == pytest.approx(0.8)
            for col in ("p_buy_lcb", "p_sell_lcb", "ess_buy", "ess_sell",
                        "sell_window_hours", "expected_hold_h"):
                assert col in old
                assert old[col] is None

    def test_migration_is_idempotent(self, tmp_path):
        db_path = str(tmp_path / "old.db")
        self._seed_old_db(db_path)
        # Two opens in a row must not raise (duplicate ADD COLUMN would).
        with MarketStore(db_path):
            pass
        with MarketStore(db_path) as store:
            assert len(store.load_suggestions()) == 1

    def test_new_columns_persist_on_insert(self, tmp_path):
        db_path = str(tmp_path / "new.db")
        with MarketStore(db_path) as store:
            store.insert_suggestions(200, [{
                "item_id": 2, "name": "New item", "buy_price": 90,
                "sell_price": 110, "qty": 5, "net_unit": 15.0, "e_profit": 60.0,
                "p_buy": 0.9, "p_sell": 0.8, "q": 0.2, "horizon_hours": 12.0,
                "p_buy_lcb": 0.7, "p_sell_lcb": 0.6, "ess_buy": 5.0, "ess_sell": 3.0,
                "sell_window_hours": 36.0, "expected_hold_h": 12.5,
            }])
            row = store.load_suggestions()[0]
            assert row["p_buy"] == pytest.approx(0.9)
            assert row["p_buy_lcb"] == pytest.approx(0.7)
            assert row["p_sell_lcb"] == pytest.approx(0.6)
            assert row["ess_buy"] == pytest.approx(5.0)
            assert row["ess_sell"] == pytest.approx(3.0)
            assert row["sell_window_hours"] == pytest.approx(36.0)
            assert row["expected_hold_h"] == pytest.approx(12.5)

    def test_insert_defaults_lcb_none_when_absent(self, tmp_path):
        # Callers that omit the LCB fields (e.g. a legacy caller) still insert;
        # the columns default to None.
        db_path = str(tmp_path / "new.db")
        with MarketStore(db_path) as store:
            store.insert_suggestions(300, [{
                "item_id": 3, "name": "Minimal", "buy_price": 90,
                "sell_price": 110, "qty": 5, "net_unit": 15.0, "e_profit": 60.0,
                "p_buy": 0.9, "p_sell": 0.8, "q": 0.2, "horizon_hours": 12.0,
            }])
            row = store.load_suggestions()[0]
            assert row["p_buy_lcb"] is None
            assert row["ess_sell"] is None
            assert row["sell_window_hours"] is None
            assert row["expected_hold_h"] is None
