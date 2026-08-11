"""Journal DB (`journal.db`) schema + the one-time market.db migration.

Covers plans/rewrite.md Phase 3:
  - foreign_keys enforced (orphan suggestion rejected).
  - user_version downgrade guard fails loudly.
  - runs insert is ON CONFLICT DO NOTHING (re-run in same second reuses row).
  - migration on a COPY of the baseline snapshot: 48 -> 48 suggestions, 9
    runs with the right semantics, ge_offers/flip_overrides empty; every
    non-renamed column byte-equal (Rule 6, run_ts == run_id); the
    column-pattern assertion passes on real data AND raises on a doctored
    mismatch; idempotency.
"""

from __future__ import annotations

import shutil
import sqlite3
from pathlib import Path

import pytest

from flip.journal import (
    HISTORICAL_RUNS,
    Journal,
    MigrationError,
    SchemaVersionError,
    migrate_journal,
)

SNAPSHOT = Path("data/snapshots/rewrite-baseline.db")

# The suggestion columns that must survive the migration byte-equal (Rule 6):
# every column except the run_ts -> run_id rename.
_PRESERVED = (
    "item_id", "name", "buy_price", "sell_price", "qty", "net_unit",
    "e_profit", "p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb", "ess_buy",
    "ess_sell", "q", "horizon_hours", "sell_window_hours", "expected_hold_h",
)


def _sug(item_id=1, **over):
    row = {
        "item_id": item_id, "name": "x", "buy_price": 100, "sell_price": 110,
        "qty": 5, "net_unit": 8.0, "e_profit": 40.0, "p_buy": 0.9, "p_sell": 0.8,
        "q": 0.2, "horizon_hours": 4.0,
    }
    row.update(over)
    return row


class TestSchemaAndConnect:
    def test_foreign_keys_enforced_orphan_rejected(self, tmp_path):
        jp = str(tmp_path / "j.db")
        with Journal(jp) as j:
            # No runs row 999 exists; the FK must reject this suggestion.
            with pytest.raises(sqlite3.IntegrityError):
                j.insert_suggestions(999, [_sug()])

    def test_insert_run_then_suggestion_ok(self, tmp_path):
        jp = str(tmp_path / "j.db")
        with Journal(jp) as j:
            j.insert_run(100, "sha", 5, {"a": 1})
            j.insert_suggestions(100, [_sug(item_id=7)])
            rows = j.load_suggestions()
            assert len(rows) == 1
            assert rows[0]["run_id"] == 100
            assert rows[0]["item_id"] == 7

    def test_insert_run_on_conflict_do_nothing(self, tmp_path):
        jp = str(tmp_path / "j.db")
        with Journal(jp) as j:
            j.insert_run(100, "sha_a", 5, {"first": True})
            # A re-run in the same second: same run_id, different payload.
            j.insert_run(100, "sha_b", 4, {"second": True})
            run = j.get_run(100)
            # The first row is preserved (DO NOTHING), not overwritten.
            assert run["git_sha"] == "sha_a"
            assert run["semantics"] == 5
            assert run["config"] == {"first": True}
            assert len(j.all_runs()) == 1

    def test_record_run_is_atomic(self, tmp_path):
        jp = str(tmp_path / "j.db")
        # A suggestions failure mid-record must roll back the run row too.
        with Journal(jp) as j:
            with pytest.raises(Exception):
                # a row missing NOT NULL columns fails after the run row inserts
                j.record_run(1000, "sha", 5, {}, [{"item_id": 7}])
            assert j.all_runs() == []
            assert j.load_suggestions() == []
        # A valid record_run commits both and survives a reopen (record_run is
        # the transaction boundary now that the inserts do not self-commit).
        with Journal(jp) as j:
            j.record_run(1000, "sha", 5, {}, [_sug(item_id=7)])
        with Journal(jp) as j:
            assert len(j.all_runs()) == 1
            assert len(j.load_suggestions()) == 1

    def test_user_version_set(self, tmp_path):
        jp = str(tmp_path / "j.db")
        with Journal(jp) as j:
            from flip.journal import SCHEMA_VERSION
            v = j.conn.execute("PRAGMA user_version").fetchone()[0]
            assert v == SCHEMA_VERSION

    def test_user_version_downgrade_guard(self, tmp_path):
        jp = str(tmp_path / "j.db")
        with Journal(jp) as j:
            j.conn.execute("PRAGMA user_version = 999")
            j.conn.commit()
        # Re-opening a DB written by a "newer" schema must fail loudly.
        with pytest.raises(SchemaVersionError):
            Journal(jp)

    def test_no_secondary_indexes(self, tmp_path):
        jp = str(tmp_path / "j.db")
        with Journal(jp) as j:
            idx = j.conn.execute(
                "SELECT name FROM sqlite_master WHERE type='index' "
                "AND name NOT LIKE 'sqlite_autoindex%'"
            ).fetchall()
            assert idx == []


