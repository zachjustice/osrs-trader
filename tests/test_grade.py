"""Tests for suggestion journaling and grading."""

import pytest

from flip.config import Config
from flip.grade import calibration_summary, grade_all, grade_suggestion
from flip.store import BUCKET_SECONDS, MarketStore

RUN_TS = 1_700_000_000 - (1_700_000_000 % BUCKET_SECONDS)


def _sug(**over) -> dict:
    base = {
        "run_ts": RUN_TS, "item_id": 561, "name": "Nature rune",
        "buy_price": 100, "sell_price": 110, "qty": 1000,
        "net_unit": 7.8, "e_profit": 5000.0, "p_buy": 0.8, "p_sell": 0.7,
        "q": 0.2, "horizon_hours": 1.0,
    }
    base.update(over)
    return base


def _bucket(offset_buckets: int, low=None, high=None, low_vol=0, high_vol=0) -> dict:
    return {
        "timestamp": RUN_TS + offset_buckets * BUCKET_SECONDS,
        "avgLowPrice": low, "avgHighPrice": high,
        "lowPriceVolume": low_vol, "highPriceVolume": high_vol,
    }


def _full_window(builder) -> list[dict]:
    """12 buckets covering the 1h horizon; builder(i) -> bucket kwargs."""
    return [_bucket(i, **builder(i)) for i in range(12)]


def test_grade_round_trip_filled():
    series = _full_window(
        lambda i: {"low": 99, "low_vol": 5} if i == 2
        else {"high": 112, "high_vol": 5} if i == 6
        else {"low": 105, "high": 108, "low_vol": 1, "high_vol": 1})
    g = grade_suggestion(_sug(), series, Config())
    assert g.status == "filled"
    assert g.buy_touch_ts == RUN_TS + 2 * BUCKET_SECONDS
    assert g.sell_touch_ts == RUN_TS + 6 * BUCKET_SECONDS
    assert g.realized_profit == 7.8 * 1000


def test_grade_sell_before_buy_does_not_count():
    # Ask touches sell level only BEFORE the buy fills -> buy_only, not filled.
    series = _full_window(
        lambda i: {"high": 115, "high_vol": 5} if i == 1
        else {"low": 99, "low_vol": 5} if i == 5
        else {"low": 105, "high": 108, "low_vol": 1, "high_vol": 1})
    g = grade_suggestion(_sug(), series, Config())
    assert g.status == "buy_only"
    # Marked to the last ask print (108), post-tax: 108 - 2.16 - 100 = 5.84/unit.
    assert g.realized_profit == pytest.approx((108 - 108 * 0.02 - 100) * 1000)


def test_grade_no_fill():
    series = _full_window(lambda i: {"low": 105, "high": 108, "low_vol": 1, "high_vol": 1})
    g = grade_suggestion(_sug(), series, Config())
    assert g.status == "no_fill"
    assert g.realized_profit == 0


def test_grade_no_data():
    g = grade_suggestion(_sug(), [], Config())
    assert g.status == "no_data"


def test_grade_all_skips_pending_and_low_coverage(tmp_path):
    cfg = Config(db_path=str(tmp_path / "m.db"))
    now = RUN_TS + 2 * 3600
    with MarketStore(cfg.db_path) as store:
        store.insert_suggestions(RUN_TS, [_sug()])                    # elapsed
        store.insert_suggestions(int(now) - 600, [_sug(item_id=2)])   # pending
        # Only 2 of 12 horizon buckets present -> below min_coverage.
        for i in (0, 1):
            store.insert_window(RUN_TS + i * BUCKET_SECONDS, {
                "561": {"avgLowPrice": 99, "avgHighPrice": 112,
                        "lowPriceVolume": 5, "highPriceVolume": 5}})
    graded, pending = grade_all(cfg, now=now)
    assert len(pending) == 1
    assert len(graded) == 1
    assert graded[0].status == "no_data"


def test_grade_all_scores_with_coverage(tmp_path):
    cfg = Config(db_path=str(tmp_path / "m.db"))
    with MarketStore(cfg.db_path) as store:
        store.insert_suggestions(RUN_TS, [_sug()])
        for i in range(12):
            store.insert_window(RUN_TS + i * BUCKET_SECONDS, {
                "561": {"avgLowPrice": 99 if i == 2 else 105,
                        "avgHighPrice": 112 if i == 6 else 108,
                        "lowPriceVolume": 5, "highPriceVolume": 5}})
    graded, pending = grade_all(cfg, now=RUN_TS + 2 * 3600)
    assert not pending
    assert graded[0].status == "filled"
    summ = calibration_summary(graded)
    assert summ["n"] == 1
    assert summ["real_p_buy"] == 1.0
    assert summ["realized_profit"] == 7.8 * 1000


def test_grade_sell_after_buy_horizon_within_window_fills():
    # Buy touches near the end of the buy window; the sell touch lands after
    # run_ts + horizon but inside buy_touch + horizon → the canonical event
    # grades "filled" (the sell gets a full window after the buy).
    # horizon 1h = 12 buckets. Buy touches at bucket 11 (end of buy window);
    # sell touches at bucket 20 (within buy_touch + 12 buckets, past run_ts+12).
    series = []
    for i in range(24):
        kw = {"low": 105, "high": 108, "low_vol": 1, "high_vol": 1}
        if i == 11:
            kw = {"low": 99, "low_vol": 5}
        elif i == 20:
            kw = {"high": 112, "high_vol": 5}
        series.append(_bucket(i, **kw))
    g = grade_suggestion(_sug(), series, Config())
    assert g.status == "filled"
    assert g.buy_touch_ts == RUN_TS + 11 * BUCKET_SECONDS
    assert g.sell_touch_ts == RUN_TS + 20 * BUCKET_SECONDS


