package e2e

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// accountsJSON mirrors cmd/flip/accounts.go's jsonAccountsOut contract
// exactly: {"users":[{"user_id","email","display_name","status","role","live_mode"}]},
// six fields per entry and nothing else.
type accountJSON struct {
	UserID      string `json:"user_id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Status      string `json:"status"`
	Role        string `json:"role"`
	LiveMode    bool   `json:"live_mode"`
}

type accountsJSON struct {
	Users []accountJSON `json:"users"`
}

// TestAccountsBootstrapRemoved: the one-time administrator bootstrap is gone,
// so `flip accounts` no longer offers it and its flags are unknown.
func TestAccountsBootstrapRemoved(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	help := w.RunRaw(t, "", 0, "accounts", "--help")
	if help.ExitCode != 0 || strings.Contains(help.Stdout, "bootstrap") {
		t.Fatalf("accounts help: exit=%d stdout=%q", help.ExitCode, help.Stdout)
	}
	result := w.RunRaw(t, "", 0, "accounts", "bootstrap", "--password-stdin")
	if result.ExitCode == 0 || !strings.Contains(result.Stderr, "unknown flag") {
		t.Fatalf("removed bootstrap command: exit=%d stderr=%q", result.ExitCode, result.Stderr)
	}
}

// TestAccountsListEmpty: `flip accounts list --json` against a journal with
// no users must print {"users":[]}, not an error and not a null array.
func TestAccountsListEmpty(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	res := w.MustRun(t, "", 0, "accounts", "list", "--json")

	if strings.TrimSpace(res.Stdout) != `{"users":[]}` {
		t.Fatalf(`expected exactly {"users":[]}, got: %s`, res.Stdout)
	}
	var got accountsJSON
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		t.Fatalf("parse --json output: %v\nstdout: %s", err, res.Stdout)
	}
	if len(got.Users) != 0 {
		t.Fatalf("expected no users, got %+v", got.Users)
	}
}

// TestAccountsListSingle: one seeded user round-trips through the exact
// six-field shape.
func TestAccountsListSingle(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	w.SeedUsers(t, []harness.User{
		{UserID: "u1", Email: "alice@example.com", DisplayName: "Alice", Status: "active", Role: "user", CreatedAtMs: 1000, UpdatedAtMs: 1000},
	})

	res := w.MustRun(t, "", 0, "accounts", "list", "--json")
	var got accountsJSON
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		t.Fatalf("parse --json output: %v\nstdout: %s", err, res.Stdout)
	}
	if len(got.Users) != 1 {
		t.Fatalf("expected 1 user, got %+v", got.Users)
	}
	want := accountJSON{UserID: "u1", Email: "alice@example.com", DisplayName: "Alice", Status: "active", Role: "user", LiveMode: true}
	if got.Users[0] != want {
		t.Errorf("got %+v, want %+v", got.Users[0], want)
	}
}

// TestAccountsListIncludesPendingAdminUnfiltered: a pending administrator
// (or any other status/role combination) is listed like any other account,
// with no status/role filtering.
func TestAccountsListIncludesPendingAdminUnfiltered(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	w.SeedUsers(t, []harness.User{
		{UserID: "u1", Email: "alice@example.com", DisplayName: "Alice", Status: "pending", Role: "admin", CreatedAtMs: 1000, UpdatedAtMs: 1000},
		{UserID: "u2", Email: "bob@example.com", DisplayName: "Bob", Status: "disabled", Role: "user", CreatedAtMs: 2000, UpdatedAtMs: 2000},
		{UserID: "u3", Email: "carol@example.com", DisplayName: "Carol", Status: "deactivated", Role: "user", CreatedAtMs: 3000, UpdatedAtMs: 3000},
	})

	res := w.MustRun(t, "", 0, "accounts", "list", "--json")
	var got accountsJSON
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		t.Fatalf("parse --json output: %v\nstdout: %s", err, res.Stdout)
	}
	if len(got.Users) != 3 {
		t.Fatalf("expected 3 users (no status/role filtering), got %+v", got.Users)
	}
	found := false
	for _, u := range got.Users {
		if u.UserID == "u1" {
			found = true
			if u.Status != "pending" || u.Role != "admin" {
				t.Errorf("pending admin not listed unfiltered: %+v", u)
			}
		}
	}
	if !found {
		t.Fatalf("pending admin u1 missing from listing: %+v", got.Users)
	}
}

// TestAccountsListRedactsCredentials: a seeded sentinel password hash must
// never appear anywhere in `flip accounts list --json`'s output, and the
// output must contain only the six documented fields per entry (no
// password_hash, salt, or other credential/security-event key).
func TestAccountsListRedactsCredentials(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	w.SeedUsers(t, []harness.User{
		{UserID: "u1", Email: "alice@example.com", DisplayName: "Alice", Status: "active", Role: "user", CreatedAtMs: 1000, UpdatedAtMs: 1000},
	})
	const sentinel = "argon2id$SENTINEL-DO-NOT-LEAK$deadbeef"
	w.SeedPasswordCredential(t, "u1", sentinel, 1000)

	res := w.MustRun(t, "", 0, "accounts", "list", "--json")
	if strings.Contains(res.Stdout, "SENTINEL") || strings.Contains(res.Stdout, "password") || strings.Contains(res.Stdout, "hash") {
		t.Fatalf("accounts list leaked credential material: %s", res.Stdout)
	}

	var raw map[string][]map[string]any
	if err := json.Unmarshal([]byte(res.Stdout), &raw); err != nil {
		t.Fatalf("parse --json output: %v\nstdout: %s", err, res.Stdout)
	}
	entry := raw["users"][0]
	wantKeys := map[string]bool{"user_id": true, "email": true, "display_name": true, "status": true, "role": true, "live_mode": true}
	if len(entry) != len(wantKeys) {
		t.Fatalf("expected exactly %d fields per user, got %+v", len(wantKeys), entry)
	}
	for k := range entry {
		if !wantKeys[k] {
			t.Errorf("unexpected field %q in accounts list entry: %+v", k, entry)
		}
	}
}
