package journal

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// testAccountHashes is n copies of one fresh hash: each call is a new
// password, without paying Argon2id once per Account.
func testAccountHashes(t *testing.T, n int) []auth.EncodedHash {
	t.Helper()
	hash, err := auth.HashPassword([]byte(registrationTestPassword))
	if err != nil {
		t.Fatal(err)
	}
	return slices.Repeat([]auth.EncodedHash{hash}, n)
}

func provisionTestAccounts(t *testing.T, j *Journal, count int, nowMs int64) []TestAccount {
	t.Helper()
	active, err := j.Accounts().ActiveTestAccounts(context.Background())
	if err != nil {
		t.Fatalf("ActiveTestAccounts: %v", err)
	}
	got, err := j.Accounts().ProvisionTestAccounts(context.Background(), count, testAccountHashes(t, max(count, active)), nowMs)
	if err != nil {
		t.Fatalf("ProvisionTestAccounts(%d): %v", count, err)
	}
	return got
}

func userIDs(accounts []TestAccount) []auth.UserID {
	out := make([]auth.UserID, len(accounts))
	for i, a := range accounts {
		out[i] = a.UserID
	}
	return out
}

// drawSuffixes makes drawTestAccountSuffix return each suffix in turn.
func drawSuffixes(t *testing.T, suffixes ...string) {
	t.Helper()
	original := drawTestAccountSuffix
	t.Cleanup(func() { drawTestAccountSuffix = original })
	drawTestAccountSuffix = func() (string, error) {
		if len(suffixes) == 0 {
			return "", errors.New("no suffix left")
		}
		next := suffixes[0]
		suffixes = suffixes[1:]
		return next, nil
	}
}

// TestProvisionTestAccountsCreatesAPaidAccountTheBillingSweepSkips is the
// point of a Test Account: it signs in at once at a random address, its first
// Character lands on granted capacity, and nothing ever reconciles that
// capacity against Stripe.
func TestProvisionTestAccountsCreatesAPaidAccountTheBillingSweepSkips(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	provisioned := provisionTestAccounts(t, j, 1, 1_000)
	if len(provisioned) != 1 || !provisioned[0].Created {
		t.Fatalf("ProvisionTestAccounts = %+v, want one created Account", provisioned)
	}
	got := provisioned[0]
	if !regexp.MustCompile(`^flip-test-[a-z2-7]{6}@example\.com$`).MatchString(got.Email) {
		t.Errorf("Email = %q, want flip-test-<6 base32>@example.com", got.Email)
	}

	cred, err := j.Accounts().LookupCredentialByEmail(got.Email)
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
		t.Errorf("Detect = %+v, want assigned to a capacity slot", detected)
	}

	due, err := j.BillingAccountsDue(ctx)
	if err != nil {
		t.Fatalf("BillingAccountsDue: %v", err)
	}
	if slices.Contains(due, got.UserID) {
		t.Errorf("BillingAccountsDue = %v, want the Test Account absent", due)
	}
	if eventType, _, actor := eventTypeFor(t, j, string(got.UserID)); eventType != EventTypeTestAccountCreated || actor != "" {
		t.Errorf("event = %s by %q, want %s with no actor", eventType, actor, EventTypeTestAccountCreated)
	}
}

