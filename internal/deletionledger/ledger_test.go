package deletionledger

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

const (
	accountA auth.UserID = "a0000000-0000-4000-8000-000000000001"
	accountB auth.UserID = "b0000000-0000-4000-8000-000000000002"
)

func openLedger(t *testing.T) (*Ledger, string) {
	t.Helper()
	root := t.TempDir()
	journal := filepath.Join(root, "data", "journal.db")
	if err := os.MkdirAll(filepath.Dir(journal), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := Open(filepath.Join(root, "ledger.json"), journal)
	if err != nil {
		t.Fatal(err)
	}
	return l, journal
}

func TestLedgerRefusesTheJournalDirectory(t *testing.T) {
	_, journal := openLedger(t)
	for _, path := range []string{
		filepath.Join(filepath.Dir(journal), "ledger.json"),
		filepath.Join(filepath.Dir(journal), "backups", "..", "ledger.json"),
	} {
		if _, err := Open(path, journal); err == nil || !strings.Contains(err.Error(), "outside the journal directory") {
			t.Errorf("Open(%s) = %v", path, err)
		}
	}
	if _, err := Open(filepath.Join(filepath.Dir(journal), "missing", "ledger.json"), journal); err == nil {
		t.Error("a ledger in a missing directory was accepted")
	}
}

func TestRecordIsDurableIdempotentAndPrivate(t *testing.T) {
	l, journal := openLedger(t)
	if got, err := l.Receipts(); err != nil || len(got) != 0 {
		t.Fatalf("empty ledger = %v %v", got, err)
	}
	first, created, err := l.Record(accountA, 100)
	if err != nil || !created || first.RecordedAtMs != 100 {
		t.Fatalf("record = %+v %v %v", first, created, err)
	}
	retry, created, err := l.Record(accountA, 200)
	if err != nil || created || retry != first {
		t.Fatalf("retry = %+v %v %v", retry, created, err)
	}
	if _, _, err := l.Record(accountB, 300); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(l.Path())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("ledger mode = %v %v", info, err)
	}
	// A second process reads what the first wrote, and the file holds
	// nothing but identifiers and times.
	reopened, err := Open(l.Path(), journal)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Receipts()
	if err != nil || len(got) != 2 || got[0] != first || got[1].AccountID != accountB {
		t.Fatalf("reread = %+v %v", got, err)
	}
	raw, _ := os.ReadFile(l.Path())
	if strings.Contains(string(raw), "@") {
		t.Fatalf("ledger holds more than identifiers: %s", raw)
	}
	entries, _ := os.ReadDir(filepath.Dir(l.Path()))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".ledger-") {
			t.Errorf("temporary file left behind: %s", e.Name())
		}
	}
}

func TestLedgerRefusesAWidenedOrCorruptFile(t *testing.T) {
	l, _ := openLedger(t)
	if _, _, err := l.Record(accountA, 100); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(l.Path(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Receipts(); err == nil || !strings.Contains(err.Error(), "private") {
		t.Fatalf("widened ledger = %v", err)
	}
	if _, _, err := l.Record(accountB, 200); err == nil {
		t.Fatal("recorded into a widened ledger")
	}
	for _, body := range []string{
		`{"version":1,"receipts":[{"account_id":"not-a-uuid","recorded_at_ms":1}]}`,
		`{"version":2,"receipts":[]}`,
		`{"version":1,"receipts":[{"account_id":"` + string(accountA) + `","recorded_at_ms":1,"email":"x@example.com"}]}`,
		`{"version":1,"receipts":[{"account_id":"` + string(accountA),
	} {
		if err := os.WriteFile(l.Path(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(l.Path(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Receipts(); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}

func TestPruneKeepsReceiptsForTheBackupRetention(t *testing.T) {
	l, _ := openLedger(t)
	const now = 100 * dayMs
	if _, _, err := l.Record(accountA, now-36*dayMs); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Record(accountB, now-34*dayMs); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Prune(30, now); err == nil {
		t.Fatal("a retention shorter than the backup policy was accepted")
	}
	removed, err := l.Prune(MinRetentionDays, now)
	if err != nil || removed != 1 {
		t.Fatalf("prune = %d %v", removed, err)
	}
	got, err := l.Receipts()
	if err != nil || len(got) != 1 || got[0].AccountID != accountB {
		t.Fatalf("after prune = %+v %v", got, err)
	}
}

func TestPruneRejectsOverflowWithoutChangingLedger(t *testing.T) {
	l, _ := openLedger(t)
	if _, _, err := l.Record(accountA, dayMs); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Prune(int(^uint(0)>>1), 100*dayMs); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("overflow retention = %v", err)
	}
	got, err := l.Receipts()
	if err != nil || len(got) != 1 || got[0].AccountID != accountA {
		t.Fatalf("ledger after refused prune = %+v %v", got, err)
	}
}

func TestMarshalledReceiptsParseBackAndMalformedOnesAreRefused(t *testing.T) {
	receipts := []Receipt{{AccountID: accountA, RecordedAtMs: 100}, {AccountID: accountB, RecordedAtMs: 200}}
	raw, err := Marshal(receipts)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(raw)
	if err != nil || len(got) != 2 || got[0] != receipts[0] || got[1] != receipts[1] {
		t.Fatalf("parse = %v %v", got, err)
	}
	if empty, err := Marshal(nil); err != nil {
		t.Fatal(err)
	} else if got, err := Parse(empty); err != nil || len(got) != 0 {
		t.Fatalf("empty ledger = %v %v", got, err)
	}
	for name, doc := range map[string]string{
		"not json":        `{`,
		"other version":   `{"version":2,"receipts":[]}`,
		"unknown field":   `{"version":1,"receipts":[],"extra":1}`,
		"bad account":     `{"version":1,"receipts":[{"account_id":"nobody","recorded_at_ms":1}]}`,
		"no time":         `{"version":1,"receipts":[{"account_id":"` + string(accountA) + `","recorded_at_ms":0}]}`,
		"trailing object": `{"version":1,"receipts":[]}{}`,
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s was accepted", name)
		} else if strings.Contains(err.Error(), "nobody") {
			t.Errorf("%s: error quotes the document: %v", name, err)
		}
	}
}
