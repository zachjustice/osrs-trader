package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestLocalBackupRunsAtTheUnitsPriority: a local backup takes the CPU and I/O
// priority flip-backup.service gives the host's, so the overlap it measures
// is the one production sees.
func TestLocalBackupRunsAtTheUnitsPriority(t *testing.T) {
	const unit = "[Service]\nType=oneshot\nNice=19\nIOSchedulingClass=idle\nExecStart=/opt/flip/bin/flip journal backup\n"
	both := func(name string) (string, error) { return "/usr/bin/" + name, nil }
	noIonice := func(name string) (string, error) {
		if name == "ionice" {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + name, nil
	}
	for _, tc := range []struct {
		name     string
		goos     string
		unit     string
		lookPath func(string) (string, error)
		want     []string
	}{
		{"nice and idle I/O", "linux", unit, both, []string{"/usr/bin/nice", "-n", "19", "/usr/bin/ionice", "-c", "3"}},
		// macOS has nice but no ionice; the CPU share is what one vCPU contends for.
		{"macOS without ionice", "darwin", unit, noIonice, []string{"/usr/bin/nice", "-n", "19"}},
		{"unit sets neither", "linux", "[Service]\nType=oneshot\n", both, nil},
		{"commented out", "linux", "[Service]\n# Nice=19\n;IOSchedulingClass=idle\n", both, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := backupPriorityForOS(tc.unit, tc.goos, tc.lookPath)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("backupPriority = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

// TestLocalBackupRefusesAPriorityItCannotReproduce: rather than measure a
// backup the host would not run, the harness stops.
func TestLocalBackupRefusesAPriorityItCannotReproduce(t *testing.T) {
	both := func(name string) (string, error) { return "/usr/bin/" + name, nil }
	for _, tc := range []struct {
		name, unit, want string
		lookPath         func(string) (string, error)
	}{
		{"unparsable nice", "Nice=low\n", "Nice=low", both},
		{"nice out of range", "Nice=20\n", "Nice=20", both},
		{"other I/O class", "IOSchedulingClass=best-effort\n", "IOSchedulingClass=best-effort", both},
		{"no nice on this host", "Nice=19\n", "nice", func(string) (string, error) { return "", errors.New("not found") }},
		{"Linux without ionice", "IOSchedulingClass=idle\n", "ionice", func(string) (string, error) { return "", errors.New("not found") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := backupPriorityForOS(tc.unit, "linux", tc.lookPath)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("backupPriority = %q, %v, want an error naming %q", got, err, tc.want)
			}
		})
	}
}

// TestRepositoryBackupUnitYieldsToFlipWeb: the shipped unit is one the local
// harness can reproduce, and it does lower the backup's priority.
func TestRepositoryBackupUnitYieldsToFlipWeb(t *testing.T) {
	unit, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "systemd", remoteBackupUnit))
	if err != nil {
		t.Fatal(err)
	}
	both := func(name string) (string, error) { return name, nil }
	got, err := backupPriority(string(unit), both)
	if err != nil || len(got) == 0 {
		t.Errorf("backupPriority(%s) = %q, %v, want a lowered priority", remoteBackupUnit, got, err)
	}
}
