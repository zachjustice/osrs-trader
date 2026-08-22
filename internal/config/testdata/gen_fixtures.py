"""Generates config_surface_parity.json: the exact OPERATOR_KEYS and
REMOVED_KEYS from flip.config, plus the Config dataclass defaults, so the Go
port (internal/config) can be pinned against the real Python module instead
of a hand-copied, driftable transcription.

Run from the repo root:

    uv run python internal/config/testdata/gen_fixtures.py \
        > internal/config/testdata/config_surface_parity.json
"""

from __future__ import annotations

import dataclasses
import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[3]))

from flip.config import OPERATOR_KEYS, REMOVED_KEYS, Config  # noqa: E402

default = Config()
defaults = {
    f.name: getattr(default, f.name)
    for f in dataclasses.fields(default)
    if f.name not in ("blacklist_ids", "holdings")
}

print(json.dumps({
    "operator_keys": sorted(OPERATOR_KEYS),
    "removed_keys": {k: (v if v is not None else "") for k, v in REMOVED_KEYS.items()},
    "defaults": defaults,
}, sort_keys=True))
