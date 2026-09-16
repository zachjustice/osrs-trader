package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	tlweb "github.com/zachjustice/osrs-trader/internal/tradelog/web"
)

// runWebIn executes `flip web` with args, from dir as the working directory,
// and returns the error it reported.
//
// The working directory is what makes "created nothing" observable. A
// command that got as far as resolving config or opening a journal would
// resolve ./config.yaml and ./data/journal.db against it, so anything this
// one touched would land in dir -- which the caller can then inspect.
func runWebIn(t *testing.T, dir string, args ...string) error {
	t.Helper()
	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })

	cmd := newWebCmd()
	cmd.SetArgs(args)
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	return cmd.Execute()
}

// TestWebRefusesBeforeDoingAnything is the structural half of the startup
// refusal: not just that `flip web` fails, but that it fails before it has
// done anything at all.
//
// The assertion is the empty directory. Opening a journal, importing the
// plugin's Offer History File, or starting the scheduler all leave evidence
// on disk (journal.db at minimum), so a refusal that had been moved even one
// step later -- after config resolution, after the owner lookup that used to
// live here -- would show up as a file. This is the same guarantee the e2e
// suite checks against a real, populated journal; here it is checked where a
// reordering would be introduced.
func TestWebRefusesBeforeDoingAnything(t *testing.T) {
	dir := t.TempDir()
	err := runWebIn(t, dir)
	if !errors.Is(err, tlweb.ErrAuthenticationRequired) {
		t.Fatalf("`flip web` error = %v, want the authentication refusal", err)
	}

	var created []string
	walkErr := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != dir {
			created = append(created, path)
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk %s: %v", dir, walkErr)
	}
	if len(created) != 0 {
		t.Errorf("a refused `flip web` created %v; the refusal must come before any journal, "+
			"import, or scheduler work", created)
	}
}

// TestWebTakesNoOwnerSelector pins the absence of the `--user` flag this
// command used to carry. An argv naming an account must not be the
// difference between refusing and serving, so the command accepts the
// argument shape without letting it mean anything -- and still refuses.
//
// Rejecting it as an unknown flag instead would swap the guidance an
// operator needs for a parse error, and would leave the flag's absence
// resting on cobra's error text rather than on this command's own behavior.
func TestWebTakesNoOwnerSelector(t *testing.T) {
	for _, args := range [][]string{
		{"--user", "00000000-0000-4000-8000-000000000001"},
		{"--user=00000000-0000-4000-8000-000000000001"},
		{"--port", "8123"},
	} {
		if err := runWebIn(t, t.TempDir(), args...); !errors.Is(err, tlweb.ErrAuthenticationRequired) {
			t.Errorf("`flip web %v` error = %v, want the authentication refusal", args, err)
		}
	}
	if flag := newWebCmd().Flags().Lookup("user"); flag != nil {
		t.Error("`flip web` still declares a --user flag; there is no owner to select without authentication")
	}
}
