package journal

import (
	"errors"
	"testing"
)

func TestUpdateDisplayNameChangesOnlyDisplayNameAndTimestamp(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "profile-owner")

	got, err := u.UpdateDisplayName("New Name", 2_000)
	if err != nil {
		t.Fatalf("UpdateDisplayName: %v", err)
	}
	if got.DisplayName != "New Name" {
		t.Fatalf("returned display name = %q, want %q", got.DisplayName, "New Name")
	}

	fresh, err := j.Accounts().LookupUser(u.UserID())
	if err != nil {
		t.Fatalf("LookupUser: %v", err)
	}
	if fresh.DisplayName != "New Name" {
		t.Fatalf("stored display name = %q, want %q", fresh.DisplayName, "New Name")
	}
	if fresh.Email != got.Email || fresh.Status != got.Status || fresh.Role != got.Role ||
		fresh.EmailVerified != got.EmailVerified {
		t.Fatalf("UpdateDisplayName returned a row that disagrees with a fresh lookup: %+v vs %+v", got, *fresh)
	}

	var updatedAtMs int64
	if err := j.db.QueryRow("SELECT updated_at_ms FROM users WHERE user_id = ?", string(u.UserID())).
		Scan(&updatedAtMs); err != nil {
		t.Fatalf("read updated_at_ms: %v", err)
	}
	if updatedAtMs != 2_000 {
		t.Fatalf("updated_at_ms = %d, want 2000", updatedAtMs)
	}
}

func TestUpdateDisplayNameLeavesEveryOtherAccountUntouched(t *testing.T) {
	j := newTestJournal(t)
	owner := newTestAccount(t, j, "profile-owner-a")
	other := newTestAccount(t, j, "profile-owner-b")

	if _, err := owner.UpdateDisplayName("Owner Renamed", 3_000); err != nil {
		t.Fatalf("UpdateDisplayName: %v", err)
	}

	fresh, err := j.Accounts().LookupUser(other.UserID())
	if err != nil {
		t.Fatalf("LookupUser(other): %v", err)
	}
	if fresh.DisplayName != "profile-owner-b" {
		t.Fatalf("other account's display name changed to %q", fresh.DisplayName)
	}
}

func TestUpdateDisplayNameUnknownAccount(t *testing.T) {
	j := newTestJournal(t)
	u, err := j.ForUser("does-not-exist")
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	if _, err := u.UpdateDisplayName("Anything", 1); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("UpdateDisplayName for unknown account error = %v, want ErrAccountNotFound", err)
	}
}

// TestUpdateDisplayNameStorageFailureIsTypedAndRedacted provokes a real
// driver error -- not an injected one -- the same way
// TestBootstrapStorageFailureIsTypedAndRedacted in accounts_test.go does,
// and proves what reaches the caller names the failing step and nothing
// else: no wrapped sqlite error, no SQL, no column name.
func TestUpdateDisplayNameStorageFailureIsTypedAndRedacted(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "profile-storage-failure")

	if _, err := j.db.Exec(`DROP TABLE users`); err != nil {
		t.Fatalf("drop users: %v", err)
	}

	_, err := u.UpdateDisplayName("New Name", 1_000)
	var storage *StorageError
	if !errors.As(err, &storage) {
		t.Fatalf("error = %#v, want a *StorageError", err)
	}
	if storage.Op != StorageOpUpdateDisplayName {
		t.Errorf("Op = %q, want %q", storage.Op, StorageOpUpdateDisplayName)
	}
	assertRedacted(t, err.Error())
}
