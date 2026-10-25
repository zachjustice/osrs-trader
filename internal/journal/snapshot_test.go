package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// snapshotLeftovers lists what TakeSnapshot may have left beside a journal.
func snapshotLeftovers(t *testing.T, journalPath string) []string {
	t.Helper()
	got, err := filepath.Glob(filepath.Join(filepath.Dir(journalPath), ".journal-snapshot-*"))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// TestSnapshotDuringConcurrentWritesIsAConsistentPrefix takes snapshots of a
// journal while several writers commit Account registrations, each of which
// spans users, password_credentials, user_preferences, account_actions and
// security_events in one transaction. No writer may see an error, and every
// snapshot must open, pass integrity and foreign-key checks, and hold a
// prefix of the ordered writer's commits with every Account whole.
func TestSnapshotDuringConcurrentWritesIsAConsistentPrefix(t *testing.T) {
	j := newTestJournal(t)
	ctx := context.Background()
	// Keep the real VACUUM INTO open long enough for a registration to commit.
	if _, err := j.db.Exec("CREATE TABLE snapshot_padding (data BLOB)"); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec("INSERT INTO snapshot_padding VALUES (randomblob(128 * 1024 * 1024))"); err != nil {
		t.Fatal(err)
	}
	// Argon2id runs once; each registration reuses its hash under a new id.
	template := registrationWrite(t, "template@example.com", "Template", 1)
	register := func(name string, n int) error {
		w := template
		w.UserID = auth.UserID(uuid.NewString())
		w.Email.Display = fmt.Sprintf("%s-%06d@example.com", name, n)
		w.Email.Key = w.Email.Display
		w.DisplayName = fmt.Sprintf("%s %06d", name, n)
		w.NowMS = int64(n + 1)
		_, err := j.Accounts().Register(ctx, w)
		return err
	}

	// Every writer stops at stop or after maxWrites, so a slow snapshot cannot
	// let the journal grow without bound.
	const maxWrites = 400
	stop := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	var committed atomic.Int64
	var totalCommitted atomic.Int64
	startWrites := make(chan struct{})
	copyObserved := false
	vacuumSnapshot = func(ctx context.Context, source, target string) error {
		if !copyObserved {
			copyObserved = true
			done := make(chan error, 1)
			go func() {
				done <- vacuumInto(ctx, source, target)
			}()
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case err := <-done:
					close(startWrites)
					t.Error("VACUUM INTO returned before its target began growing")
					return err
				case <-ticker.C:
					if info, err := os.Stat(target); err == nil && info.Size() > 0 {
						goto growing
					}
				}
			}
		growing:
			before := totalCommitted.Load()
			close(startWrites)
			var sizeAtCommit int64 = -1
			for {
				select {
				case err := <-done:
					// A commit alone can follow VACUUM's return; growth after
					// that commit shows the copy was still in progress.
					info, statErr := os.Stat(target)
					if sizeAtCommit < 0 || statErr != nil || info.Size() <= sizeAtCommit {
						t.Errorf("no writer commit followed by target growth during VACUUM INTO: commits before %d, after %d, size at commit %d, stat error %v", before, totalCommitted.Load(), sizeAtCommit, statErr)
					}
					return err
				case <-ticker.C:
					committedSinceStart := totalCommitted.Load() > before
					info, err := os.Stat(target)
					if err != nil {
						t.Errorf("stat VACUUM INTO target: %v", err)
						return <-done
					}
					if sizeAtCommit < 0 {
						if committedSinceStart {
							sizeAtCommit = info.Size()
						}
					} else if info.Size() > sizeAtCommit {
						return <-done
					}
				}
			}
		}
		return vacuumInto(ctx, source, target)
	}
	t.Cleanup(func() { vacuumSnapshot = vacuumInto })
	write := func(name string, onCommit func(n int)) {
		<-startWrites
		for n := range maxWrites {
			select {
			case <-stop:
				return
			default:
			}
			if err := register(name, n); err != nil {
				errs <- fmt.Errorf("writer %s commit %d: %w", name, n, err)
				return
			}
			onCommit(n)
			totalCommitted.Add(1)
		}
	}
	wg.Go(func() { write("ordered", func(n int) { committed.Store(int64(n + 1)) }) })
	for w := range 2 {
		wg.Go(func() { write(fmt.Sprintf("other%d", w), func(int) {}) })
	}

	type taken struct {
		snapshot *Snapshot
		before   int
	}
	var snapshots []taken
	defer func() {
		for _, s := range snapshots {
			_ = s.snapshot.Remove()
		}
	}()
	for range 3 {
		before := int(committed.Load())
		s, err := TakeSnapshot(ctx, j.JournalPath)
		if err != nil {
			t.Fatalf("TakeSnapshot during writes: %v", err)
		}
		snapshots = append(snapshots, taken{s, before})
	}
	close(stop)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	for _, s := range snapshots {
		requireConsistentPrefix(t, s.snapshot.Path, s.before)
	}
}

