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
	// The harness's own CPU is always attached; the host counters are absent.
	if got.CPU == nil || got.CPU.Web.Valid || got.CPU.Host.Valid || !got.CPU.Harness.Valid {
		t.Errorf("memory CPU = %+v, want only the harness counter", got.CPU)
	}
	got.CPU = nil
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
// cat. Only a replacement PID or a systemd transition confirms a restart.
func TestRemoteMemoryProcessExitRace(t *testing.T) {
	for _, tc := range []struct {
		name, nextPID, state, jobs           string
		restarting, candidate, statusPresent bool
	}{
		{"PID gone during activation", "0", "activating", "0", true, false, false},
		{"PID replaced", "303", "active", "0", true, false, false},
		{"same PID but deactivating", "same", "deactivating", "0", true, false, false},
		{"job queued", "same", "active", "1", true, false, false},
		{"MainPID zero after failure", "0", "failed", "0", false, true, false},
		{"MainPID zero after stop", "0", "inactive", "0", false, true, false},
		{"genuine status read error", "same", "active", "0", false, false, true},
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
    if [ -e "$FIXTURE_DIR/pid_checked" ]; then
      if [ "$NEXT_PID" = same ]; then echo 202; else echo "$NEXT_PID"; fi
    else touch "$FIXTURE_DIR/pid_checked"; echo 202; fi ;;
  *ActiveState*flip-scorer*) echo "$STATE" ;;
  *list-jobs*) if [ "$JOBS" = 1 ]; then echo '1 queued'; fi ;;
esac
`)
			write("cat", `#!/bin/sh
case "$1" in
  /proc/101/status) printf 'VmRSS: 100 kB\nVmSwap: 0 kB\n' ;;
  *) echo 'cat: process exited' >&2; exit 1 ;;
esac
`)
			write("stat", `#!/bin/sh
if [ "$STATUS_PRESENT" = 1 ]; then exit 0; else echo 'stat: No such file or directory' >&2; exit 1; fi
`)
			statusPresent := "0"
			if tc.statusPresent {
				statusPresent = "1"
			}
			r := &remote{run: func(script string) (string, error) {
				cmd := exec.Command("sh", "-c", script)
				cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE_DIR="+dir,
					"NEXT_PID="+tc.nextPID, "STATE="+tc.state, "JOBS="+tc.jobs, "STATUS_PRESENT="+statusPresent)
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				if err := cmd.Run(); err != nil {
					return stdout.String(), fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
				}
				return stdout.String(), nil
			}}
			_, err := r.memory()
			if err == nil || errors.Is(err, errUnitRestarting) != tc.restarting || errors.Is(err, errUnitExited) != tc.candidate {
				t.Errorf("memory error = %v, want restarting %t and process-exit candidate %t", err, tc.restarting, tc.candidate)
			}
			if !tc.restarting && !tc.candidate && !strings.Contains(err.Error(), "cat: process exited") {
				t.Errorf("genuine read error = %v, want cat failure retained", err)
			}
			if tc.nextPID == "0" && !tc.restarting {
				if err := os.Remove(filepath.Join(dir, "pid_checked")); err != nil {
					t.Fatal(err)
				}
				m := newMemoryLog(r.memory)
				m.sampleOnce()
				_, available, msg := m.result()
				if available || len(m.missedSamples()) != 0 || !strings.Contains(msg, "has no main process") {
					t.Errorf("MainPID=0 after %s: available=%t, missed=%+v, error=%q; want unavailable", tc.state, available, m.missedSamples(), msg)
				}
			}
		})
	}
}

// The first read can see a vanished process while systemd still reports its
// old PID. A second read that sees the replacement confirms the missed sample.
func TestRemoteMemoryStaleSystemdThenRestart(t *testing.T) {
	for _, tc := range []struct {
		name, firstCatError, firstStatError string
		firstReadMax, restartRead           string
		wantMissed                          bool
	}{
		{"status disappeared", "cat: process exited", "stat: No such file or directory", "2", "4", true},
		{"permission denied before restart", "cat: Permission denied", "stat: Permission denied", "1", "3", false},
		{"I/O error before restart", "cat: Input/output error", "stat: Input/output error", "1", "3", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range map[string]string{
				"systemctl": `#!/bin/sh
case "$*" in
  *MainPID*flip-web*) echo 101 ;;
  *MainPID*flip-scorer*)
    count=0
    if [ -f "$FIXTURE_DIR/pid_reads" ]; then read count < "$FIXTURE_DIR/pid_reads"; fi
    count=$((count + 1))
    echo "$count" > "$FIXTURE_DIR/pid_reads"
    if [ "$count" -eq "$RESTART_READ" ]; then echo 303; else echo 202; fi ;;
  *ActiveState*flip-scorer*) echo active ;;
esac
`,
				"cat": `#!/bin/sh
case "$1" in
  /proc/101/status) printf 'VmRSS: 100 kB\nVmSwap: 0 kB\n' ;;
  /proc/202/status)
    read count < "$FIXTURE_DIR/pid_reads"
    if [ "$count" -le "$FIRST_READ_MAX" ]; then echo "$FIRST_CAT_ERROR" >&2
    else echo 'cat: process exited' >&2; fi
    exit 1 ;;
esac
`,
				"stat": `#!/bin/sh
read count < "$FIXTURE_DIR/pid_reads"
if [ "$count" -le "$FIRST_READ_MAX" ]; then echo "$FIRST_STAT_ERROR" >&2
else echo 'stat: No such file or directory' >&2; fi
exit 1
`,
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			r := &remote{run: func(script string) (string, error) {
				cmd := exec.Command("sh", "-c", script)
				cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE_DIR="+dir,
					"FIRST_CAT_ERROR="+tc.firstCatError, "FIRST_STAT_ERROR="+tc.firstStatError,
					"FIRST_READ_MAX="+tc.firstReadMax, "RESTART_READ="+tc.restartRead)
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				if err := cmd.Run(); err != nil {
					return stdout.String(), fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
				}
				return stdout.String(), nil
			}}
			m := newMemoryLog(r.memory)
			m.available = true
			m.beginLoad()
			m.sampleOnce()
			samples, available, msg := m.result()
			missed := m.missedSamples()
			if tc.wantMissed {
				if len(samples) != 0 || !available || msg != "" || len(missed) != 1 ||
					!strings.Contains(missed[0].Reason, "process exited") || !strings.Contains(missed[0].Reason, "restarting") {
					t.Errorf("stale systemd then restart: samples=%+v, available=%t, error=%q, missed=%+v; want one missed sample", samples, available, msg, missed)
				}
			} else if len(samples) != 0 || available || len(missed) != 0 ||
				!strings.Contains(msg, tc.firstCatError) || !strings.Contains(msg, tc.firstStatError) || !strings.Contains(msg, "restarting") {
				t.Errorf("read error then restart: samples=%+v, available=%t, error=%q, missed=%+v; want an ordinary read failure", samples, available, msg, missed)
			}
		})
	}
}
