package journal

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

func provisionTestAccount(t *testing.T, j *Journal, email string, nowMs int64) TestAccount {
	t.Helper()
	got, err := j.Accounts().ProvisionTestAccount(context.Background(), registrationWrite(t, email, "Test", nowMs))
	if err != nil {
		t.Fatalf("ProvisionTestAccount(%q): %v", email, err)
	}
	return got
}

// TestProvisionTestAccountCreatesAPaidAccountTheBillingSweepSkips is the
// point of a test Account: it signs in at once, its first Character lands on
// purchased capacity, and nothing ever reconciles that capacity against Stripe.
func TestProvisionTestAccountCreatesAPaidAccountTheBillingSweepSkips(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	got := provisionTestAccount(t, j, "flip-test-01@example.com", 1_000)
	if !got.Created {
		t.Errorf("Created = false for a new address")
	}

	cred, err := j.Accounts().LookupCredentialByEmail("flip-test-01@example.com")
	if err != nil || cred == nil {
		t.Fatalf("LookupCredentialByEmail = %v, %v", cred, err)
	}
	if cred.User.UserID != got.UserID || cred.User.Status != auth.StatusActive ||
		!cred.User.EmailVerified || cred.User.LiveMode || cred.User.Role != auth.RoleUser {
		t.Errorf("User = %+v, want an active verified non-live user Account %s", cred.User, got.UserID)
	}

	u, err := j.ForUser(got.UserID)
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	hash, err := ParseAccountHash("387000001")
	if err != nil {
		t.Fatal(err)
	}
	detected, err := u.Characters().Detect(ctx, CharacterDetection{AccountHash: hash, Membership: MembershipMember, NowMs: 2_000})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if detected.Outcome != DetectionAssigned || detected.Character == nil || detected.Character.SlotKind != SlotPurchased {
		t.Errorf("Detect = %+v, want assigned to a purchased slot", detected)
	}

	due, err := j.BillingAccountsDue(ctx)
	if err != nil {
		t.Fatalf("BillingAccountsDue: %v", err)
	}
	if slices.Contains(due, got.UserID) {
		t.Errorf("BillingAccountsDue = %v, want the test Account absent", due)
	}
	if eventType, _, actor := eventTypeFor(t, j, string(got.UserID)); eventType != EventTypeTestAccountCreated || actor != "" {
		t.Errorf("event = %s by %q, want %s with no actor", eventType, actor, EventTypeTestAccountCreated)
	}
}

// TestProvisionTestAccountRotatesAnExistingTestAccount pins the rerun: the
// same Account keeps its id, takes the new hash, and loses every Browser and
// Plugin session the old password could have produced.
func TestProvisionTestAccountRotatesAnExistingTestAccount(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	first := provisionTestAccount(t, j, "flip-test-01@example.com", 1_000)
	oldHash := passwordHash(t, j, first.UserID)
	const farFuture = int64(999_999_999_999)
	browser := seedSession(t, j, first.UserID, "browser-before-rotation", 1_100, farFuture)
	plugin := authenticatedSession(t, j, first.UserID, "device-a")

	second := provisionTestAccount(t, j, "flip-test-01@example.com", 3_000)
	if second.UserID != first.UserID || second.Created {
		t.Errorf("rerun = %+v, want the same Account %s, not created", second, first.UserID)
	}
	if got := passwordHash(t, j, first.UserID); got == oldHash || got == "" {
		t.Errorf("password hash after rotation = %q, want a replacement for %q", got, oldHash)
	}
	if got := sessionRevokedAtMs(t, j, browser); !got.Valid || got.Int64 != 3_000 {
		t.Errorf("Browser session revoked_at_ms = %v, want 3000", got)
	}
	if _, err := j.PluginCredentials().Authenticate(ctx, string(plugin.AccessToken), 3_100); err == nil {
		t.Errorf("Plugin token authenticated after rotation")
	}
	var actor sql.NullString
	var metadata string
	if err := j.db.QueryRow(`SELECT actor_user_id, metadata_json FROM security_events WHERE event_type = ?`,
		EventTypeTestAccountRotated).Scan(&actor, &metadata); err != nil {
		t.Fatalf("read rotation event: %v", err)
	}
	if actor.Valid || !strings.Contains(metadata, string(FamilyPluginSession)) {
		t.Errorf("rotation event actor %v metadata %s, want no actor and the Plugin sessions it closed", actor, metadata)
	}
}

func TestProvisionTestAccountRefusesALiveAccountsAddress(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	live := registrationWrite(t, "person@example.com", "Person", 1_000)
	if _, err := j.Accounts().Register(ctx, live); err != nil {
		t.Fatalf("Register: %v", err)
	}
	before := readAccountState(t, j, string(live.UserID))
	if cred, err := j.Accounts().LookupCredentialByEmail("person@example.com"); err != nil || cred == nil || !cred.User.LiveMode {
		t.Fatalf("registered Account = %+v, %v, want LiveMode", cred, err)
	}

	_, err := j.Accounts().ProvisionTestAccount(ctx, registrationWrite(t, "person@example.com", "Test", 2_000))
	if !errors.Is(err, ErrAddressNotTestAccount) {
		t.Fatalf("ProvisionTestAccount = %v, want ErrAddressNotTestAccount", err)
	}
	if after := readAccountState(t, j, string(live.UserID)); after != before {
		t.Errorf("live Account changed: %+v, want %+v", after, before)
	}
}

func TestProvisionTestAccountRefusesAnInactiveTestAccount(t *testing.T) {
	j := newTestJournal(t)
	got := provisionTestAccount(t, j, "flip-test-01@example.com", 1_000)
	if _, err := j.db.Exec(`UPDATE users SET status = 'disabled' WHERE user_id = ?`, string(got.UserID)); err != nil {
		t.Fatal(err)
	}
	hash := passwordHash(t, j, got.UserID)

	_, err := j.Accounts().ProvisionTestAccount(context.Background(), registrationWrite(t, "flip-test-01@example.com", "Test", 2_000))
	if !errors.Is(err, ErrTestAccountInactive) {
		t.Fatalf("ProvisionTestAccount = %v, want ErrTestAccountInactive", err)
	}
	if after := passwordHash(t, j, got.UserID); after != hash {
		t.Errorf("password hash changed on a refused rotation")
	}
}

// TestEraseAccountRemovesATestAccountWithoutABillingObligation: deleting a
// test Account leaves nothing for the Stripe cancellation sweep, and the
// address can be provisioned afresh.
func TestEraseAccountRemovesATestAccountWithoutABillingObligation(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	got := provisionTestAccount(t, j, "flip-test-01@example.com", 1_000)
	u, err := j.ForUser(got.UserID)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := ParseAccountHash("387000001")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Characters().Detect(ctx, CharacterDetection{AccountHash: hash, Membership: MembershipMember, NowMs: 2_000}); err != nil {
		t.Fatalf("Detect: %v", err)
	}

	erased, err := j.EraseAccount(ctx, got.UserID, 3_000)
	if err != nil {
		t.Fatalf("EraseAccount: %v", err)
	}
	if !erased.Erased || erased.BillingRetained {
		t.Errorf("EraseAccount = %+v, want erased with no Cancellation obligation", erased)
	}
	if again := provisionTestAccount(t, j, "flip-test-01@example.com", 4_000); !again.Created || again.UserID == got.UserID {
		t.Errorf("provision after erasure = %+v, want a new Account", again)
	}
}
