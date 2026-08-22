package conformance

import (
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/conformance/harness"
)

// Config-loading behavior (internal/config's LoadConfig). No network needed:
// config rejection happens before any HTTP call, so apiBase is left "" and
// FLIP_NOW is irrelevant -- these cases never reach the pipeline.

// TestConfigUnknownKey: an operator key that was never part of the surface
// (internal/config's OperatorKeys) must fail loudly rather than silently
// no-op -- LoadConfig returns an error ("Unknown config keys: [...]"),
// which cmd/flip lets propagate as a nonzero exit with the message on
// stderr. We only assert the message text is present on stderr and the
// process actually failed -- not the exact error formatting, which is an
// implementation detail the Go port is free to phrase differently.
func TestConfigUnknownKey(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteRawConfig(t, "not_a_real_key: 5\n")
	res := w.Run(t, "", 0, "run", "--no-journal")
	if res.ExitCode == 0 {
		t.Fatalf("expected nonzero exit for unknown config key, got 0\nstdout:%s\nstderr:%s", res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "Unknown config keys") {
		t.Errorf("expected stderr to name the unknown-key error; got:\n%s", res.Stderr)
	}
	if !strings.Contains(res.Stderr, "not_a_real_key") {
		t.Errorf("expected stderr to name the offending key %q; got:\n%s", "not_a_real_key", res.Stderr)
	}
}

// TestConfigRemovedKey: a key that existed on main but was relocated to a
// code constant (internal/config's RemovedKeys) must fail with a message
// pointing at WHERE the value went, not just "unknown" -- this is the
// operator-facing contract that stops a stale config.yaml from silently
// dropping intent (root CLAUDE.md Rule 4, "no new knobs"). Cover both a
// deleted-with-no-replacement key (`rho`) and a relocated one
// (`lookback_hours` -> internal/evaluate.LookbackHours) since the message body
// differs between the two.
func TestConfigRemovedKey(t *testing.T) {
	cases := []struct {
		name     string
		yaml     string
		wantText string // substring load_config's error names for this key's fate
	}{
		{"rho_deleted", "rho: 0.5\n", "rho"},
		{"lookback_hours_relocated", "lookback_hours: 12\n", "lookback_hours"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			w.WriteRawConfig(t, tc.yaml)
			res := w.Run(t, "", 0, "run", "--no-journal")
			if res.ExitCode == 0 {
				t.Fatalf("expected nonzero exit for removed config key %q, got 0\nstdout:%s\nstderr:%s",
					tc.wantText, res.Stdout, res.Stderr)
			}
			// The relocation-pointer message: internal/config's error text
			// names both the removed key and "no longer operator knobs".
			if !strings.Contains(res.Stderr, tc.wantText) {
				t.Errorf("expected stderr to name %q; got:\n%s", tc.wantText, res.Stderr)
			}
			if !strings.Contains(res.Stderr, "no longer operator knobs") {
				t.Errorf("expected stderr to carry the Rule-4 relocation pointer; got:\n%s", res.Stderr)
			}
		})
	}
}

// TestConfigMissingFile: an explicit --config pointing at a file that
// doesn't exist must fail (FileNotFoundError propagating from
// Path(path).read_text()), not silently fall back to defaults -- only the
// *implicit* default path (./config.yaml absent) falls back silently (see
// TestConfigEmptyFileDefaults / _config()'s existence check).
func TestConfigMissingFile(t *testing.T) {
	w := harness.NewWorkdir(t)
	res := w.Run(t, "", 0, "run", "--no-journal", "--config", w.Path("does-not-exist.yaml"))
	if res.ExitCode == 0 {
		t.Fatalf("expected nonzero exit for a missing --config file, got 0\nstdout:%s\nstderr:%s", res.Stdout, res.Stderr)
	}
}

