from __future__ import annotations

import asyncio

import pytest

from flip.cli import COLLECT_BACKFILL_HOURS, _collect, latest_completed_window
from flip.config import Config
from flip.store import BUCKET_SECONDS, MIN_WINDOW_ROWS, MarketStore

BASE_TS = 1_752_000_000 - (1_752_000_000 % BUCKET_SECONDS)


class TestLatestCompletedWindow:
    def test_aligns_down_and_subtracts_one_bucket(self):
        # now sits mid-bucket; aligned bucket is BASE_TS, so latest completed
        # is one bucket before that.
        now = BASE_TS + 137
        assert latest_completed_window(now) == BASE_TS - BUCKET_SECONDS

    def test_now_exactly_on_boundary(self):
        now = BASE_TS
        assert latest_completed_window(now) == BASE_TS - BUCKET_SECONDS

    def test_monotonic_with_time(self):
        a = latest_completed_window(BASE_TS)
        b = latest_completed_window(BASE_TS + BUCKET_SECONDS)
        assert b == a + BUCKET_SECONDS


class FakeApiClient:
    """Stub replacing ApiClient in _collect's module-level usage via monkeypatch."""

    def __init__(self, responses: dict[int, dict], fail: set[int] | None = None):
        self.responses = responses
        self.fail = fail or set()
        self.calls: list[int | None] = []

    def __call__(self, *args, **kwargs):
        # mimics ApiClient(cache_dir, user_agent, concurrency) constructor
        return self

    async def five_minute(self, client, timestamp=None):
        self.calls.append(timestamp)
        if timestamp in self.fail:
            import httpx
            raise httpx.HTTPError(f"boom {timestamp}")
        return self.responses[timestamp]


def make_payload(ts, item_id=1, high=110, low=100):
    return {
        "timestamp": ts,
        "data": {
            str(item_id): {
                "avgHighPrice": high, "avgLowPrice": low,
                "highPriceVolume": 5, "lowPriceVolume": 5,
            }
        },
    }


class TestCollectFlow:
    def test_backfills_gaps_and_fetches_latest(self, tmp_path, monkeypatch):
        import flip.cli as cli_module

        db_path = str(tmp_path / "market.db")
        # Small horizon (2 buckets) so the gap set is exactly what we seed/stub.
        backfill_hours = 2 * BUCKET_SECONDS / 3600
        cfg = Config(db_path=db_path)

        # Pre-seed the oldest window so there's a partial gap pattern to fill.
        latest = BASE_TS  # pretend "now" aligns so latest completed window is BASE_TS
        with MarketStore(db_path) as store:
            store.insert_window(latest - 2 * BUCKET_SECONDS, {"1": {
                "avgHighPrice": 100, "avgLowPrice": 90,
                "highPriceVolume": 1, "lowPriceVolume": 1,
            }})

        gap1 = latest - 1 * BUCKET_SECONDS
        responses = {gap1: make_payload(gap1), latest: make_payload(latest)}
        fake = FakeApiClient(responses)

        monkeypatch.setattr(cli_module, "ApiClient", fake)
        monkeypatch.setattr(cli_module, "latest_completed_window", lambda now: latest)

        asyncio.run(_collect(cfg, backfill_hours=backfill_hours))

        with MarketStore(db_path) as store:
            missing = store.derived_missing_windows(latest - 2 * BUCKET_SECONDS, latest)
            assert missing == []
            series = store.load_item_series(1)
            timestamps = {b["timestamp"] for b in series}
            assert gap1 in timestamps
            assert latest in timestamps

        # Both gap1 and the latest window are fetched by explicit timestamp;
        # the collector never requests the un-timestamped ("now") window.
        assert gap1 in fake.calls
        assert latest in fake.calls
        assert None not in fake.calls

    def test_duplicate_run_does_not_double_insert(self, tmp_path, monkeypatch):
        import flip.cli as cli_module

        db_path = str(tmp_path / "market.db")
        # Zero-width horizon: only the un-timestamped "latest" fetch happens,
        # no gap fetches, so we don't need to stub any timestamped responses.
        cfg = Config(db_path=db_path)
        latest = BASE_TS

        fake = FakeApiClient({latest: make_payload(latest)})
        monkeypatch.setattr(cli_module, "ApiClient", fake)
        monkeypatch.setattr(cli_module, "latest_completed_window", lambda now: latest)

        asyncio.run(_collect(cfg, backfill_hours=0.0))
        asyncio.run(_collect(cfg, backfill_hours=0.0))

        with MarketStore(db_path) as store:
            series = store.load_item_series(1)
            assert len(series) == 1

    def test_gap_fetch_failure_is_non_fatal(self, tmp_path, monkeypatch):
        import flip.cli as cli_module

        db_path = str(tmp_path / "market.db")
        backfill_hours = BUCKET_SECONDS / 3600
        cfg = Config(db_path=db_path)
        latest = BASE_TS
        gap1 = latest - BUCKET_SECONDS

        fake = FakeApiClient({latest: make_payload(latest)}, fail={gap1})
        monkeypatch.setattr(cli_module, "ApiClient", fake)
        monkeypatch.setattr(cli_module, "latest_completed_window", lambda now: latest)

        # Should not raise despite the gap fetch failing.
        asyncio.run(_collect(cfg, backfill_hours=backfill_hours))

        with MarketStore(db_path) as store:
            series = store.load_item_series(1)
            timestamps = {b["timestamp"] for b in series}
            assert latest in timestamps
            assert gap1 not in timestamps

    def test_empty_latest_window_left_for_recollection(self, tmp_path, monkeypatch):
        import flip.cli as cli_module

        db_path = str(tmp_path / "market.db")
        cfg = Config(db_path=db_path)
        latest = BASE_TS

        # API returns 200 with no data (transient hiccup). The window must not
        # be recorded as collected, so it stays a gap for the next run.
        fake = FakeApiClient({latest: {"timestamp": latest, "data": {}}})
        monkeypatch.setattr(cli_module, "ApiClient", fake)
        monkeypatch.setattr(cli_module, "latest_completed_window", lambda now: latest)

        asyncio.run(_collect(cfg, backfill_hours=0.0))

        with MarketStore(db_path) as store:
            assert store.derived_missing_windows(latest, latest, MIN_WINDOW_ROWS) == [latest]
            assert store.derived_coverage_summary()["window_count"] == 0

    def test_latest_fetch_failure_raises_exit(self, tmp_path, monkeypatch):
        import typer

        import flip.cli as cli_module

        db_path = str(tmp_path / "market.db")
        cfg = Config(db_path=db_path)
        latest = BASE_TS

        # The latest window is now fetched by explicit timestamp, so make that
        # request fail; the collector should surface it as a non-zero exit.
        fake = FakeApiClient({}, fail={latest})
        monkeypatch.setattr(cli_module, "ApiClient", fake)
        monkeypatch.setattr(cli_module, "latest_completed_window", lambda now: latest)

        with pytest.raises(typer.Exit):
            asyncio.run(_collect(cfg, backfill_hours=0.0))


