"""The flip trade-log subsystem: GE offer import, FIFO flip matching, and the
POC web app.

Phase 3 (plans/rewrite.md) moved these three modules here from the top-level
`flip/` package AND rewired their storage: `OfferStore`, `OverrideStore`, and
`create_app` now open `cfg.journal_path` (the irreplaceable operator record,
`data/journal.db`) rather than their old `data/market.db` default. Operator
data (`ge_offers`/`flip_overrides`) is sacred (Rule 6) and must not live in
the re-derivable market cache, which a rebuild could wipe.

Matching (`matching.py`) is behaviorally unchanged -- it is the FIFO template
the suggestion engine's canonical event mirrors; it already resolves tax
through `flip.tax` (Phase 2).
"""