// TestConfigEmptyFileDefaults: an empty (or whitespace-only) config.yaml
// parses to `None` under yaml.safe_load, which load_config coerces to `{}`
// -- so an empty file is valid and every Config field keeps its dataclass
// default. We can't run the full pipeline hermetically here without a fake
// wiki, so this only proves the config layer itself doesn't reject the
// file: `flip run` reaches past config loading and starts actually fetching
// (it should NOT fail with a config-load exit before ever touching the
// network). We point FLIP_API_BASE at a nonexistent local port to keep the
// case offline, then assert the failure mode is "network error", not
// "config rejected" -- i.e. no "Unknown config keys" / "removed" text.
//
// This is the suite's only "upstream down" coverage, and it was previously
// under-asserting: it burned ~5s in the API client's real retry/backoff
// (internal/wiki's `get`: 3 attempts, sleeping 1.5s then 3s between them --
// this is unavoidable here, since exercising the real failure path means
// paying flip's own real backoff cost; there is no knob in conformance/ to
// shorten it) but checked only the ABSENCE of two config-rejection strings,
// never the exit code or that a real failure actually happened. A Go port
// that silently swallowed the network error and printed an empty shortlist
// (exit 0) would have passed the old assertions unchanged. Tightened here
// to also require a nonzero exit and non-empty stderr -- proof the run
// reached the network stage and failed loudly there, not that it silently
// did nothing.
func TestConfigEmptyFileDefaults(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteRawConfig(t, "   \n\n")
	res := w.Run(t, "http://127.0.0.1:1", 1787273002, "run", "--no-journal")
	if strings.Contains(res.Stderr, "Unknown config keys") || strings.Contains(res.Stderr, "no longer operator knobs") {
		t.Errorf("empty config.yaml should apply defaults, not be rejected; stderr:\n%s", res.Stderr)
	}
	if res.ExitCode == 0 {
		t.Errorf("an unreachable wiki API must fail the run (nonzero exit), not silently succeed; stdout:\n%s\nstderr:\n%s",
			res.Stdout, res.Stderr)
	}
	if strings.TrimSpace(res.Stderr) == "" {
		t.Error("expected some error output on stderr for an unreachable wiki API, got none")
	}
}

// TestConfigCLIOverrides: --gold/--slots/--members override whatever the
// YAML (or the struct default) says -- resolveConfig's override plumbing
// bypasses the operator-surface check entirely (LoadConfig's Overrides
// parameter), so this must work even though gold/slots/members ARE also
// valid YAML keys. We prove it via `run`'s own dim status line, which
// prints the resolved gold figure ("gold 50.00M" style from common.go's
// fmtGP), against
// a config.yaml that sets a DIFFERENT gold value than the CLI flag -- if
// the flag didn't win, the printed figure would match the YAML instead.
func TestConfigCLIOverrides(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	now := 1787273002.0
	yamlGold := int64(1_000_000)
	w.WriteConfig(t, harness.Config{AvailableGold: &yamlGold})

	// `run --live` with no plugin offer history file at all (no open offers)
	// prints "-> {remaining_gold} / {slots} slots free" using cfg.available_gold
	// verbatim (pipeline.go's liveRemaining: remaining_gold = available_gold -
	// committed_gold, and committed_gold is 0 with nothing open) -- a simpler,
	// unconditional readout than the shortlist table, which only prints a gold
	// figure when the "browse leaderboard" title line renders (and that line
	// is skipped entirely once "No items fit" fires).
	res := w.MustRun(t, fw.BaseURL(), now, "run", "--no-journal", "--live", "--gold", "7000000")
	if !strings.Contains(res.Stdout, "7.00M") {
		t.Errorf("--gold=7000000 should override config.yaml's available_gold:1000000; "+
			"expected the printed gold figure to read 7.00M, got:\n%s", res.Stdout)
	}
	if strings.Contains(res.Stdout, "1.00M") {
		t.Errorf("config.yaml's available_gold should have been overridden by --gold, but its value still appears:\n%s", res.Stdout)
	}
}
