package main

import (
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