func requireConsistentPrefix(t *testing.T, path string, atLeast int) {
	t.Helper()
	if info, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("snapshot mode = %o, want 600", mode)
	}
	if info, err := os.Stat(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	} else if mode := info.Mode().Perm(); mode != 0o700 {
		t.Errorf("snapshot directory mode = %o, want 700", mode)
	}
	db, err := sql.Open("sqlite", path+"?_foreign_keys=on")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var integrity string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity_check = %q, %v", integrity, err)
	}
	rows, err := db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Error("foreign_key_check reported a violation")
	}
	rows.Close()

	var names []string
	rows, err = db.Query("SELECT display_name FROM users WHERE display_name LIKE 'ordered %' ORDER BY display_name")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if len(names) < atLeast {
		t.Errorf("snapshot holds %d ordered commits, want at least the %d committed before it began", len(names), atLeast)
	}
	for i, name := range names {
		if want := fmt.Sprintf("ordered %06d", i); name != want {
			t.Fatalf("ordered commit %d is %q, want %q: not a prefix", i, name, want)
		}
	}

	// Foreign keys tie every row below to a users row and the primary keys
	// allow at most one credential and one preferences row each, so equal
	// counts mean every Account committed whole.
	var users, credentials, prefs, actions, actionOwners, events int
	if err := db.QueryRow(`SELECT
		(SELECT count(*) FROM users),
		(SELECT count(*) FROM password_credentials),
		(SELECT count(*) FROM user_preferences),
		(SELECT count(*) FROM account_actions),
		(SELECT count(DISTINCT user_id) FROM account_actions),
		(SELECT count(DISTINCT subject_user_id) FROM security_events)`).Scan(
		&users, &credentials, &prefs, &actions, &actionOwners, &events); err != nil {
		t.Fatal(err)
	}
	if credentials != users || prefs != users || actions != users || actionOwners != users || events != users {
		t.Errorf("torn registrations: %d users, %d credentials, %d preferences, %d actions for %d Accounts, events for %d Accounts",
			users, credentials, prefs, actions, actionOwners, events)
	}
}

func TestSnapshotOfAnOlderJournalFailsItsCheckAndLeavesNothing(t *testing.T) {
	j := newTestJournal(t)
	if _, err := j.db.Exec(fmt.Sprintf("PRAGMA user_version = %d", SchemaVersion-1)); err != nil {
		t.Fatal(err)
	}
	s, err := TakeSnapshot(context.Background(), j.JournalPath)
	if err == nil || !strings.Contains(err.Error(), "user_version") {
		t.Fatalf("TakeSnapshot = %v, %v; want a user_version failure", s, err)
	}
	if left := snapshotLeftovers(t, j.JournalPath); len(left) != 0 {
		t.Errorf("failed snapshot left %v", left)
	}
}

func TestSnapshotThatFailsIntegrityIsRemoved(t *testing.T) {
	j := newTestJournal(t)
	var checked string
	checkSnapshot = func(_ context.Context, path string, _ int) error {
		checked = path
		return errors.New("quick_check: corrupt")
	}
	t.Cleanup(func() { checkSnapshot = checkBackupContext })
	if _, err := TakeSnapshot(context.Background(), j.JournalPath); err == nil || !strings.Contains(err.Error(), "quick_check") {
		t.Fatalf("TakeSnapshot = %v; want the integrity failure", err)
	}
	if checked == "" {
		t.Fatal("the snapshot was never checked")
	}
	if left := snapshotLeftovers(t, j.JournalPath); len(left) != 0 {
		t.Errorf("failed snapshot left %v", left)
	}
}

func TestSnapshotRefusesAMissingJournalWithoutCreatingOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	if _, err := TakeSnapshot(context.Background(), path); err == nil {
		t.Fatal("TakeSnapshot of a missing journal succeeded")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("TakeSnapshot created %s: %v", path, err)
	}
}

func TestSnapshotRemoveLeavesNothing(t *testing.T) {
	j := newTestJournal(t)
	s, err := TakeSnapshot(context.Background(), j.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	if s.SchemaVersion != SchemaVersion {
		t.Errorf("SchemaVersion = %d, want %d", s.SchemaVersion, SchemaVersion)
	}
	if err := s.Remove(); err != nil {
		t.Fatal(err)
	}
	if left := snapshotLeftovers(t, j.JournalPath); len(left) != 0 {
		t.Errorf("Remove left %v", left)
	}
}
