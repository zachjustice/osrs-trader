#!/usr/bin/env python3
"""Regenerate this package's parity fixtures from the *Python* offers.py.

Run from the repo root:

    uv run python internal/tradelog/offers/testdata/gen_fixtures.py

For each scenario below, this script builds a fresh journal.db in a temp
dir, runs flip.tradelog.offers.import_offers over one or more plugin JSON
fixtures (reusing the exact files conformance/testdata/plugin/*.json also
uses, so the Python white-box suite, the Go conformance suite, and this
package's parity test all exercise the identical wire bytes), and dumps the
resulting ge_offers rows (plus the import_offers() summary, and
flip_overrides rows where relevant) as JSON into testdata/<scenario>.json.

Each fixture's "rows" is ge_offers ordered by uuid (not the store's own
COALESCE(...) DESC read order) so the Go test can compare deterministically
without reimplementing that ordering.
"""
from __future__ import annotations

import json
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[4]
sys.path.insert(0, str(ROOT))

from flip.tradelog.offers import (  # noqa: E402
    OfferStore,
    OverrideStore,
    import_offers,
)

PLUGIN_DIR = ROOT / "conformance" / "testdata" / "plugin"
OUT_DIR = Path(__file__).resolve().parent


def dump_offers(store: OfferStore) -> list[dict]:
    rows = store.all_offers()
    return sorted(rows, key=lambda r: r["uuid"])


def dump_overrides(ostore: OverrideStore) -> dict:
    return ostore.all_overrides()


def write_fixture(name: str, payload: dict) -> None:
    out_path = OUT_DIR / f"{name}.json"
    out_path.write_text(json.dumps(payload, indent=2, sort_keys=True) + "\n")
    print(f"wrote {out_path}")


def scenario_clean_import() -> None:
    """A clean import of the happy-path fixture: every offer state
    represented (BOUGHT/SOLD via happy.json, BUYING/SELLING via
    in_flight.json, CANCELLED_BUY/CANCELLED_SELL via partial_fill.json),
    plus malformed.json's mix of a missing-uuid row (dropped), a
    non-numeric price row (dropped), a good row, and an empty sO[] trade."""
    with tempfile.TemporaryDirectory() as tmp:
        db_path = str(Path(tmp) / "journal.db")
        with OfferStore(db_path) as store:
            result = import_offers(
                store,
                live_path=str(PLUGIN_DIR / "happy.json"),
                backup_path=str(PLUGIN_DIR / "malformed.json"),
                imported_at=1787273000,
            )
            # Also fold in_flight.json and partial_fill.json via a second
            # explicit import call (import_offers only takes one live +
            # one backup path at a time), same imported_at for determinism.
            result2 = import_offers(
                store,
                live_path=str(PLUGIN_DIR / "in_flight.json"),
                backup_path=str(PLUGIN_DIR / "partial_fill.json"),
                imported_at=1787273000,
            )
            rows = dump_offers(store)
        write_fixture(
            "clean_import",
            {
                "result_happy_malformed": result,
                "result_in_flight_partial": result2,
                "rows": rows,
            },
        )


def scenario_idempotent_reimport() -> None:
    """Importing the same live+backup files twice must not duplicate rows
    or change the row count -- only imported_at (and any changed fields)
    move."""
    with tempfile.TemporaryDirectory() as tmp:
        db_path = str(Path(tmp) / "journal.db")
        with OfferStore(db_path) as store:
            import_offers(
                store,
                live_path=str(PLUGIN_DIR / "happy.json"),
                backup_path=None,
                imported_at=1000,
            )
            first_rows = dump_offers(store)
            result_second = import_offers(
                store,
                live_path=str(PLUGIN_DIR / "happy.json"),
                backup_path=None,
                imported_at=2000,
            )
            second_rows = dump_offers(store)
        write_fixture(
            "idempotent_reimport",
            {
                "row_count_first": len(first_rows),
                "row_count_second": len(second_rows),
                "result_second": result_second,
                "rows": second_rows,
            },
        )


def scenario_missing_files() -> None:
    """Neither live nor backup file exists -- must be a silent no-op, not
    an error, with imported_at always present."""
    with tempfile.TemporaryDirectory() as tmp:
        db_path = str(Path(tmp) / "journal.db")
        with OfferStore(db_path) as store:
            result = import_offers(
                store,
                live_path=str(Path(tmp) / "no-such-live.json"),
                backup_path=str(Path(tmp) / "no-such-backup.json"),
                imported_at=1234,
            )
            rows = dump_offers(store)
        write_fixture("missing_files", {"result": result, "rows": rows})


