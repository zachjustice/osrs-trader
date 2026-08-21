"""Best-effort desktop notification for offers that probably filled while
the RuneLite client wasn't running to see it happen.

Why "probably": OSRS keeps working GE offers while a character is logged
out, but nothing -- not RuneLite, not any unofficial client -- can observe
*your* offer's state while you're logged out. The plugin's `OfferTracker`
persists a row the moment an offer is placed (`flip/tradelog/offers.py`) and
only updates it again on that offer's terminal event; if the client logs
out mid-offer, the row is stuck showing `BUYING`/`SELLING` forever, even
after the offer actually filled server-side.

This module estimates a fill from public data instead: since the offer's
`posted_at_ms`, how much volume has `data/market.db` (the wiki API's public
per-item trade tape, kept fresh by the operator's own `flip collect` cron)
recorded trading at-or-better than the offer's price? That's
`estimators.capturable_volume` -- the same primitive `evaluate.size_qty`
uses to size a live quote, applied here in reverse: not "how much could I
capture going forward" but "how much passed through this price already".
Discounted by the same `QUEUE_SHARE` (the fraction of at-price flow one
participant actually wins), once that clears the offer's outstanding qty
the offer is called probably filled. This is a real estimate over public
market data, not a guess -- but it is still an estimate, not ground truth,
since the wiki API's tape isn't per-account.

Each offer notifies at most once (`OfferStore.already_notified` /
`mark_notified`), regardless of how many scheduler ticks it stays open for.
"""

from __future__ import annotations

import logging
import subprocess

from . import clock
# QUEUE_SHARE is the same knob evaluate.size_qty uses for live sizing --
# reused here, not re-derived, so "probably filled" and "how much of this
# would I actually win" stay on one calibration axis.
from .estimators import QUEUE_SHARE, capturable_volume
from .series import MarketSeries, Side
from .store import MarketStore
from .tradelog.offers import OfferStore

logger = logging.getLogger(__name__)


def probable_fills(offer_store: OfferStore, market_store: MarketStore,
                    now_ts: int | None = None) -> list[dict]:
    """Open offers (`OfferStore.open_offers`) whose discounted capturable
    volume, since `posted_at_ms`, has cleared their outstanding quantity.
    Does not mutate dedup state -- callers decide whether/how to notify."""
    now_ts = int(clock.now()) if now_ts is None else now_ts
    hits = []
    for offer in offer_store.open_offers():
        posted_ms = offer["posted_at_ms"]
        if not posted_ms:
            # Adopted on plugin startup, not observed being placed --
            # no reliable start point to measure capturable volume from.
            continue
        start_ts = posted_ms // 1000
        if start_ts >= now_ts:
            continue
        rows = market_store.load_item_series(offer["item_id"], start_ts=start_ts, end_ts=now_ts)
        if not rows:
            continue
        series = MarketSeries.from_api(rows, bucket_s=300)
        side = Side.BID if offer["is_buy"] else Side.ASK
        prices = series.bid if side is Side.BID else series.ask
        vols = series.bid_vol if side is Side.BID else series.ask_vol
        # NaN buckets never satisfy <= / >= a real level, so they drop out
        # of capturable_volume's boolean mask on their own -- no explicit
        # NaN filtering needed here.
        captured = capturable_volume(prices, vols, level=float(offer["price"]), side=side)
        remaining = offer["qty_total"] - offer["qty_filled"]
        if remaining <= 0:
            continue
        if captured * QUEUE_SHARE >= remaining:
            hits.append(offer)
    return hits


def _applescript_escape(text: str) -> str:
    return text.replace("\\", "\\\\").replace('"', '\\"')


def send_desktop_notification(title: str, message: str) -> None:
    """macOS toast via `osascript`. Best-effort: a missing `osascript` (not
    macOS) or a failed AppleScript call is logged, never raised -- a
    notification failure must not take down the live-shortlist scheduler
    it's piggybacking on."""
    # AppleScript string literals are double-quoted, not single-quoted --
    # Python's `!r` repr would emit single quotes, which is invalid
    # AppleScript syntax (osascript exits 1 on it), not merely unescaped.
    script = (f'display notification "{_applescript_escape(message)}" '
              f'with title "{_applescript_escape(title)}"')
    try:
        subprocess.run(["osascript", "-e", script], check=True, capture_output=True, timeout=5)
    except Exception:
        logger.warning("Desktop notification failed", exc_info=True)


def check_and_notify(offer_store: OfferStore, market_store: MarketStore,
                      now_ts: int | None = None) -> list[dict]:
    """Runs `probable_fills`, skips offers already notified, fires a
    desktop notification for the rest, and marks them notified. Returns the
    offers actually notified this call (for tests/logging)."""
    now_ts = int(clock.now()) if now_ts is None else now_ts
    hits = probable_fills(offer_store, market_store, now_ts)
    uuids = [h["uuid"] for h in hits]
    already = offer_store.already_notified(uuids)
    fresh = [h for h in hits if h["uuid"] not in already]
    for offer in fresh:
        side = "BUY" if offer["is_buy"] else "SELL"
        qty = offer["qty_total"] - offer["qty_filled"]
        send_desktop_notification(
            "Flip Copilot",
            f"{offer['item_name']} {side} probably filled (~{qty} @ {offer['price']})",
        )
        offer_store.mark_notified(offer["uuid"], now_ts)
    return fresh
