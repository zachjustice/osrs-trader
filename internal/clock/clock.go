// Package clock is the single wall-clock seam for the whole Go port.
//
// Every "what time is it now" read is meant to go through Now(). Setting
// FLIP_NOW to a unix timestamp freezes it, which is what lets the black-box
// e2e suite (e2e/, the cross-language contract this port is
// graded against) assert on run_id, 5-minute bucket alignment, staleness
// gates, and imported_at at all -- none of those are stable against a live
// clock.
//
// FLIP_NOW is deliberately NOT a config key (root CLAUDE.md, "Config
// surface", Rule 4 "no new knobs"): it is a test seam, not an operator
// setting, so it lives in the environment where only a harness can reach it.
//
// Packages that need a clock for pure computation (evaluate, grade, ...)
// should still take "now" as an explicit parameter rather than calling
// Now() internally -- that keeps them testable without the environment.
// Now() exists for the edges that are not pure: the CLI entry points and
// anything that stamps wall-clock time as a side effect.
package clock

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Now returns the current unix time in seconds, or the value of FLIP_NOW
// when that environment variable is set to a non-empty, parseable float.
// FLIP_NOW=@/absolute/path reads that file on every call, so a black-box
// test can advance a running server's clock without restarting its scheduler.
//
// A malformed FLIP_NOW (set but not parseable as a float) falls back to the
// real clock rather than failing: the seam must never be the reason a
// production run dies. An empty FLIP_NOW is treated the same as unset.
func Now() float64 {
	override := os.Getenv("FLIP_NOW")
	if override != "" {
		if strings.HasPrefix(override, "@") {
			value, err := os.ReadFile(strings.TrimPrefix(override, "@"))
			if err != nil {
				return realNow()
			}
			override = strings.TrimSpace(string(value))
		}
		if v, err := strconv.ParseFloat(override, 64); err == nil {
			return v
		}
		return realNow()
	}
	return realNow()
}

func realNow() float64 {
	return float64(time.Now().UnixNano()) / 1e9
}
