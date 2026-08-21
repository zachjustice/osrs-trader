"""Tests for the probable-fill desktop-notification checker (flip/notify.py)."""

from __future__ import annotations

from flip.notify import check_and_notify, probable_fills
from flip.store import MarketStore
from flip.tradelog.offers import OfferStore, flatten_offer_record

from conftest import plugin_offer as _offer

ITEM_ID = 30076
ITEM_NAME = "Hueycoatl hide body"
BUCKET_S = 300
START = 1_800_000_000 - (1_800_000_000 % BUCKET_S)


def _open_offer(store: OfferStore, uuid: str, *, is_buy: bool, price: int, qty_total: int,
                 posted_at_ms: int) -> None:
    row = flatten_offer_record(
        ITEM_ID, ITEM_NAME,
        _offer(uuid, is_buy, price, 0, "BUYING" if is_buy else "SELLING", None,
               item_id=ITEM_ID, started=posted_at_ms, tqit=qty_total),
    )
    store.upsert_offers([row], imported_at=posted_at_ms)


def _seed_market(store: MarketStore, ts: int, *, low_price: int, low_vol: int) -> None:
    store.insert_window(ts, {
        str(ITEM_ID): {
            "avgHighPrice": low_price + 5, "avgLowPrice": low_price,
            "highPriceVolume": low_vol, "lowPriceVolume": low_vol,
        }
    })


def test_open_buy_offer_flagged_once_capturable_volume_clears_qty(tmp_path):
    journal_path = str(tmp_path / "journal.db")
    market_path = str(tmp_path / "market.db")
    posted_at_ms = START * 1000

    with OfferStore(journal_path) as offer_store:
        _open_offer(offer_store, "b1", is_buy=True, price=100, qty_total=1000,
                    posted_at_ms=posted_at_ms)

    with MarketStore(market_path) as market_store:
        # Plenty of volume traded at-or-below the offer's price since it was
        # posted -- comfortably enough for QUEUE_SHARE's discount to still
        # clear qty_total=1000.
        _seed_market(market_store, START, low_price=95, low_vol=20000)

    now_ts = START + BUCKET_S * 2
    with OfferStore(journal_path) as offer_store, MarketStore(market_path) as market_store:
        hits = probable_fills(offer_store, market_store, now_ts)
        assert {h["uuid"] for h in hits} == {"b1"}


def test_thin_volume_does_not_flag(tmp_path):
    journal_path = str(tmp_path / "journal.db")
    market_path = str(tmp_path / "market.db")
    posted_at_ms = START * 1000

    with OfferStore(journal_path) as offer_store:
        _open_offer(offer_store, "b2", is_buy=True, price=100, qty_total=1000,
                    posted_at_ms=posted_at_ms)

    with MarketStore(market_path) as market_store:
        _seed_market(market_store, START, low_price=95, low_vol=10)

    now_ts = START + BUCKET_S * 2
    with OfferStore(journal_path) as offer_store, MarketStore(market_path) as market_store:
        hits = probable_fills(offer_store, market_store, now_ts)
        assert hits == []


def test_sell_offer_only_counts_ask_side_volume(tmp_path):
    journal_path = str(tmp_path / "journal.db")
    market_path = str(tmp_path / "market.db")
    posted_at_ms = START * 1000

    with OfferStore(journal_path) as offer_store:
        _open_offer(offer_store, "s1", is_buy=False, price=200, qty_total=500,
                    posted_at_ms=posted_at_ms)

    with MarketStore(market_path) as market_store:
        # High side (instabuy/ask) trades at-or-above 200 with heavy volume;
        # low side is irrelevant to a sell offer.
        market_store.insert_window(START, {
            str(ITEM_ID): {
                "avgHighPrice": 205, "avgLowPrice": 150,
                "highPriceVolume": 20000, "lowPriceVolume": 1,
            }
        })

    now_ts = START + BUCKET_S * 2
    with OfferStore(journal_path) as offer_store, MarketStore(market_path) as market_store:
        hits = probable_fills(offer_store, market_store, now_ts)
        assert {h["uuid"] for h in hits} == {"s1"}


def test_check_and_notify_fires_once_and_dedupes(tmp_path, monkeypatch):
    journal_path = str(tmp_path / "journal.db")
    market_path = str(tmp_path / "market.db")
    posted_at_ms = START * 1000

    with OfferStore(journal_path) as offer_store:
        _open_offer(offer_store, "b3", is_buy=True, price=100, qty_total=1000,
                    posted_at_ms=posted_at_ms)
    with MarketStore(market_path) as market_store:
        _seed_market(market_store, START, low_price=95, low_vol=20000)

    sent = []
    monkeypatch.setattr("flip.notify.send_desktop_notification",
                         lambda title, message: sent.append((title, message)))

    now_ts = START + BUCKET_S * 2
    with OfferStore(journal_path) as offer_store, MarketStore(market_path) as market_store:
        fired = check_and_notify(offer_store, market_store, now_ts)
        assert [f["uuid"] for f in fired] == ["b3"]
        assert len(sent) == 1

        # A second tick with the row still open must not re-notify.
        fired_again = check_and_notify(offer_store, market_store, now_ts)
        assert fired_again == []
        assert len(sent) == 1


def test_completed_offer_is_not_open(tmp_path):
    """A terminal-state row (the normal case: RuneLite saw the fill) must
    never surface here -- open_offers() only returns BUYING/SELLING rows."""
    journal_path = str(tmp_path / "journal.db")
    market_path = str(tmp_path / "market.db")
    posted_at_ms = START * 1000

    row = flatten_offer_record(
        ITEM_ID, ITEM_NAME,
        _offer("b4", True, 100, 1000, "BOUGHT", posted_at_ms + 1000,
               item_id=ITEM_ID, started=posted_at_ms, tqit=1000),
    )
    with OfferStore(journal_path) as offer_store:
        offer_store.upsert_offers([row], imported_at=posted_at_ms)

    with MarketStore(market_path) as market_store:
        _seed_market(market_store, START, low_price=95, low_vol=20000)

    now_ts = START + BUCKET_S * 2
    with OfferStore(journal_path) as offer_store, MarketStore(market_path) as market_store:
        assert probable_fills(offer_store, market_store, now_ts) == []
