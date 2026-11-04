package main

import (
	"errors"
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
