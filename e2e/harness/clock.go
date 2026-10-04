package harness

// MutableClock advances FLIP_NOW for a running compiled server. The clock
// reads its file on each call; renaming a complete value keeps concurrent
// reads from observing a partly written timestamp.

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

type MutableClock struct {
	path string
}

func NewMutableClock(t *testing.T, w *Workdir, now float64) *MutableClock {
	t.Helper()
	c := &MutableClock{path: filepath.Join(w.Dir, "flip-now")}
	c.Set(t, now)
	return c
}

func (c *MutableClock) EnvValue() string { return "@" + c.path }

func (c *MutableClock) Set(t *testing.T, now float64) {
	t.Helper()
	f, err := os.CreateTemp(filepath.Dir(c.path), ".flip-now-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(strconv.FormatFloat(now, 'f', -1, 64)); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.Name(), c.path); err != nil {
		t.Fatal(err)
	}
}
