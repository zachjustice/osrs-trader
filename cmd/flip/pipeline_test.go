package main

// cmd/flip is otherwise covered black-box by conformance/, which execs the
// built binary. importGate is the exception worth a unit test: its whole
// job is to SKIP work, so every way it can go wrong is a silent
// non-observation -- a gate that never fires costs only speed, but a gate
// that fires forever means `flip web` stops importing the plugin's offer
// history at all, and nothing downstream reports an error.

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/tradelog/offers"
)

func touch(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestImportGate(t *testing.T) {
	t.Run("nil gate always imports", func(t *testing.T) {
		var g *importGate
		if !g.changed("/nonexistent") || !g.changed("/nonexistent") {
			t.Error("a nil gate must never suppress an import")
		}
	})

	t.Run("first call always imports, unchanged files then skip", func(t *testing.T) {
		dir := t.TempDir()
		live := filepath.Join(dir, "trades.json")
		touch(t, live, `{"trades":[]}`)

		g := &importGate{}
		if !g.changed(live, "") {
			t.Fatal("first call must import: the gate has seen nothing yet")
		}
		if g.changed(live, "") {
			t.Error("second call on an untouched file must skip")
		}
	})

	t.Run("a rewrite reopens the gate", func(t *testing.T) {
		dir := t.TempDir()
		live := filepath.Join(dir, "trades.json")
		touch(t, live, `{"trades":[]}`)

		g := &importGate{}
		g.changed(live, "")

		// Same size, different mtime -- the plugin's compaction can
		// legitimately produce a same-length file, so size alone is not
		// enough to notice it.
		newer := time.Now().Add(2 * time.Second)
		if err := os.Chtimes(live, newer, newer); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
		if !g.changed(live, "") {
			t.Error("a rewritten file must reopen the gate")
		}
	})

	t.Run("either path changing reopens the gate", func(t *testing.T) {
		dir := t.TempDir()
		live := filepath.Join(dir, "trades.json")
		backup := filepath.Join(dir, "trades.backup.json")
		touch(t, live, `{"trades":[]}`)
		touch(t, backup, `{"trades":[]}`)

		g := &importGate{}
		g.changed(live, backup)
		touch(t, backup, `{"trades":[{"id":1,"name":"x","h":{"sO":[]}}]}`)
		if !g.changed(live, backup) {
			t.Error("a change to the backup file alone must reopen the gate")
		}
	})

	t.Run("a file appearing later reopens the gate", func(t *testing.T) {
		// The fresh-install case: no trades.json at startup. The gate must
		// not latch "missing" as a stable stamp and skip forever once the
		// plugin finally writes one.
		dir := t.TempDir()
		live := filepath.Join(dir, "trades.json")

		g := &importGate{}
		if !g.changed(live, "") {
			t.Fatal("first call must import")
		}
		if g.changed(live, "") {
			t.Fatal("a still-missing file must not reopen the gate")
		}
		touch(t, live, `{"trades":[]}`)
		if !g.changed(live, "") {
			t.Error("a file that appears after the first call must reopen the gate")
		}
	})

	t.Run("tilde paths resolve the same way ImportOffers resolves them", func(t *testing.T) {
		// A gate that stats the unexpanded "~/..." string sees "missing"
		// on every call, latches after the first, and silently stops
		// importing the operator's real offer history -- the default
		// DefaultLivePath is exactly this shape.
		home, err := os.UserHomeDir()
		if err != nil {
			t.Skipf("no home directory: %v", err)
		}
		real := filepath.Join(home, ".flip-import-gate-test.json")
		touch(t, real, `{"trades":[]}`)
		t.Cleanup(func() { os.Remove(real) })

		tilde := "~/.flip-import-gate-test.json"
		if offers.ExpandUser(tilde) != real {
			t.Fatalf("ExpandUser(%q) = %q, want %q", tilde, offers.ExpandUser(tilde), real)
		}

		g := &importGate{}
		g.changed(tilde, "")
		newer := time.Now().Add(2 * time.Second)
		if err := os.Chtimes(real, newer, newer); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
		if !g.changed(tilde, "") {
			t.Error("the gate did not resolve a tilde path, so it can never see the file change")
		}
	})
}
