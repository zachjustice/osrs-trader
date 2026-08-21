"""The single wall-clock seam for the whole package.

Every "what time is it now" read goes through `now()`. Setting `FLIP_NOW` to a
unix timestamp freezes it, which is what makes the black-box conformance suite
(`conformance/`, the cross-language contract for the Go rewrite) able to assert
on `run_id`, 5-minute bucket alignment, staleness gates, and `imported_at` at
all -- none of those are stable against a live clock.

Deliberately NOT a config knob (Rule 4, "no new knobs" -- see the root
CLAUDE.md "Config surface" section): this is a test seam, not an operator
setting, so it lives in the environment where only a harness can reach it.

`evaluate.py` and `grade.py` already thread `now` in as a parameter and must
keep doing so -- they are pure given their inputs, and this module is for the
edges that are not.
"""

from __future__ import annotations

import os
import time


def now() -> float:
    """Current unix time in seconds, or `FLIP_NOW` when that is set.

    A malformed `FLIP_NOW` falls back to the real clock rather than raising:
    the seam must never be the reason a production run dies.
    """
    override = os.environ.get("FLIP_NOW")
    if override:
        try:
            return float(override)
        except ValueError:
            return time.time()
    return time.time()
