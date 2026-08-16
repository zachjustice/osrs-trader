#!/usr/bin/env python3
"""Single-item research card for the flip CLI (read-only).

Turns a recent window of collected 5m data into a decision card: robust margin,
volume, consistency, prefilter pass-rate, and the buy-limit-aware sustainable
gp/hr per slot. Median statistics, so one spike cannot skew the card. Thresholds
mirror flip/evaluate.py and flip/tax.py.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import sqlite3
import statistics as st
import sys
from collections import defaultdict
from pathlib import Path

TAX_RATE, TAX_CAP = 0.02, 5_000_000
MIN_HOURLY_VOLUME, MIN_HOURLY_EDGE_GP, MIN_NET_MARGIN = 5, 25_000, 0.02
PARTICIPATION = 0.10
MAP_URL = "https://prices.runescape.wiki/api/v1/osrs/mapping"


def tax(sell: float) -> int:
    return 0 if sell < 50 else min(int(sell * TAX_RATE), TAX_CAP)


def med(xs) -> float:
    return st.median(xs) if xs else 0.0


def load_mapping(path: str | None, cache_dir: str) -> list[dict]:
    if path:
        return json.load(open(path))
    h = hashlib.sha256(MAP_URL.encode()).hexdigest()[:24]
    p = Path(cache_dir) / f"{h}.json"
    if p.exists():
        return json.load(open(p))
    sys.exit(f"mapping not cached at {p}. Pass --mapping PATH, or run `uv run flip run` once.")


def passes_prefilter(hi, lo, vol) -> bool:
    if not hi or not lo or lo <= 0 or vol < MIN_HOURLY_VOLUME:
        return False
    edge = hi - lo - hi * TAX_RATE
    return vol * edge >= MIN_HOURLY_EDGE_GP and edge / lo >= MIN_NET_MARGIN


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("item", help="item name or id")
    ap.add_argument("--db", default="data/market.db")
    ap.add_argument("--journal", default="data/journal.db")
    ap.add_argument("--mapping", default=None)
    ap.add_argument("--cache-dir", default=".cache")
    ap.add_argument("--days", type=float, default=7)
    a = ap.parse_args()

    mapping = load_mapping(a.mapping, a.cache_dir)
    by_id = {m["id"]: m for m in mapping}
    by_name = {m["name"].lower(): m for m in mapping}
    m = by_id.get(int(a.item)) if a.item.isdigit() else by_name.get(a.item.lower())
    if not m:
        sys.exit(f"item not found: {a.item!r}")
    iid, limit = m["id"], (m.get("limit") or 0)

    mkt = sqlite3.connect(a.db)
    last = mkt.execute("SELECT MAX(ts) FROM five_minute").fetchone()[0]
    if last is None:
        sys.exit("market.db has no data — run `uv run flip collect` first.")
    start = last - int(a.days * 86400)
    obs = mkt.execute(
        "SELECT ts,avg_high_price,avg_low_price,high_price_volume,low_price_volume "
        "FROM five_minute WHERE ts>=? AND item_id=?", (start, iid)).fetchall()
    both = [(ts, hi, lo, (hv or 0) + (lv or 0)) for ts, hi, lo, hv, lv in obs if hi and lo and lo > 0]
    if not both:
        sys.exit(f"no two-sided data for {m['name']} in the last {a.days:g}d")

    nets = [hi - lo - tax(hi) for _, hi, lo, _ in both]
    net = med(nets)
    lo_med = med([lo for _, _, lo, _ in both])
    vol_hr = med([v for *_, v in both]) * 12
    pct = net / lo_med if lo_med else 0.0
    pos = sum(1 for x in nets if x > 0) / len(nets)
    byday = defaultdict(list)
    for ts, hi, lo, _ in both:
        byday[ts // 86400].append(hi - lo - tax(hi))
    days_pos = sum(1 for d in byday if med(byday[d]) > 0)
    hours = defaultdict(list)
    for ts, hi, lo, v in both:
        hours[ts // 3600].append((hi, lo, v))
    pr = [1 if passes_prefilter(med([c[0] for c in cs]), med([c[1] for c in cs]),
                                sum(c[2] for c in cs)) else 0 for cs in hours.values()]
    pass_rate = sum(pr) / len(pr) if pr else 0.0
    vol_cap = PARTICIPATION * vol_hr * 4
    cap = min(limit, vol_cap) if limit > 0 else vol_cap
    binds = "buy limit" if (limit > 0 and limit <= vol_cap) else "volume"
    recs = {r[0] for r in sqlite3.connect(a.journal).execute("SELECT DISTINCT item_id FROM suggestions")}

    print(f"== {m['name']} (id {iid}) ==  last {a.days:g}d, {len(both)} two-sided 5m windows")
    print(f"  buy limit          {limit or 'unknown'}")
    print(f"  median buy price   {lo_med:,.0f}")
    print(f"  net/unit (a/tax)   {net:,.0f}  ({pct*100:.1f}% margin)")
    print(f"  volume             {vol_hr:,.0f}/hr")
    print(f"  consistency        spread +ve {pos*100:.0f}% of windows; {days_pos}/{len(byday)} days +ve")
    print(f"  prefilter pass     {pass_rate*100:.0f}% of hours")
    print(f"  units per 4h cycle {cap:,.0f}  (binds on: {binds})")
    print(f"  sustainable gp/hr  {cap*net/4:,.0f} per slot")
    print(f"  ever recommended   {'yes' if iid in recs else 'no'}")
    print(f'\nNext: uv run flip explain "{m["name"]}" -c config.yaml   (per-check audit + chosen q)')


if __name__ == "__main__":
    main()
