"""Regenerate internal/store/testdata/parity_market.db + parity_schema.sql
from the Python reference implementation (flip/store.py).

Run from the repo root:

    uv run python internal/store/testdata/gen_fixtures.py

This is the parity-fixture technique from plans/go-migration.md: create the
database with the *Python* code, and let the Go test in
internal/store/parity_test.go assert both that its own schema matches
(normalised .schema dump) and that it reads these exact rows back correctly.
"""

from __future__ import annotations

import os
import sqlite3
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
DB_PATH = os.path.join(HERE, "parity_market.db")
SCHEMA_PATH = os.path.join(HERE, "parity_schema.sql")


def main() -> None:
    # Make flip/ importable when run via `uv run python <path>`.
    repo_root = os.path.abspath(os.path.join(HERE, "..", "..", "..", ".."))
    if repo_root not in sys.path:
        sys.path.insert(0, repo_root)
    from flip.store import MarketStore

    if os.path.exists(DB_PATH):
        os.remove(DB_PATH)

    store = MarketStore(DB_PATH)
    # One item with both sides trading, one with only the sell side (a NULL
    # avg_high_price/high_price_volume=0 row) -- exercises the nullable
    # columns a Go sql.Scan into *int64 must handle.
    store.insert_window(
        1000,
        {
            "2": {
                "avgHighPrice": 100,
                "avgLowPrice": 90,
                "highPriceVolume": 5,
                "lowPriceVolume": 3,
            },
            "3": {"avgHighPrice": None, "avgLowPrice": 80},
        },
    )
    store.insert_window(
        1300,
        {
            "2": {
                "avgHighPrice": 105,
                "avgLowPrice": 95,
                "highPriceVolume": 2,
                "lowPriceVolume": 1,
            }
        },
    )
    store.close()

    # Checkpoint WAL into the main file and drop the -wal/-shm sidecars so
    # only a single, self-contained file gets committed.
    conn = sqlite3.connect(DB_PATH)
    conn.execute("PRAGMA wal_checkpoint(FULL)")
    conn.close()
    for suffix in ("-wal", "-shm"):
        p = DB_PATH + suffix
        if os.path.exists(p):
            os.remove(p)

    schema = subprocess.check_output(["sqlite3", DB_PATH, ".schema"], text=True)
    with open(SCHEMA_PATH, "w") as f:
        f.write(schema)

    print(f"wrote {DB_PATH}")
    print(f"wrote {SCHEMA_PATH}")


if __name__ == "__main__":
    main()
