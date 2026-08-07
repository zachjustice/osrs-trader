"""Shared test fixture builders.

Two families of builders, both duplicated verbatim across several test files
before this file existed (code-review finding 9):

1. Flipping-Utilities-shaped plugin JSON (`plugin_json` + `plugin_offer`):
   the `{"trades": [{"id", "name", "h": {"sO": [...]}}]}` dump that
   `parse_plugin_json` / `import_offers` consume. Used by the offer-import and
   web integration tests.

2. Normalized offer-row dicts (`offer_row`): the `ge_offers`-shaped dict that
   `match_offers` / `build_timeseries` consume directly (post-parse). Used by
   the pure matching/override unit tests.

Per-file convenience wrappers are kept only where a file's defaults genuinely
differ from these.
"""

from __future__ import annotations

import pytest


def plugin_offer(uuid, b, p, cqit, st, t, item_id=None, started=None, tqit=None, s=0):
    """One Flipping-Utilities `sO[]` offer record.

    `b` buy flag, `p` price, `cqit` qty filled, `st` state, `t` completion ms,
    `item_id` optional per-offer id, `started` optional `tradeStartedAt`.
    """
    o = {
        "uuid": uuid,
        "b": b,
        "p": p,
        "cQIT": cqit,
        "tQIT": tqit if tqit is not None else cqit,
        "s": s,
        "st": st,
        "t": t,
    }
    if item_id is not None:
        o["id"] = item_id
    if started is not None:
        o["tradeStartedAt"] = started
    return o


def plugin_json(offers_by_item):
    """Build a FU-shaped dump from `{(item_id, name): [offer, ...]}` or
    `{item_id: [offer, ...]}` (name defaults to `Item <id>`)."""
    trades = []
    for key, offers in offers_by_item.items():
        if isinstance(key, tuple):
            item_id, name = key
        else:
            item_id, name = key, f"Item {key}"
        trades.append({"id": item_id, "name": name, "h": {"sO": offers}})
    return {"trades": trades}


def offer_row(uuid, is_buy, price, qty_filled, state, completed_at_ms,
              item_id=1, item_name="Item", posted_at_ms=None, qty_total=None):
    """A normalized `ge_offers`-shaped offer-row dict (post-parse), as
    `match_offers` / `build_timeseries` consume directly."""
    return {
        "uuid": uuid,
        "item_id": item_id,
        "item_name": item_name,
        "is_buy": is_buy,
        "price": price,
        "qty_filled": qty_filled,
        "qty_total": qty_total if qty_total is not None else qty_filled,
        "slot": 0,
        "state": state,
        "completed_at_ms": completed_at_ms,
        "posted_at_ms": posted_at_ms,
    }


@pytest.fixture
def make_plugin_offer():
    return plugin_offer


@pytest.fixture
def make_plugin_json():
    return plugin_json


@pytest.fixture
def make_offer_row():
    return offer_row
