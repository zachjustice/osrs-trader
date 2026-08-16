"""Phase 2 config slimming: load_config enforces the slim operator surface.

- Unknown keys rejected.
- Every known-REMOVED key rejected with a message naming plans/rewrite.md.
- A stale config.yaml carrying `rho:` fails loudly.
- The operator surface still loads/round-trips.
"""

from __future__ import annotations

import textwrap

import pytest

from flip.config import OPERATOR_KEYS, REMOVED_KEYS, Config, load_config


def _write(tmp_path, body: str) -> str:
    p = tmp_path / "config.yaml"
    p.write_text(textwrap.dedent(body))
    return str(p)


class TestOperatorSurface:
    def test_operator_yaml_loads(self, tmp_path):
        path = _write(tmp_path, """
            available_gold: 8_500_000
            n_slots: 8
            members: true
            horizon_hours: 4
            sell_window_hours: 36
            min_profit_per_slot: 5_000
            shortlist_size: 20
            blacklist_ids: []
            holdings: []
            user_agent: "test/1.0"
            db_path: data/market.db
            journal_path: data/journal.db
        """)
        cfg = load_config(path)
        assert cfg.available_gold == 8_500_000
        assert cfg.sell_window_hours == 36
        assert cfg.journal_path == "data/journal.db"

    def test_holdings_parsed(self, tmp_path):
        path = _write(tmp_path, """
            holdings:
              - {id: 561, qty: 5000, avg_cost: 132}
        """)
        cfg = load_config(path)
        assert len(cfg.holdings) == 1
        assert cfg.holdings[0].id == 561 and cfg.holdings[0].qty == 5000

    def test_operator_keys_is_the_plan_surface(self):
        assert OPERATOR_KEYS == frozenset({
            "available_gold", "n_slots", "members", "horizon_hours",
            "sell_window_hours", "min_profit_per_slot", "min_net_margin",
            "shortlist_size", "blacklist_ids", "holdings", "user_agent",
            "db_path", "journal_path",
        })

    def test_min_net_margin_loads_and_defaults(self, tmp_path):
        # Operator key: the after-tax take-home floor (edge_gp / buy price).
        # Present -> loaded; absent -> default 0.01 (Change 5, 2026-08-15: a
        # per-unit drift buffer, not a throughput floor -- MIN_HOURLY_EDGE_GP
        # already floors gp/hr throughput).
        path = _write(tmp_path, "min_net_margin: 0.005\n")
        assert load_config(path).min_net_margin == 0.005
        assert Config().min_net_margin == 0.01


class TestUnknownKeyRejection:
    def test_unknown_key_rejected(self, tmp_path):
        path = _write(tmp_path, "totally_made_up_key: 1\n")
        with pytest.raises(ValueError, match="Unknown config keys"):
            load_config(path)


class TestRemovedKeyRejection:
    def test_stale_rho_names_the_plan(self, tmp_path):
        path = _write(tmp_path, "rho: 0.6\n")
        with pytest.raises(ValueError) as exc:
            load_config(path)
        msg = str(exc.value)
        assert "rho" in msg
        assert "plans/rewrite.md" in msg

    @pytest.mark.parametrize("key", sorted(REMOVED_KEYS))
    def test_every_removed_key_rejected(self, tmp_path, key):
        # Give a syntactically-valid scalar; the value is irrelevant.
        path = _write(tmp_path, f"{key}: 1\n")
        with pytest.raises(ValueError) as exc:
            load_config(path)
        msg = str(exc.value)
        assert key in msg
        assert "plans/rewrite.md" in msg

    def test_stale_min_edge_points_to_new_key(self, tmp_path):
        # min_edge stays rejected, but the message now migrates the operator to
        # the replacement operator key rather than a (deleted) code constant.
        path = _write(tmp_path, "min_edge: 0.02\n")
        with pytest.raises(ValueError) as exc:
            load_config(path)
        msg = str(exc.value)
        assert "min_edge" in msg
        assert "min_net_margin" in msg
        assert "plans/rewrite.md" in msg

    def test_removed_keys_include_the_named_ones(self):
        # The plan explicitly names these as removed from the operator surface.
        for k in ("rho", "recency_half_life_hours", "ou_sparse_min_mids",
                  "min_window_rows", "max_position_frac", "cash_reserve_frac"):
            assert k in REMOVED_KEYS

    def test_tax_keys_removed_from_config(self):
        # #1: tax is owned by flip.tax, not Config -- the fields are gone, and
        # the keys still fail loudly if they appear in a YAML.
        cfg = Config()
        for k in ("tax_rate", "tax_cap_per_item", "tax_min_price",
                  "tax_exempt_item_ids"):
            assert not hasattr(cfg, k)
            assert k in REMOVED_KEYS

    def test_removed_and_operator_are_disjoint(self):
        assert not (set(REMOVED_KEYS) & OPERATOR_KEYS)

    def test_removed_before_unknown(self, tmp_path):
        # A removed key present alongside a genuinely-unknown key reports the
        # removed one with the plan pointer (the more actionable error).
        path = _write(tmp_path, "rho: 0.6\nmade_up: 1\n")
        with pytest.raises(ValueError, match="plans/rewrite.md"):
            load_config(path)


class TestOverridesBypassSurface:
    def test_keyword_overrides_not_treated_as_operator_yaml(self):
        # CLI plumbing passes overrides directly; they are code, not YAML, so
        # they aren't subject to the operator-surface rejection.
        cfg = load_config(None, available_gold=1_234)
        assert cfg.available_gold == 1_234

    def test_none_overrides_ignored(self):
        cfg = load_config(None, available_gold=None)
        assert cfg.available_gold == Config().available_gold
