package main

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRejectsNonpositiveSoak(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "load")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build load: %v\n%s", err, out)
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"zero", []string{"-soak=0"}},
		{"negative", []string{"-soak=-1s"}},
		{"explicit smoke override", []string{"-smoke", "-soak=0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Without SSH or an accounts file, the target cannot start a run.
			args := append([]string{"-url", "http://127.0.0.1:1"}, tc.args...)
			out, err := exec.Command(bin, args...).CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 {
				t.Fatalf("load %v: want exit status 2, got %v\n%s", tc.args, err, out)
			}
			if !strings.Contains(string(out), "-soak must be positive") {
				t.Errorf("load %v: want a positive soak diagnostic, got %q", tc.args, out)
			}
		})
	}
}
