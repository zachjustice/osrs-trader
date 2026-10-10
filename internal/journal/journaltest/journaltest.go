// Package journaltest lays down fresh, empty journal files for tests.
//
// Opening a journal that does not exist yet runs the whole current schema's
// DDL through SQLite's parser, which costs about 3ms normally and about 60ms
// under the race detector. Tests that merely need an empty journal at a path
// pay that once per test; across the web and journal suites it was close to
// half of their race-mode CPU. Fresh pays it once per test binary and copies
// the resulting file.
//
// The copy is the file Open itself produced, so it is byte-for-byte what a
// test would have gotten from opening an empty path with default options.
// Tests about creating, upgrading or refusing a journal keep calling Open on
// a path of their own; they are the coverage of that path.
package journaltest

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

var (
	templateOnce sync.Once
	templateData []byte
	templateMode os.FileMode
	templateErr  error
)

// Fresh returns the path of a new journal file in tb.TempDir() holding an
// empty current-schema journal, ready to be opened by the code under test.
//
// create must initialize a journal at the path it is given with default
// options and close it, so no -wal or -shm file is left behind; in practice
// it is journal.Open followed by Close. It runs once per process, so every
// caller in one test binary must pass an equivalent create.
func Fresh(tb testing.TB, create func(path string) error) string {
	tb.Helper()
	templateOnce.Do(func() { templateData, templateMode, templateErr = build(create) })
	if templateErr != nil {
		tb.Fatalf("journaltest: build template journal: %v", templateErr)
	}
	path := filepath.Join(tb.TempDir(), "journal.db")
	if err := os.WriteFile(path, templateData, templateMode); err != nil {
		tb.Fatalf("journaltest: write journal: %v", err)
	}
	return path
}

func build(create func(path string) error) ([]byte, os.FileMode, error) {
	dir, err := os.MkdirTemp("", "journaltest-")
	if err != nil {
		return nil, 0, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "journal.db")
	if err := create(path); err != nil {
		return nil, 0, err
	}
	for _, side := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + side); err == nil {
			return nil, 0, &os.PathError{Op: "template left a sidecar file", Path: path + side, Err: os.ErrExist}
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, err
	}
	data, err := os.ReadFile(path)
	return data, info.Mode().Perm(), err
}
