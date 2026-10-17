package e2e

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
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
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteRawConfig(t, "not_a_real_key: 5\n")
	res := w.Run(t, "", 0, "explain", "Nature rune", "--gold", "50000000", "--slots", "8", "--members", "--f2p-world=false")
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
	t.Parallel()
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
			res := w.Run(t, "", 0, "explain", "Nature rune", "--gold", "50000000", "--slots", "8", "--members", "--f2p-world=false")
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
	t.Parallel()
	w := harness.NewWorkdir(t)
	res := w.Run(t, "", 0, "explain", "Nature rune", "--config", w.Path("does-not-exist.yaml"),
		"--gold", "50000000", "--slots", "8", "--members", "--f2p-world=false")
	if res.ExitCode == 0 {
		t.Fatalf("expected nonzero exit for a missing --config file, got 0\nstdout:%s\nstderr:%s", res.Stdout, res.Stderr)
	}
}

// An empty config file must be accepted with defaults. A working fake wiki
// lets the CLI prove that by completing the command without a retry delay.
func TestConfigEmptyFileDefaults(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteRawConfig(t, "   \n\n")
	res := w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(defaultExplainArgs(t, w, "Nature rune"), "--json")...)
	var got struct {
		Item struct {
			Name string `json:"name"`
		} `json:"item"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		t.Fatal(err)
	}
	if got.Item.Name != "Nature rune" {
		t.Errorf("empty config did not produce an explanation for Nature rune: %s", res.Stdout)
	}
}
