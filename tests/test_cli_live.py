from __future__ import annotations

import json
import time

from flip.cli import _live_remaining
from flip.config import Config

from conftest import plugin_json


def _write_plugin_json(path, offers_by_item):
    path.write_text(json.dumps(plugin_json(offers_by_item)))


def _offer(uuid, b, p, cqit, tqit, st, s=1, t=1_700_000_000_000, started=1_699_999_000_000):
    return {
        "uuid": uuid, "b": b, "p": p, "cQIT": cqit, "tQIT": tqit,
        "s": s, "st": st, "t": t, "tradeStartedAt": started,
    }


class TestLiveRemaining:
    """`_live_remaining` resolves real gold/slots left from GE offers still
    open (BUYING/SELLING) in the plugin's offer history -- the input to
    `run --live` / `allocate_live`."""

    def test_no_offers_returns_full_config_budget(self, tmp_path):
        live = tmp_path / "trades.json"
        _write_plugin_json(live, {})
        cfg = Config(available_gold=10_000_000, n_slots=8,
                     journal_path=str(tmp_path / "journal.db"))
        gold, slots, summary = _live_remaining(cfg, live_path=str(live), backup_path=None)
        assert (gold, slots) == (10_000_000, 8)
        assert summary["open_offers"] == 0
        assert summary["committed_gold"] == 0

    def test_open_buy_offer_reserves_full_qty_total_not_qty_filled(self, tmp_path):
        # A buy offer 40% filled at 1,000gp x 100 qty still reserves the FULL
        # 100k -- the GE takes the whole order's gold up front, not just the
        # filled portion.
        live = tmp_path / "trades.json"
        _write_plugin_json(live, {
            554: [_offer("u1", b=True, p=1_000, cqit=40, tqit=100, st="BUYING")],
        })
        cfg = Config(available_gold=1_000_000, n_slots=8,
                     journal_path=str(tmp_path / "journal.db"))
        gold, slots, summary = _live_remaining(cfg, live_path=str(live), backup_path=None)
        assert gold == 1_000_000 - 100_000
        assert slots == 7
        assert summary["open_offers"] == 1
        assert summary["committed_gold"] == 100_000

    def test_open_sell_offer_ties_up_slot_not_gold(self, tmp_path):
        live = tmp_path / "trades.json"
        _write_plugin_json(live, {
            554: [_offer("u1", b=False, p=1_000, cqit=0, tqit=100, st="SELLING")],
        })
        cfg = Config(available_gold=1_000_000, n_slots=8,
                     journal_path=str(tmp_path / "journal.db"))
        gold, slots, summary = _live_remaining(cfg, live_path=str(live), backup_path=None)
        assert gold == 1_000_000  # no gold committed by a sell offer
        assert slots == 7

    def test_terminal_offers_do_not_count_as_open(self, tmp_path):
        live = tmp_path / "trades.json"
        _write_plugin_json(live, {
            554: [_offer("u1", b=True, p=1_000, cqit=100, tqit=100, st="BOUGHT")],
            995: [_offer("u2", b=False, p=200, cqit=50, tqit=50, st="SOLD")],
        })
        cfg = Config(available_gold=1_000_000, n_slots=8,
                     journal_path=str(tmp_path / "journal.db"))
        gold, slots, summary = _live_remaining(cfg, live_path=str(live), backup_path=None)
        assert (gold, slots) == (1_000_000, 8)
        assert summary["open_offers"] == 0

    def test_stale_history_in_a_slot_does_not_count_as_open(self, tmp_path):
        # Real-world shape: the plugin missed writing a terminal state for an
        # older offer in slot 1 (crash / manual collect outside the tracked
        # flow), leaving it stuck at BUYING forever, while a LATER offer in
        # that same physical slot did complete. Only one offer can ever
        # occupy a slot at a time, so the slot's true current state is its
        # most recent record (BOUGHT, i.e. empty/closed) -- the stale BUYING
        # row must not also count as an open commitment.
        live = tmp_path / "trades.json"
        _write_plugin_json(live, {
            554: [
                _offer("stale", b=True, p=1_000, cqit=0, tqit=100, st="BUYING",
                       s=1, t=None, started=1_000),
                _offer("later", b=True, p=2_000, cqit=50, tqit=50, st="BOUGHT",
                       s=1, t=2_000, started=1_500),
            ],
        })
        cfg = Config(available_gold=1_000_000, n_slots=8,
                     journal_path=str(tmp_path / "journal.db"))
        gold, slots, summary = _live_remaining(cfg, live_path=str(live), backup_path=None)
        assert (gold, slots) == (1_000_000, 8)
        assert summary["open_offers"] == 0

    def test_gold_and_slots_floor_at_zero_not_negative(self, tmp_path):
        # Over-committed vs the configured budget/slots (e.g. gold was
        # lowered after offers were already placed) must clamp, not go
        # negative.
        live = tmp_path / "trades.json"
        _write_plugin_json(live, {
            554: [_offer("u1", b=True, p=1_000, cqit=0, tqit=100, st="BUYING")],
        })
        cfg = Config(available_gold=50_000, n_slots=0,
                     journal_path=str(tmp_path / "journal.db"))
        gold, slots, _summary = _live_remaining(cfg, live_path=str(live), backup_path=None)
        assert gold == 0
        assert slots == 0

    def test_recent_buys_includes_offer_within_buy_limit_window(self, tmp_path):
        live = tmp_path / "trades.json"
        now_ms = int(time.time() * 1000)
        _write_plugin_json(live, {
            554: [_offer("u1", b=True, p=5, cqit=1200, tqit=1200, st="BOUGHT", t=now_ms)],
        })
        cfg = Config(available_gold=1_000_000, n_slots=8,
                     journal_path=str(tmp_path / "journal.db"))
        _gold, _slots, summary = _live_remaining(cfg, live_path=str(live), backup_path=None)
        assert summary["recent_buys"] == {554: 1200}

    def test_recent_buys_excludes_offers_outside_the_window(self, tmp_path):
        # Default `t`/`started` (far in the past) falls well outside the
        # rolling buy-limit window relative to real "now".
        live = tmp_path / "trades.json"
        _write_plugin_json(live, {
            554: [_offer("u1", b=True, p=5, cqit=1200, tqit=1200, st="BOUGHT")],
        })
        cfg = Config(available_gold=1_000_000, n_slots=8,
                     journal_path=str(tmp_path / "journal.db"))
        _gold, _slots, summary = _live_remaining(cfg, live_path=str(live), backup_path=None)
        assert summary["recent_buys"] == {}