def test_grade_all_pending_until_two_horizons(tmp_path):
    cfg = Config(db_path=str(tmp_path / "m.db"))
    with MarketStore(cfg.db_path) as store:
        store.insert_suggestions(RUN_TS, [_sug()])  # horizon 1h
        for i in range(24):
            store.insert_window(RUN_TS + i * BUCKET_SECONDS, {
                "561": {"avgLowPrice": 99 if i == 2 else 105,
                        "avgHighPrice": 112 if i == 6 else 108,
                        "lowPriceVolume": 5, "highPriceVolume": 5}})
    # At run_ts + 1.5h (past horizon, before 2×horizon) the suggestion is still
    # pending — the sell could still fill in a full window after a late buy.
    graded, pending = grade_all(cfg, now=RUN_TS + int(1.5 * 3600))
    assert len(pending) == 1 and not graded
    # At run_ts + 2h it is gradeable.
    graded, pending = grade_all(cfg, now=RUN_TS + 2 * 3600)
    assert not pending and graded[0].status == "filled"


def test_grade_honors_stored_sell_window():
    # Buy touches at bucket 2; sell touches at bucket 30 (=2.5h). With
    # horizon 1h the sell would be out of a 1h sell window, but a stored
    # sell_window_hours of 4h (48 buckets) covers it → filled.
    series = []
    for i in range(48):
        kw = {"low": 105, "high": 108, "low_vol": 1, "high_vol": 1}
        if i == 2:
            kw = {"low": 99, "low_vol": 5}
        elif i == 30:
            kw = {"high": 112, "high_vol": 5}
        series.append(_bucket(i, **kw))
    # With the stored 4h sell window → filled.
    g = grade_suggestion(_sug(sell_window_hours=4.0), series, Config())
    assert g.status == "filled"
    assert g.sell_touch_ts == RUN_TS + 30 * BUCKET_SECONDS
    # With only a 1h sell window (NULL fallback = horizon) → buy_only (sell out
    # of the 1h window after the bucket-2 buy).
    g2 = grade_suggestion(_sug(), series, Config())
    assert g2.status == "buy_only"


def test_grade_null_sell_window_falls_back_to_horizon():
    # No stored sell_window_hours (NULL) → sell window is horizon_hours (1h).
    series = _full_window(
        lambda i: {"low": 99, "low_vol": 5} if i == 2
        else {"high": 112, "high_vol": 5} if i == 6
        else {"low": 105, "high": 108, "low_vol": 1, "high_vol": 1})
    sug = _sug()
    assert "sell_window_hours" not in sug
    g = grade_suggestion(sug, series, Config())
    assert g.status == "filled"


def test_grade_all_pending_until_horizon_plus_sell_window(tmp_path):
    cfg = Config(db_path=str(tmp_path / "m.db"))
    # horizon 1h, sell window 4h → gradeable at run_ts + 5h.
    sug = _sug(sell_window_hours=4.0)
    with MarketStore(cfg.db_path) as store:
        store.insert_suggestions(RUN_TS, [sug])
        for i in range(60):
            store.insert_window(RUN_TS + i * BUCKET_SECONDS, {
                "561": {"avgLowPrice": 99 if i == 2 else 105,
                        "avgHighPrice": 112 if i == 6 else 108,
                        "lowPriceVolume": 5, "highPriceVolume": 5}})
    # At run_ts + 4h (past horizon, before horizon+sell_window=5h) → pending.
    graded, pending = grade_all(cfg, now=RUN_TS + 4 * 3600)
    assert len(pending) == 1 and not graded
    # At run_ts + 5h → gradeable.
    graded, pending = grade_all(cfg, now=RUN_TS + 5 * 3600)
    assert not pending and graded[0].status == "filled"


def test_calibration_summary_reports_hold():
    # A filled row with a journaled expected_hold_h; realized hold is the
    # buy→sell gap. Grade summary exposes both medians.
    series = _full_window(
        lambda i: {"low": 99, "low_vol": 5} if i == 2
        else {"high": 112, "high_vol": 5} if i == 6
        else {"low": 105, "high": 108, "low_vol": 1, "high_vol": 1})
    from flip.grade import calibration_summary
    g = grade_suggestion(_sug(expected_hold_h=0.5), series, Config())
    summ = calibration_summary([g])
    # Realized hold = (bucket 6 - bucket 2) = 4 buckets = 20 min = 0.333h.
    assert summ["pred_hold_h"] == pytest.approx(0.5)
    assert summ["real_hold_h"] == pytest.approx(4 * BUCKET_SECONDS / 3600.0)


def test_suggestions_round_trip(tmp_path):
    cfg = Config(db_path=str(tmp_path / "m.db"))
    with MarketStore(cfg.db_path) as store:
        store.insert_suggestions(RUN_TS, [_sug(), _sug(item_id=2, name="Air rune")])
        rows = store.load_suggestions()
        assert len(rows) == 2
        assert store.load_suggestions(start_ts=RUN_TS + 1) == []
        assert {r["name"] for r in rows} == {"Nature rune", "Air rune"}
