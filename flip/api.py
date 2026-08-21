"""OSRS Wiki real-time prices API client with disk caching."""

from __future__ import annotations

import asyncio
import hashlib
import json
import os
import time
from pathlib import Path

import httpx

# FLIP_API_BASE is a test seam: the black-box conformance suite (conformance/,
# the cross-language contract for the Go rewrite) points this at an
# httptest fake wiki so tests run hermetically, without hitting the real
# network. Read once at import time -- fine because tests set the env var
# before the subprocess starts, and nothing in this module needs it to
# change mid-process.
BASE = os.environ.get("FLIP_API_BASE", "https://prices.runescape.wiki/api/v1/osrs")

# TTLs in seconds, per endpoint kind
TTL = {
    "mapping": 3 * 24 * 3600,
    "latest": 60,
    "1h": 5 * 60,
    "timeseries_5m": 5 * 60,
    "timeseries_1h": 30 * 60,
}


class ApiClient:
    def __init__(self, cache_dir: str, user_agent: str, concurrency: int = 5):
        self.cache = Path(cache_dir)
        self.cache.mkdir(parents=True, exist_ok=True)
        self.headers = {"User-Agent": user_agent}
        self.sem = asyncio.Semaphore(concurrency)

    def _cache_path(self, url: str) -> Path:
        return self.cache / (hashlib.sha256(url.encode()).hexdigest()[:24] + ".json")

    def _read_cache(self, url: str, ttl: float):
        p = self._cache_path(url)
        if p.exists() and time.time() - p.stat().st_mtime < ttl:
            try:
                return json.loads(p.read_text())
            except json.JSONDecodeError:
                return None
        return None

    async def _get(self, client: httpx.AsyncClient, url: str, kind: str):
        cached = self._read_cache(url, TTL[kind])
        if cached is not None:
            return cached
        async with self.sem:
            for attempt in range(3):
                try:
                    r = await client.get(url, headers=self.headers, timeout=30)
                    r.raise_for_status()
                    data = r.json()
                    self._cache_path(url).write_text(json.dumps(data))
                    return data
                except (httpx.HTTPError, json.JSONDecodeError):
                    if attempt == 2:
                        raise
                    await asyncio.sleep(1.5 * (attempt + 1))

    async def mapping(self, client) -> list[dict]:
        return await self._get(client, f"{BASE}/mapping", "mapping")

    async def latest(self, client) -> dict:
        data = await self._get(client, f"{BASE}/latest", "latest")
        return data["data"]

    async def one_hour(self, client) -> dict:
        data = await self._get(client, f"{BASE}/1h", "1h")
        return data["data"]

    async def timeseries(self, client, item_id: int, timestep: str) -> list[dict]:
        url = f"{BASE}/timeseries?timestep={timestep}&id={item_id}"
        data = await self._get(client, url, f"timeseries_{timestep}")
        return data["data"]

    async def five_minute(self, client, timestamp: int | None = None) -> dict:
        """Fetch the full-market 5-minute aggregate window.

        Always hits the network — bypasses the disk cache entirely (no read, no
        write) since the collector's local DB (flip/store.py) is the durable
        store, and reusing the on-disk JSON cache here would either serve stale
        current-window data or waste disk on one-shot backfill fetches.

        Empirically verified (2026-07-16, via curl against the live API with
        300-aligned `timestamp` values): `?timestamp=` accepts arbitrarily old
        aligned timestamps and echoes back the exact requested `timestamp` in
        the response. Real per-item data was present at least 5 years back;
        a 10-year-old timestamp returned `data: {}` (predates GE price
        tracking) but still HTTP 200 with the requested timestamp echoed. So
        there is no shallow retention cliff to cap backfill at — the practical
        limit is "don't request timestamps before the API existed" /
        "don't request future timestamps", not a fixed lookback window.
        """
        url = f"{BASE}/5m"
        if timestamp is not None:
            url += f"?timestamp={timestamp}"
        async with self.sem:
            for attempt in range(3):
                try:
                    r = await client.get(url, headers=self.headers, timeout=30)
                    r.raise_for_status()
                    return r.json()
                except (httpx.HTTPError, json.JSONDecodeError):
                    if attempt == 2:
                        raise
                    await asyncio.sleep(1.5 * (attempt + 1))

    async def fetch_all_timeseries(
        self, client, item_ids: list[int], timesteps: tuple[str, ...] = ("5m", "1h")
    ) -> dict[int, dict[str, list[dict]]]:
        """Fetch timeseries for many items concurrently. Items that error are dropped."""

        async def one(item_id: int):
            try:
                series = await asyncio.gather(
                    *(self.timeseries(client, item_id, ts) for ts in timesteps)
                )
                return item_id, dict(zip(timesteps, series))
            except httpx.HTTPError:
                return item_id, None

        results = await asyncio.gather(*(one(i) for i in item_ids))
        return {i: s for i, s in results if s is not None}
