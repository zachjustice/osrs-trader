package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeNPM puts an npm on PATH that appends each invocation to <dir>/npm.log
// and runs script with $1 set to the subcommand, so a test can watch what the
// launcher asks npm to do in a checkout it controls.
func fakeNPM(t *testing.T, script string) (logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "npm.log")
	body := "#!/bin/sh\necho \"$*\" >> " + logPath + "\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(dir, "npm"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

// freshCheckout is a repository root with web/ but neither node_modules nor
// dist, as a new worktree has.
func freshCheckout(t *testing.T) (root, bin string) {
	t.Helper()
	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(root, "bin", "flip")
}

func TestEnsureWebDistInstallsDependenciesBeforeBuilding(t *testing.T) {
	npmLog := fakeNPM(t, `case "$1" in
ci) mkdir node_modules ;;
run) [ -d node_modules ] || exit 1; mkdir -p dist && touch dist/index.html ;;
esac`)
	root, bin := freshCheckout(t)

	var log bytes.Buffer
	dist, err := ensureWebDist(root, bin, false, &log)
	if err != nil {
		t.Fatalf("ensureWebDist in a fresh checkout: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dist, "index.html")); err != nil {
		t.Errorf("no index.html in %s: %v", dist, err)
	}
	calls, err := os.ReadFile(npmLog)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(calls), "ci\nrun build\n"; got != want {
		t.Errorf("npm calls = %q, want %q", got, want)
	}
	if !strings.Contains(log.String(), "installing") {
		t.Errorf("log = %q, want a line announcing the install", log.String())
	}
}

func TestEnsureWebDistReportsAFailedInstall(t *testing.T) {
	fakeNPM(t, `echo "npm ERR! lockfile out of sync"; exit 1`)
	root, bin := freshCheckout(t)

	_, err := ensureWebDist(root, bin, false, &bytes.Buffer{})
	if err == nil {
		t.Fatal("ensureWebDist succeeded although npm ci failed")
	}
	web := filepath.Join(root, "web")
	for _, want := range []string{web, "npm ERR! lockfile out of sync"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to include %q", err, want)
		}
	}
}
