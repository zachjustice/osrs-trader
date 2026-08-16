#!/usr/bin/env python3
"""Retrospective strategic-miss finder for the flip CLI (read-only).

Ranks consistent, liquid, profitable items that the algorithm never recommended,
and attributes each to the prefilter gate that drops it. Uses median statistics so
a single price spike cannot create a miss. Thresholds mirror flip/evaluate.py and
flip/tax.py — keep them in sync if those constants change.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import sqlite3
import statistics as st
import sys
from collections import Counter, defaultdict
from pathlib import Path

TAX_RATE, TAX_CAP = 0.02, 5_000_000
MIN_HOURLY_VOLUME, MIN_HOURLY_EDGE_GP, MIN_NET_MARGIN = 5, 25_000, 0.01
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
    ap.add_argument("--db", default="data/market.db")
    ap.add_argument("--journal", default="data/journal.db")
    ap.add_argument("--mapping", default=None)
    ap.add_argument("--cache-dir", default=".cache")
    ap.add_argument("--days", type=float, default=7)
    ap.add_argument("--top", type=int, default=30)
    a = ap.parse_args()

    meta = {m["id"]: m for m in load_mapping(a.mapping, a.cache_dir)}
    mkt = sqlite3.connect(a.db)
    last = mkt.execute("SELECT MAX(ts) FROM five_minute").fetchone()[0]
    if last is None:
        sys.exit("market.db has no data — run `uv run flip collect` first.")
    start = last - int(a.days * 86400)
    n_ts = mkt.execute("SELECT COUNT(DISTINCT ts) FROM five_minute WHERE ts>=?", (start,)).fetchone()[0]
    rows = mkt.execute(
        "SELECT ts,item_id,avg_high_price,avg_low_price,high_price_volume,low_price_volume "
        "FROM five_minute WHERE ts>=?", (start,)).fetchall()
    recs = {r[0] for r in sqlite3.connect(a.journal).execute("SELECT DISTINCT item_id FROM suggestions")}

    per = defaultdict(list)
    for ts, iid, hi, lo, hv, lv in rows:
        per[iid].append((ts, hi, lo, (hv or 0) + (lv or 0)))

    res = []
    for iid, obs in per.items():
        m = meta.get(iid)
        if not m:
            continue
        both = [(ts, hi, lo, v) for ts, hi, lo, v in obs if hi and lo and lo > 0]
        if len(both) < 48:  # need ~4h of two-sided data over the window
            continue
        nets = [hi - lo - tax(hi) for _, hi, lo, _ in both]
        net = med(nets)
        vol_hr = med([v for *_, v in both]) * 12
        pcts = [(hi - lo - tax(hi)) / lo for _, hi, lo, _ in both]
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
        limit = m.get("limit") or 0
        cap = min(limit, PARTICIPATION * vol_hr * 4) if limit > 0 else PARTICIPATION * vol_hr * 4
        res.append(dict(name=m.get("name", "?"), limit=limit, net=net, vol_hr=vol_hr,
                        pct=med(pcts), pos=pos, days_pos=days_pos, ndays=len(byday),
                        pass_rate=pass_rate, gp_hr=cap * net / 4, reco=iid in recs))

    min_days = max(2, int(a.days) - 1)

    def consistent(r) -> bool:
        return (r["pos"] >= 0.80 and r["vol_hr"] >= 8 and r["net"] > 0
                and r["ndays"] >= min_days and r["days_pos"] == r["ndays"]
                and r["pass_rate"] >= 0.5)

    def gate(r) -> str:
        if r["limit"] <= 0:
            return "no buy limit (hard drop)"
        if r["vol_hr"] < MIN_HOURLY_VOLUME:
            return "vol < 5/hr"
        if r["vol_hr"] * r["net"] < MIN_HOURLY_EDGE_GP:
            return "edge-flow < 25k"
        if r["pct"] < MIN_NET_MARGIN:
            return "margin < 1%"
        return "passes prefilter (lost to min_profit / 200-cap / 1h-noise)"

    miss = sorted((r for r in res if consistent(r) and not r["reco"]), key=lambda r: -r["gp_hr"])
    print(f"window: last {a.days:g}d ({n_ts} 5m windows)  items analyzed: {len(res)}  "
          f"consistent misses: {len(miss)}\n")
    print(f"{'item':30s}{'lim':>7}{'net':>8}{'mgn%':>6}{'vol/h':>8}{'pass%':>6}{'gp/hr':>9}  why not recommended")
    for r in miss[:a.top]:
        print(f"{r['name'][:29]:30s}{r['limit']:>7}{r['net']:>8.0f}{r['pct']*100:>5.1f}%"
              f"{r['vol_hr']:>8.0f}{r['pass_rate']*100:>5.0f}%{r['gp_hr']:>9.0f}  {gate(r)}")
    print("\nattribution (all consistent misses):")
    for k, v in Counter(gate(r) for r in miss).most_common():
        print(f"  {v:3d}  {k}")


if __name__ == "__main__":
    main()