def scenario_backup_then_live_wins() -> None:
    """backup imported first, live wins on a conflicting uuid; a uuid
    present in both files is double-counted in offers_processed."""
    with tempfile.TemporaryDirectory() as tmp:
        tmp_path = Path(tmp)
        backup = {
            "trades": [
                {
                    "id": 100,
                    "name": "Dup item",
                    "h": {
                        "sO": [
                            {
                                "uuid": "dup1",
                                "id": 100,
                                "b": True,
                                "p": 1,
                                "t": 10,
                                "cQIT": 1,
                                "tQIT": 1,
                                "s": 0,
                                "st": "BOUGHT",
                                "tradeStartedAt": 5,
                            },
                            {
                                "uuid": "backup-only",
                                "id": 100,
                                "b": True,
                                "p": 2,
                                "t": 50,
                                "cQIT": 1,
                                "tQIT": 1,
                                "s": 0,
                                "st": "BOUGHT",
                            },
                        ]
                    },
                }
            ]
        }
        live = {
            "trades": [
                {
                    "id": 100,
                    "name": "Dup item",
                    "h": {
                        "sO": [
                            {
                                "uuid": "dup1",
                                "id": 100,
                                "b": True,
                                "p": 10,
                                "t": 10,
                                "cQIT": 1,
                                "tQIT": 1,
                                "s": 0,
                                "st": "BOUGHT",
                                "tradeStartedAt": 5,
                            },
                            {
                                "uuid": "live-only",
                                "id": 100,
                                "b": False,
                                "p": 20,
                                "t": 60,
                                "cQIT": 1,
                                "tQIT": 1,
                                "s": 1,
                                "st": "SOLD",
                            },
                        ]
                    },
                }
            ]
        }
        (tmp_path / "trades.json").write_text(json.dumps(live))
        (tmp_path / "trades.backup.json").write_text(json.dumps(backup))

        db_path = str(tmp_path / "journal.db")
        with OfferStore(db_path) as store:
            result = import_offers(
                store,
                live_path=str(tmp_path / "trades.json"),
                backup_path=str(tmp_path / "trades.backup.json"),
                imported_at=999,
            )
            rows = dump_offers(store)
        write_fixture("backup_then_live_wins", {"result": result, "rows": rows})


def scenario_malformed_truncated() -> None:
    """malformed.json alone: a no-uuid row and a non-numeric-price row are
    dropped; a well-formed row and an empty-sO[] trade are handled."""
    with tempfile.TemporaryDirectory() as tmp:
        db_path = str(Path(tmp) / "journal.db")
        with OfferStore(db_path) as store:
            result = import_offers(
                store,
                live_path=str(PLUGIN_DIR / "malformed.json"),
                backup_path=None,
                imported_at=42,
            )
            rows = dump_offers(store)
        write_fixture("malformed_truncated", {"result": result, "rows": rows})

    # Also cover a genuinely truncated (invalid JSON) file, to prove
    # OfferImportError is raised rather than a crash -- captured as an
    # error message shape, not a row dump (import_offers propagates the
    # exception; there is nothing to import).
    with tempfile.TemporaryDirectory() as tmp:
        tmp_path = Path(tmp)
        truncated_path = tmp_path / "trades.json"
        truncated_path.write_text('{"trades": [{"id": 1, "name": "X", "h": {"sO": [')
        db_path = str(tmp_path / "journal.db")
        from flip.tradelog.offers import OfferImportError

        with OfferStore(db_path) as store:
            try:
                import_offers(
                    store,
                    live_path=str(truncated_path),
                    backup_path=None,
                    imported_at=1,
                )
                raised = False
            except OfferImportError:
                raised = True
        write_fixture("truncated_json_raises", {"raised": raised})


def scenario_override_survives_reimport() -> None:
    """An override set on an offer's uuid must survive a re-import of that
    same offer (OfferStore.upsert_offers never touches flip_overrides)."""
    with tempfile.TemporaryDirectory() as tmp:
        db_path = str(Path(tmp) / "journal.db")
        with OfferStore(db_path) as store, OverrideStore(db_path) as ostore:
            import_offers(
                store,
                live_path=str(PLUGIN_DIR / "happy.json"),
                backup_path=None,
                imported_at=1,
            )
            ostore.set_override("happy-554-buy-1", "not_flip", updated_at=100)
            before_overrides = dump_overrides(ostore)

            # Re-import the same file -- the override must be untouched.
            import_offers(
                store,
                live_path=str(PLUGIN_DIR / "happy.json"),
                backup_path=None,
                imported_at=2,
            )
            after_overrides = dump_overrides(ostore)
            rows = dump_offers(store)
        write_fixture(
            "override_survives_reimport",
            {
                "before_overrides": before_overrides,
                "after_overrides": after_overrides,
                "rows": rows,
            },
        )


def scenario_override_set_clear_invalid() -> None:
    """set/clear/invalid-value behavior for OverrideStore.set_override."""
    with tempfile.TemporaryDirectory() as tmp:
        db_path = str(Path(tmp) / "journal.db")
        with OfferStore(db_path) as store, OverrideStore(db_path) as ostore:
            import_offers(
                store,
                live_path=str(PLUGIN_DIR / "happy.json"),
                backup_path=None,
                imported_at=1,
            )
            ostore.set_override("happy-554-buy-1", "not_flip", updated_at=10)
            ostore.set_override("happy-561-buy-1", "force_flip", updated_at=20)
            mid = dump_overrides(ostore)
            not_flip_uuids = sorted(ostore.not_flip_uuids())

            ostore.set_override("happy-554-buy-1", None, updated_at=30)
            after_clear = dump_overrides(ostore)

            invalid_raised = False
            try:
                ostore.set_override("happy-561-buy-1", "bogus", updated_at=40)
            except ValueError:
                invalid_raised = True
        write_fixture(
            "override_set_clear_invalid",
            {
                "mid": mid,
                "not_flip_uuids": not_flip_uuids,
                "after_clear": after_clear,
                "invalid_raised": invalid_raised,
            },
        )


def main() -> None:
    scenario_clean_import()
    scenario_idempotent_reimport()
    scenario_missing_files()
    scenario_backup_then_live_wins()
    scenario_malformed_truncated()
    scenario_override_survives_reimport()
    scenario_override_set_clear_invalid()


if __name__ == "__main__":
    main()
