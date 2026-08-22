"""Regenerate internal/journal/testdata/parity_journal.db + parity_schema.sql
from the Python reference implementation (flip/journal.py).

Run from the repo root:

    uv run python internal/journal/testdata/gen_fixtures.py

Parity-fixture technique from plans/go-migration.md: build the database with
the *Python* code, and let the Go test in internal/journal/parity_test.go
assert both that its own schema matches (normalised .schema dump) and that
it reads these exact rows back correctly.
"""

from __future__ import annotations

import os
import sqlite3
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
DB_PATH = os.path.join(HERE, "parity_journal.db")
SCHEMA_PATH = os.path.join(HERE, "parity_schema.sql")


def main() -> None:
    repo_root = os.path.abspath(os.path.join(HERE, "..", "..", "..", ".."))
    if repo_root not in sys.path:
        sys.path.insert(0, repo_root)
    from flip.journal import Journal

    if os.path.exists(DB_PATH):
        os.remove(DB_PATH)

    journal = Journal(DB_PATH)
    journal.record_run(
        1000,
        "deadbeef",
        6,
        {"b": 1, "a": 2},
        [
            {
                "item_id": 5,
                "name": "Nature rune",
                "buy_price": 100,
                "sell_price": 110,
                "qty": 50,
                "net_unit": 8.5,
                "e_profit": 425.0,
                "p_buy": 0.9,
                "p_sell": 0.85,
                "p_buy_lcb": 0.8,
                "p_sell_lcb": 0.75,
                "ess_buy": 10.0,
                "ess_sell": 9.0,
                "q": 0.1,
                "horizon_hours": 4.0,
                "sell_window_hours": 36.0,
                "expected_hold_h": 12.0,
            },
            {
                # A second row with the nullable estimate columns left at
                # their Python default (None) -- exercises Go's *float64
                # scan path for a genuinely NULL column, not just an
                # unlikely-to-be-zero value.
                "item_id": 6,
                "name": "Cannonball",
                "buy_price": 10,
                "sell_price": 12,
                "qty": 500,
                "net_unit": 1.2,
                "e_profit": 600.0,
                "p_buy": 0.7,
                "p_sell": 0.6,
                "q": 0.2,
                "horizon_hours": 4.0,
            },
        ],
    )
    journal.close()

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