def _copy_snapshot(tmp_path) -> str:
    if not SNAPSHOT.exists():
        pytest.skip(f"frozen snapshot absent: {SNAPSHOT}")
    dst = tmp_path / "source.db"
    shutil.copy(SNAPSHOT, dst)
    return str(dst)


class TestMigration:
    def test_reconciliation_counts(self, tmp_path):
        src = _copy_snapshot(tmp_path)
        jp = str(tmp_path / "journal.db")
        recon = migrate_journal(src, jp)
        assert recon["suggestions_in"] == 48
        assert recon["suggestions_out"] == 48
        assert recon["runs_created"] == 9
        assert recon["offers_moved"] == 0
        assert recon["overrides_moved"] == 0
        assert recon["source_had_offers"] is False
        assert recon["source_had_overrides"] is False

    def test_runs_semantics_distribution(self, tmp_path):
        src = _copy_snapshot(tmp_path)
        jp = str(tmp_path / "journal.db")
        migrate_journal(src, jp)
        conn = sqlite3.connect(jp)
        dist = dict(conn.execute(
            "SELECT semantics, COUNT(*) FROM runs GROUP BY semantics"
        ).fetchall())
        # 7 semantics-1 runs, 1 semantics-3, 1 semantics-4.
        assert dist == {1: 7, 3: 1, 4: 1}
        # Sentinels for historical runs.
        shas = {r[0] for r in conn.execute("SELECT DISTINCT git_sha FROM runs")}
        assert shas == {"(pre-migration)"}
        cfgs = {r[0] for r in conn.execute("SELECT DISTINCT config_json FROM runs")}
        assert cfgs == {"{}"}
        conn.close()

    def test_offers_and_overrides_empty(self, tmp_path):
        src = _copy_snapshot(tmp_path)
        jp = str(tmp_path / "journal.db")
        migrate_journal(src, jp)
        conn = sqlite3.connect(jp)
        assert conn.execute("SELECT COUNT(*) FROM ge_offers").fetchone()[0] == 0
        assert conn.execute("SELECT COUNT(*) FROM flip_overrides").fetchone()[0] == 0
        conn.close()

    def test_suggestions_byte_equal_rule6(self, tmp_path):
        """Every migrated suggestion row: run_id == source run_ts, and every
        other column byte-equal to the source (Rule 6)."""
        src = _copy_snapshot(tmp_path)
        jp = str(tmp_path / "journal.db")
        migrate_journal(src, jp)

        src_conn = sqlite3.connect(src)
        src_cols = [c[0] for c in src_conn.execute("SELECT * FROM suggestions").description]
        src_rows = {
            (d["run_ts"], d["item_id"]): d
            for d in (dict(zip(src_cols, r))
                      for r in src_conn.execute("SELECT * FROM suggestions").fetchall())
        }
        src_conn.close()

        j_conn = sqlite3.connect(jp)
        j_cols = [c[0] for c in j_conn.execute("SELECT * FROM suggestions").description]
        j_rows = {
            (d["run_id"], d["item_id"]): d
            for d in (dict(zip(j_cols, r))
                      for r in j_conn.execute("SELECT * FROM suggestions").fetchall())
        }
        j_conn.close()

        assert set(src_rows) == set(j_rows)
        for key, src_row in src_rows.items():
            dst_row = j_rows[key]
            # The rename preserves the value.
            assert dst_row["run_id"] == src_row["run_ts"]
            for col in _PRESERVED:
                assert dst_row[col] == src_row[col], f"{key} column {col} changed"

    def test_column_pattern_assertion_passes_on_real_data(self, tmp_path):
        # The real snapshot must satisfy the column-evidence rule; migration
        # completing without a MigrationError proves the assertion passed.
        src = _copy_snapshot(tmp_path)
        jp = str(tmp_path / "journal.db")
        migrate_journal(src, jp)  # would raise if the pattern didn't match

    def test_doctored_mismatch_raises_and_writes_nothing(self, tmp_path):
        # Doctor a semantics-1 run to look like it has LCB columns: the column
        # evidence would say 3, the hardcoded table says 1 -> mismatch.
        src = _copy_snapshot(tmp_path)
        conn = sqlite3.connect(src)
        conn.execute("UPDATE suggestions SET p_buy_lcb = 0.5 WHERE run_ts = 1786060617")
        conn.commit()
        conn.close()
        jp = str(tmp_path / "journal.db")
        with pytest.raises(MigrationError):
            migrate_journal(src, jp)
        # Nothing written: the assertion fires before any journal write.
        assert not Path(jp).exists()

    def test_doctored_missing_run_raises(self, tmp_path):
        src = _copy_snapshot(tmp_path)
        conn = sqlite3.connect(src)
        conn.execute("DELETE FROM suggestions WHERE run_ts = 1786198042")
        conn.commit()
        conn.close()
        jp = str(tmp_path / "journal.db")
        with pytest.raises(MigrationError):
            migrate_journal(src, jp)

    def test_idempotent(self, tmp_path):
        src = _copy_snapshot(tmp_path)
        jp = str(tmp_path / "journal.db")
        r1 = migrate_journal(src, jp)
        r2 = migrate_journal(src, jp)
        assert r1 == r2
        conn = sqlite3.connect(jp)
        assert conn.execute("SELECT COUNT(*) FROM suggestions").fetchone()[0] == 48
        assert conn.execute("SELECT COUNT(*) FROM runs").fetchone()[0] == 9
        conn.close()

    def test_hardcoded_table_totals(self):
        # Guard the hardcoded table itself against accidental edits.
        assert len(HISTORICAL_RUNS) == 9
        assert sum(1 for v in HISTORICAL_RUNS.values() if v == 1) == 7
        assert sum(1 for v in HISTORICAL_RUNS.values() if v == 3) == 1
        assert sum(1 for v in HISTORICAL_RUNS.values() if v == 4) == 1

    def test_migrated_ledgers_move_when_present(self, tmp_path):
        # Seed the source with a ge_offers row + a flip_overrides row and
        # confirm the migration moves them (upsert -> idempotent).
        src = _copy_snapshot(tmp_path)
        conn = sqlite3.connect(src)
        conn.executescript(
            """CREATE TABLE ge_offers (
                   uuid TEXT PRIMARY KEY, item_id INTEGER NOT NULL,
                   item_name TEXT NOT NULL, is_buy INTEGER NOT NULL,
                   price INTEGER NOT NULL, qty_filled INTEGER NOT NULL,
                   qty_total INTEGER NOT NULL, slot INTEGER, state TEXT NOT NULL,
                   completed_at_ms INTEGER, posted_at_ms INTEGER,
                   imported_at INTEGER NOT NULL) WITHOUT ROWID;
               CREATE TABLE flip_overrides (
                   uuid TEXT PRIMARY KEY,
                   override TEXT NOT NULL CHECK (override IN ('not_flip','force_flip')),
                   updated_at INTEGER NOT NULL) WITHOUT ROWID;""")
        conn.execute(
            "INSERT INTO ge_offers VALUES ('u1',1,'Item',1,100,1,1,0,'BOUGHT',10,5,99)")
        conn.execute("INSERT INTO flip_overrides VALUES ('u1','not_flip',99)")
        conn.commit()
        conn.close()

        jp = str(tmp_path / "journal.db")
        recon = migrate_journal(src, jp)
        assert recon["offers_moved"] == 1
        assert recon["overrides_moved"] == 1
        assert recon["source_had_offers"] is True
        assert recon["source_had_overrides"] is True

        # Idempotent: second run keeps a single copy.
        migrate_journal(src, jp)
        conn = sqlite3.connect(jp)
        assert conn.execute("SELECT COUNT(*) FROM ge_offers").fetchone()[0] == 1
        assert conn.execute("SELECT COUNT(*) FROM flip_overrides").fetchone()[0] == 1
        conn.close()