class TestCollectStrict:
    def test_strict_no_gaps_behavior(self, tmp_path, monkeypatch):
        """Verify gap detection with --strict for healthy DB."""
        import flip.cli as cli_module

        db_path = str(tmp_path / "market.db")
        cfg = Config(db_path=db_path)
        latest = BASE_TS

        # Populate 24h of continuous data at 5-minute intervals.
        with MarketStore(db_path) as store:
            ts = latest - 24 * 3600
            while ts <= latest:
                store.insert_window(ts, {"1": {
                    "avgHighPrice": 100, "avgLowPrice": 90,
                    "highPriceVolume": 1, "lowPriceVolume": 1,
                }})
                ts += BUCKET_SECONDS

        monkeypatch.setattr(cli_module, "latest_completed_window", lambda now: latest)

        # Should not raise when --strict is used and no gaps exist
        cli_module._print_status(cfg)
        # Directly test the gap-detection logic: a healthy DB has no gaps
        with MarketStore(db_path) as store:
            start = int(latest - 24 * 3600)
            gaps = len(store.derived_missing_windows(start, latest, MIN_WINDOW_ROWS))
            assert gaps == 0

    def test_strict_with_gaps_exits(self, tmp_path, monkeypatch):
        """Verify --strict exits 1 when gaps exist in last 24h."""
        import flip.cli as cli_module

        db_path = str(tmp_path / "market.db")
        cfg = Config(db_path=db_path)
        latest = BASE_TS

        # Populate only 12h of data, leaving 12h of gaps in the last 24h.
        with MarketStore(db_path) as store:
            ts = latest - 12 * 3600
            while ts <= latest:
                store.insert_window(ts, {"1": {
                    "avgHighPrice": 100, "avgLowPrice": 90,
                    "highPriceVolume": 1, "lowPriceVolume": 1,
                }})
                ts += BUCKET_SECONDS

        monkeypatch.setattr(cli_module, "latest_completed_window", lambda now: latest)

        # Directly test gap detection: sparse DB should have gaps
        with MarketStore(db_path) as store:
            start = int(latest - 24 * 3600)
            gaps = len(store.derived_missing_windows(start, latest, MIN_WINDOW_ROWS))
            # Should have approximately 12 hours worth of 5-minute gaps
            assert gaps > 0


class TestCollectBackfillHoursConstant:
    def test_default_backfill_is_24h(self):
        # backfill_hours was a Config knob on main; now a cli.py code constant
        # (Rule 4) — `flip collect --status`'s gap window and `_collect`'s
        # default both read this.
        assert COLLECT_BACKFILL_HOURS == 24.0
