package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestParseCredentialsTakesTheOldestTestAccounts: a rerun of create-test
// prints every active Test Account, oldest first, so a run asking for fewer
// signs in as the first ones and one asking for more is refused.
func TestParseCredentialsTakesTheOldestTestAccounts(t *testing.T) {
	raw := []byte(`{"accounts":[
		{"user_id":"a","email":"flip-test-aaaaaa@example.com","password":"pa"},
		{"user_id":"b","email":"flip-test-bbbbbb@example.com","password":"pb"},
		{"user_id":"c","email":"flip-test-cccccc@example.com","password":"pc"}]}`)
	got, err := parseCredentials(raw, 2)
	if err != nil || len(got) != 2 || got[0].UserID != "a" || got[1].UserID != "b" || got[1].Password != "pb" {
		t.Fatalf("parseCredentials(2) = %+v, %v, want a and b", got, err)
	}
	if _, err := parseCredentials(raw, 4); err == nil || !strings.Contains(err.Error(), "--count 4") {
		t.Errorf("parseCredentials(4) = %v, want a refusal naming --count 4", err)
	}
}

// TestRemoteBackupNeedsThePublishedSummary: a unit invocation that logged no
// backup summary did not back up, whatever systemctl reported.
func TestRemoteBackupNeedsThePublishedSummary(t *testing.T) {
	const summary = "journal backup journal-20261026T120000Z.db.age: 1048576 bytes, schema version 36, 0 deletion receipt(s)"
	answering := func(log string) *remote {
		return &remote{run: func(string) (string, error) { return log, nil }}
	}
	if line, err := answering("Starting flip-backup.service...\n" + summary + "\nFinished flip-backup.service.\n").backup(); err != nil || line != summary {
		t.Errorf("backup = %q, %v, want the summary", line, err)
	}
	if line, err := answering("Starting flip-backup.service...\nFinished flip-backup.service.\n").backup(); err == nil {
		t.Errorf("backup with no summary = %q, want an error", line)
	}
}

// TestRemoteMemoryReadsBothUnits: each sample reads flip web's and the
// scorer's main processes and sums them, keeping each one's part.
func TestRemoteMemoryReadsBothUnits(t *testing.T) {
	var script string
	r := &remote{run: func(s string) (string, error) {
		script = s
		return "== flip-web\nName:\tflip\nVmRSS:\t  200000 kB\nVmSwap:\t    1000 kB\n" +
			"== flip-scorer\nName:\tflip\nVmRSS:\t  300000 kB\nVmSwap:\t    2000 kB\n", nil
	}}
	got, err := r.memory()
	want := rssSample{KiB: 500_000, SwapKiB: 3000,
		Web: processMemory{KiB: 200_000, SwapKiB: 1000}, Scorer: processMemory{KiB: 300_000, SwapKiB: 2000}}
	if err != nil || got != want {
		t.Errorf("memory = %+v, %v, want %+v", got, err, want)
	}
	for _, unit := range []string{remoteWebUnit, remoteScorerUnit} {
		if !strings.Contains(script, unit) {
			t.Errorf("memory script %q does not read %s", script, unit)
		}
	}
}

// TestRemoteMemorySaysWhenAUnitIsRestarting: a unit with no main process
// while systemd stops or starts it, or holds a job for it, is restarting;
// one simply inactive or failed is not.
func TestRemoteMemorySaysWhenAUnitIsRestarting(t *testing.T) {
	const web = "== flip-web\nVmRSS:\t  200000 kB\nVmSwap:\t 0 kB\n"
	for _, tc := range []struct {
		down       string
		restarting bool
	}{
		{"== flip-scorer down activating 0\n", true},
		{"== flip-scorer down deactivating 0\n", true},
		{"== flip-scorer down inactive 1\n", true},
		{"== flip-scorer down inactive 0\n", false},
		{"== flip-scorer down failed 0\n", false},
	} {
		r := &remote{run: func(string) (string, error) { return web + tc.down, nil }}
		_, err := r.memory()
		if err == nil || errors.Is(err, errUnitRestarting) != tc.restarting || !strings.Contains(err.Error(), "flip-scorer") {
			t.Errorf("memory with %q = %v, want an error naming flip-scorer, restarting %t", tc.down, err, tc.restarting)
		}
	}
}

// TestRemoteMemoryFailsWithoutBothUnits: a sample missing either process
// is an error, never a smaller sum.
func TestRemoteMemoryFailsWithoutBothUnits(t *testing.T) {
	const web = "== flip-web\nVmRSS:\t  200000 kB\nVmSwap:\t 0 kB\n"
	for _, tc := range []struct {
		name string
		out  string
		err  error
	}{
		{"the scorer has no main process", web, errors.New("exit status 1: flip-scorer has no readable main process")},
		{"the scorer's section is missing", web, nil},
		{"flip web's section is missing", "== flip-scorer\nVmRSS:\t  300000 kB\n", nil},
		{"the scorer's status has no VmRSS", web + "== flip-scorer\nName:\tflip\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &remote{run: func(string) (string, error) { return tc.out, tc.err }}
			if got, err := r.memory(); err == nil {
				t.Errorf("memory = %+v, want an error", got)
			}
		})
	}
}

// Exercise the actual host shell when /proc disappears between MainPID and
// cat. Only a changed PID or a systemd transition explains that failure.
func TestRemoteMemoryProcessExitRace(t *testing.T) {
	for _, tc := range []struct {
		name, nextPID, state, jobs string
		restarting                 bool
	}{
		{"PID gone during activation", "0", "activating", "0", true},
		{"PID replaced", "303", "active", "0", true},
		{"same PID but deactivating", "202", "deactivating", "0", true},
		{"job queued", "202", "active", "1", true},
		{"genuine status read error", "202", "active", "0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, body string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			write("systemctl", `#!/bin/sh
case "$*" in
  *MainPID*flip-web*) echo 101 ;;
  *MainPID*flip-scorer*)
    if [ -e "$FIXTURE_DIR/pid_checked" ]; then echo "$NEXT_PID"; else touch "$FIXTURE_DIR/pid_checked"; echo 202; fi ;;
  *ActiveState*flip-scorer*) echo "$STATE" ;;
  *list-jobs*) if [ "$JOBS" = 1 ]; then echo '1 queued'; fi ;;
esac
`)
			write("cat", `#!/bin/sh
case "$1" in
  /proc/101/status) printf 'VmRSS: 100 kB\nVmSwap: 0 kB\n' ;;
  /proc/202/status) echo 'cat: process exited' >&2; exit 1 ;;
esac
`)
			r := &remote{run: func(script string) (string, error) {
				cmd := exec.Command("sh", "-c", script)
				cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE_DIR="+dir,
					"NEXT_PID="+tc.nextPID, "STATE="+tc.state, "JOBS="+tc.jobs)
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				if err := cmd.Run(); err != nil {
					return stdout.String(), fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
				}
				return stdout.String(), nil
			}}
			_, err := r.memory()
			if err == nil || errors.Is(err, errUnitRestarting) != tc.restarting {
				t.Errorf("memory error = %v, want restarting %t", err, tc.restarting)
			}
			if !tc.restarting && !strings.Contains(err.Error(), "cat: process exited") {
				t.Errorf("genuine read error = %v, want cat failure retained", err)
			}
		})
	}
}