// TestProvisionTestAccountsRotatesEveryActiveOneAndCreatesTheShortfall pins
// the rerun: existing Test Accounts keep their ids, take the new hash, and
// lose every Browser and Plugin session the old password could have produced;
// only the shortfall to count is created, and every run lists the Accounts in
// the same order.
func TestProvisionTestAccountsRotatesEveryActiveOneAndCreatesTheShortfall(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	first := provisionTestAccounts(t, j, 1, 1_000)[0]
	oldHash := passwordHash(t, j, first.UserID)
	const farFuture = int64(999_999_999_999)
	browser := seedSession(t, j, first.UserID, "browser-before-rotation", 1_100, farFuture)
	plugin := authenticatedSession(t, j, first.UserID, "device-a")

	second := provisionTestAccounts(t, j, 3, 3_000)
	if len(second) != 3 || second[0].UserID != first.UserID || second[0].Email != first.Email || second[0].Created ||
		!second[1].Created || !second[2].Created {
		t.Fatalf("rerun with count 3 = %+v, want %s rotated then two created", second, first.UserID)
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

	third := provisionTestAccounts(t, j, 1, 5_000)
	if !slices.Equal(userIDs(third), userIDs(second)) || slices.ContainsFunc(third, func(a TestAccount) bool { return a.Created }) {
		t.Errorf("rerun with count 1 = %+v, want all of %v rotated in the same order", third, userIDs(second))
	}
}

// TestProvisionTestAccountsChangesNothingWhenTheBatchFailsPartway: the
// Accounts rotated before the failure keep the password and sessions the
// operator already has, and none is created.
func TestProvisionTestAccountsChangesNothingWhenTheBatchFailsPartway(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	before := provisionTestAccounts(t, j, 2, 1_000)
	hashes := []string{passwordHash(t, j, before[0].UserID), passwordHash(t, j, before[1].UserID)}
	browser := seedSession(t, j, before[0].UserID, "browser-before-failure", 1_100, 999_999_999_999)
	plugin := authenticatedSession(t, j, before[1].UserID, "device-a")

	incomplete := append(testAccountHashes(t, 2), "")
	if _, err := j.Accounts().ProvisionTestAccounts(ctx, 3, incomplete, 2_000); !errors.Is(err, ErrRegistrationIncomplete) {
		t.Fatalf("ProvisionTestAccounts = %v, want ErrRegistrationIncomplete", err)
	}
	for i, account := range before {
		if got := passwordHash(t, j, account.UserID); got != hashes[i] {
			t.Errorf("%s password hash changed by a failed batch", account.UserID)
		}
	}
	if got := sessionRevokedAtMs(t, j, browser); got.Valid {
		t.Errorf("Browser session revoked at %d by a failed batch", got.Int64)
	}
	if _, err := j.PluginCredentials().Authenticate(ctx, string(plugin.AccessToken), 2_100); err != nil {
		t.Errorf("Plugin token after a failed batch: %v", err)
	}
	if n := countRegistrationRows(t, j, `SELECT count(*) FROM users`); n != 2 {
		t.Errorf("users = %d after a failed batch, want 2", n)
	}
	if n := countEventsOfType(t, j, EventTypeTestAccountRotated); n != 0 {
		t.Errorf("rotation events = %d after a failed batch, want 0", n)
	}
}

// TestProvisionTestAccountsRefusesTooFewHashes: a concurrent run that added
// Test Accounts after the caller counted cannot leave one unrotated.
func TestProvisionTestAccountsRefusesTooFewHashes(t *testing.T) {
	j := newTestJournal(t)
	before := provisionTestAccounts(t, j, 2, 1_000)
	hash := passwordHash(t, j, before[0].UserID)

	_, err := j.Accounts().ProvisionTestAccounts(context.Background(), 1, testAccountHashes(t, 1), 2_000)
	if !errors.Is(err, ErrTestAccountsChanged) {
		t.Fatalf("ProvisionTestAccounts = %v, want ErrTestAccountsChanged", err)
	}
	if got := passwordHash(t, j, before[0].UserID); got != hash {
		t.Errorf("password hash changed by a refused batch")
	}
}

// TestProvisionTestAccountsDrawsAgainOnAnAddressCollision: an address a
// person's pending sign-up holds, or one the same batch just took, is drawn
// again, and the person's Account is left as it was.
func TestProvisionTestAccountsDrawsAgainOnAnAddressCollision(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	squat := registrationWrite(t, "flip-test-aaaaaa@example.com", "Person", 500)
	if _, err := j.Accounts().Register(ctx, squat); err != nil {
		t.Fatalf("Register: %v", err)
	}
	person := readAccountState(t, j, string(squat.UserID))
	drawSuffixes(t, "aaaaaa", "bbbbbb", "bbbbbb", "cccccc")

	got := provisionTestAccounts(t, j, 2, 1_000)
	emails := []string{got[0].Email, got[1].Email}
	slices.Sort(emails)
	if !slices.Equal(emails, []string{"flip-test-bbbbbb@example.com", "flip-test-cccccc@example.com"}) {
		t.Errorf("addresses = %v, want bbbbbb and cccccc after both collisions", emails)
	}
	if after := readAccountState(t, j, string(squat.UserID)); after != person {
		t.Errorf("person's Account changed: %+v, want %+v", after, person)
	}
}

// TestProvisionTestAccountsLeavesADisabledTestAccountAlone: a fresh password
// would not make it usable, so it is neither rotated nor counted toward count.
func TestProvisionTestAccountsLeavesADisabledTestAccountAlone(t *testing.T) {
	j := newTestJournal(t)
	disabled := provisionTestAccounts(t, j, 1, 1_000)[0]
	if _, err := j.db.Exec(`UPDATE users SET status = 'disabled' WHERE user_id = ?`, string(disabled.UserID)); err != nil {
		t.Fatal(err)
	}
	hash := passwordHash(t, j, disabled.UserID)

	got := provisionTestAccounts(t, j, 1, 2_000)
	if len(got) != 1 || !got[0].Created || got[0].UserID == disabled.UserID {
		t.Errorf("ProvisionTestAccounts = %+v, want one new Account beside the disabled %s", got, disabled.UserID)
	}
	if after := passwordHash(t, j, disabled.UserID); after != hash {
		t.Errorf("disabled Test Account's password hash changed")
	}
}

// TestEraseAccountRemovesATestAccountWithoutABillingObligation: deleting a
// Test Account leaves nothing for the Stripe cancellation sweep, and the next
// run replaces it.
func TestEraseAccountRemovesATestAccountWithoutABillingObligation(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	got := provisionTestAccounts(t, j, 1, 1_000)[0]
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
	if again := provisionTestAccounts(t, j, 1, 4_000); len(again) != 1 || !again[0].Created || again[0].UserID == got.UserID {
		t.Errorf("provision after erasure = %+v, want a new Account", again)
	}
}
