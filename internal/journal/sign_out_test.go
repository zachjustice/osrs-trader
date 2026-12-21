package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

const signOutFarFuture = int64(999_999_999_999)

// signOutScene is one Account holding every kind of access a sign-out must
// end, beside a second Account holding the same kinds, which must keep them.
type signOutScene struct {
	j                     *Journal
	caller, otherBrowser  string
	connected, rotated    IssuedPluginSession
	interruptedRequestID  string
	unredeemed            ApprovedPluginAuthorization
	reset, emailChange    IssuedAction
	bobBrowser            string
	bobPlugin             IssuedPluginSession
	bobReset              IssuedAction
	aliceDevices          int
	aliceRefreshDigests   int
	aliceBrowserRows      int
	alicePluginSessionRow int
}

func newSignOutScene(t *testing.T) signOutScene {
	t.Helper()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	verifiedPluginAccount(t, j, "bob")
	s := signOutScene{j: j}
	s.caller = seedSession(t, j, "alice", "alice-caller", 1, signOutFarFuture)
	s.otherBrowser = seedSession(t, j, "alice", "alice-other", 1, signOutFarFuture)
	s.bobBrowser = seedSession(t, j, "bob", "bob-browser", 1, signOutFarFuture)

	// A rotation whose answer the Plugin never received leaves a sealed,
	// recoverable result for the original request.
	s.connected = connectedPluginSession(t, j, 1_000)
	s.interruptedRequestID = newRequestID(t)
	rotated, err := refreshAt(j, s.connected.RefreshToken, s.interruptedRequestID, 1_500)
	if err != nil {
		t.Fatalf("rotation: %v", err)
	}
	s.rotated = rotated
	s.unredeemed = approvePluginRequest(t, j, testPluginRequestAt(t, j, nil, 1_600), 1_600)
	s.bobPlugin = otherRefreshFamily(t, j, "bob", "bob-device")

	s.reset = mustIssue(t, j.AccountActions(), NewAction{UserID: "alice", Purpose: auth.ActionResetPassword, NowMs: 1_700})
	s.emailChange = mustIssue(t, j.AccountActions(), NewAction{UserID: "alice", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "alice-next@example.com"), NowMs: 1_700})
	s.bobReset = mustIssue(t, j.AccountActions(), NewAction{UserID: "bob", Purpose: auth.ActionResetPassword, NowMs: 1_700})

	s.aliceDevices = refreshRows(t, j, `SELECT count(*) FROM plugin_devices WHERE user_id = 'alice' AND revoked_at_ms IS NULL`)
	s.aliceRefreshDigests = refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens WHERE user_id = 'alice'`)
	s.aliceBrowserRows = refreshRows(t, j, `SELECT count(*) FROM browser_sessions WHERE user_id = 'alice'`)
	s.alicePluginSessionRow = refreshRows(t, j, `SELECT count(*) FROM plugin_sessions WHERE user_id = 'alice'`)
	if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_recoveries WHERE user_id = 'alice'`); n != 1 {
		t.Fatalf("recoverable results before sign-out = %d, want 1", n)
	}
	return s
}

func (s signOutScene) signOut(nowMs int64) error {
	return s.j.Accounts().SignOutEverywhere(context.Background(), SignOut{
		UserID: "alice", BrowserSessionHash: s.caller, NowMs: nowMs,
	})
}

// assertAliceUntouched is the rollback check: every access path the scene
// gave alice still works exactly as before the refused sign-out.
func (s signOutScene) assertAliceUntouched(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for _, hash := range []string{s.caller, s.otherBrowser} {
		if got := sessionRevokedAtMs(t, s.j, hash); got.Valid {
			t.Errorf("Browser session %s revoked at %d by a sign-out that did not commit", hash, got.Int64)
		}
	}
	if _, err := s.j.PluginCredentials().Authenticate(ctx, string(s.rotated.AccessToken), 2_100); err != nil {
		t.Errorf("Plugin access after a refused sign-out = %v, want live", err)
	}
	if got := pluginAuthorizationStatus(t, s.j, s.unredeemed.RequestID); got != "approved" {
		t.Errorf("unredeemed code status = %q, want approved", got)
	}
	if n := refreshRows(t, s.j, `SELECT count(*) FROM plugin_refresh_recoveries WHERE user_id = 'alice'`); n != 1 {
		t.Errorf("recoverable results = %d, want 1", n)
	}
	if n := refreshRows(t, s.j, `SELECT count(*) FROM account_actions WHERE user_id = 'alice' AND consumed_at_ms IS NULL AND expires_at_ms > 2_100`); n != 2 {
		t.Errorf("live Account actions = %d, want 2", n)
	}
	if got := countEventsOfType(t, s.j, string(EventTypeAccountSignedOut)); got != 0 {
		t.Errorf("sign-out events = %d, want 0", got)
	}
}

func TestSignOutEverywhereEndsEveryAccessPathOfOnlyThatAccount(t *testing.T) {
	s := newSignOutScene(t)
	const nowMs = int64(2_000)
	if err := s.signOut(nowMs); err != nil {
		t.Fatalf("SignOutEverywhere: %v", err)
	}

	s.assertAccessRetired(t, nowMs)

	var actor, subject, metadata string
	if err := s.j.db.QueryRow(`SELECT actor_user_id, subject_user_id, metadata_json FROM security_events WHERE event_type = ?`,
		string(EventTypeAccountSignedOut)).Scan(&actor, &subject, &metadata); err != nil {
		t.Fatalf("read sign-out event: %v", err)
	}
	var event lifecycleMetadata
	if err := json.Unmarshal([]byte(metadata), &event); err != nil {
		t.Fatalf("decode event metadata: %v", err)
	}
	want := []CredentialFamily{FamilyBrowserSession, FamilyPluginSession, FamilyPluginAuthorization}
	if actor != "alice" || subject != "alice" || !slices.Equal(event.RevokedFamilies, want) {
		t.Errorf("event = actor %q subject %q families %v, want alice alice %v", actor, subject, event.RevokedFamilies, want)
	}
}

func (s signOutScene) assertAccessRetired(t *testing.T, nowMs int64) {
	t.Helper()
	ctx := t.Context()
	for _, hash := range []string{s.caller, s.otherBrowser} {
		if got := sessionRevokedAtMs(t, s.j, hash); !got.Valid || got.Int64 != nowMs {
			t.Errorf("Browser session %s revoked_at_ms = %v, want %d", hash, got, nowMs)
		}
	}
	for _, access := range []auth.PluginAccessToken{s.connected.AccessToken, s.rotated.AccessToken} {
		if _, err := s.j.PluginCredentials().Authenticate(ctx, string(access), nowMs+1); !errors.Is(err, ErrInvalidPluginAccessToken) {
			t.Errorf("Plugin access after sign-out = %v, want refused", err)
		}
	}
	if _, err := refreshAt(s.j, s.rotated.RefreshToken, newRequestID(t), nowMs+1); !errors.Is(err, ErrInvalidPluginRefresh) {
		t.Errorf("refresh after sign-out = %v, want invalid grant", err)
	}
	if _, err := refreshAt(s.j, s.connected.RefreshToken, s.interruptedRequestID, nowMs+2); !errors.Is(err, ErrInvalidPluginRefresh) {
		t.Errorf("interrupted-refresh recovery after sign-out = %v, want invalid grant", err)
	}
	if n := refreshRows(t, s.j, `SELECT count(*) FROM plugin_refresh_recoveries WHERE user_id = 'alice'`); n != 0 {
		t.Errorf("recoverable results after sign-out = %d, want 0", n)
	}
	if _, err := s.j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(s.unredeemed, nowMs+3)); !errors.Is(err, ErrInvalidPluginCode) {
		t.Errorf("unredeemed code after sign-out = %v, want invalid code", err)
	}
	for _, action := range []IssuedAction{s.reset, s.emailChange} {
		if _, err := s.j.AccountActions().Redeem(ctx, action.Purpose, string(action.Token), nowMs+4, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
			t.Errorf("%s action after sign-out = %v, want ErrInvalidAction", action.Purpose, err)
		}
	}

	// Another Account keeps every kind of access.
	if got := sessionRevokedAtMs(t, s.j, s.bobBrowser); got.Valid {
		t.Errorf("another Account's Browser session revoked at %d", got.Int64)
	}
	if _, err := s.j.PluginCredentials().Authenticate(ctx, string(s.bobPlugin.AccessToken), nowMs+5); err != nil {
		t.Errorf("another Account's Plugin access = %v, want live", err)
	}
	if _, err := refreshAt(s.j, s.bobPlugin.RefreshToken, newRequestID(t), nowMs+6); err != nil {
		t.Errorf("another Account's refresh = %v, want rotation", err)
	}
	if _, err := s.j.AccountActions().Redeem(ctx, s.bobReset.Purpose, string(s.bobReset.Token), nowMs+7, ConsumeOnly{}); err != nil {
		t.Errorf("another Account's action = %v, want redeemable", err)
	}

	// Records and provenance stay: rows are tombstoned, never deleted, and
	// Linked devices remain linked so a later Connect can name them.
	for query, want := range map[string]int{
		`SELECT count(*) FROM plugin_devices WHERE user_id = 'alice' AND revoked_at_ms IS NULL`: s.aliceDevices,
		`SELECT count(*) FROM plugin_refresh_tokens WHERE user_id = 'alice'`:                    s.aliceRefreshDigests,
		`SELECT count(*) FROM browser_sessions WHERE user_id = 'alice'`:                         s.aliceBrowserRows,
		`SELECT count(*) FROM plugin_sessions WHERE user_id = 'alice'`:                          s.alicePluginSessionRow,
	} {
		if got := refreshRows(t, s.j, query); got != want {
			t.Errorf("%s = %d, want %d", query, got, want)
		}
	}
}

func TestSignOutEverywhereServesAPendingAccount(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	seedUser(t, j, "pending", "pending@example.com", "Pending", "pending", "user", 1)
	caller := seedSession(t, j, "pending", "pending-caller", 1, signOutFarFuture)
	other := seedSession(t, j, "pending", "pending-other", 1, signOutFarFuture)
	verification := mustIssue(t, j.AccountActions(), NewAction{UserID: "pending", Purpose: auth.ActionVerifyEmail,
		Target: verifyTarget(t, "pending@example.com"), NowMs: 1})

	if err := j.Accounts().SignOutEverywhere(ctx, SignOut{UserID: "pending", BrowserSessionHash: caller, NowMs: 2_000}); err != nil {
		t.Fatalf("SignOutEverywhere for a pending Account: %v", err)
	}
	for _, hash := range []string{caller, other} {
		if got := sessionRevokedAtMs(t, j, hash); !got.Valid {
			t.Errorf("pending Account's session %s survived sign-out", hash)
		}
	}
	if _, err := j.AccountActions().Redeem(ctx, verification.Purpose, string(verification.Token), 2_001, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
		t.Errorf("verification link after sign-out = %v, want ErrInvalidAction", err)
	}
}

// TestSignOutEverywhereRequiresTheAskingSessionToBeLive: only a session that
// is still the Account's live credential under the write lock can end the
// others, so a request admitted before another revocation cannot sign out
// what was created after it.
func TestSignOutEverywhereRequiresTheAskingSessionToBeLive(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, s signOutScene) SignOut
	}{
		{"revoked", func(t *testing.T, s signOutScene) SignOut {
			if err := s.j.Sessions().Revoke(context.Background(), "alice-stale", 1_800); err != nil {
				t.Fatal(err)
			}
			return SignOut{UserID: "alice", BrowserSessionHash: "alice-stale", NowMs: 2_000}
		}},
		{"expired", func(t *testing.T, s signOutScene) SignOut {
			return SignOut{UserID: "alice", BrowserSessionHash: "alice-stale", NowMs: signOutFarFuture}
		}},
		{"another Account's", func(t *testing.T, s signOutScene) SignOut {
			return SignOut{UserID: "alice", BrowserSessionHash: s.bobBrowser, NowMs: 2_000}
		}},
		{"unknown", func(t *testing.T, s signOutScene) SignOut {
			return SignOut{UserID: "alice", BrowserSessionHash: "", NowMs: 2_000}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSignOutScene(t)
			seedSession(t, s.j, "alice", "alice-stale", 1, signOutFarFuture)
			req := tc.setup(t, s)
			if err := s.j.Accounts().SignOutEverywhere(context.Background(), req); !errors.Is(err, ErrSessionRevoked) {
				t.Fatalf("SignOutEverywhere = %v, want ErrSessionRevoked", err)
			}
			s.assertAliceUntouched(t)
			if got := sessionRevokedAtMs(t, s.j, s.bobBrowser); got.Valid {
				t.Errorf("another Account's session revoked at %d", got.Int64)
			}
		})
	}
}

func TestSignOutEverywhereRollsBackOnAnyFailure(t *testing.T) {
	t.Run("a revoker after the Browser family", func(t *testing.T) {
		s := newSignOutScene(t)
		injected := errors.New("injected revoker failure")
		useCredentialFamilyRevokers(t, browserSessionFamily{}, pluginSessionFamily{}, failingFamily{err: injected})
		if err := s.signOut(2_000); !errors.Is(err, injected) {
			t.Fatalf("SignOutEverywhere = %v, want the injected failure", err)
		}
		s.assertAliceUntouched(t)
	})
	t.Run("the audit event", func(t *testing.T) {
		s := newSignOutScene(t)
		if _, err := s.j.db.Exec(`CREATE TRIGGER fail_sign_out BEFORE INSERT ON security_events
			WHEN NEW.event_type = 'account.signed_out_everywhere'
			BEGIN SELECT RAISE(ABORT, 'injected audit failure'); END`); err != nil {
			t.Fatal(err)
		}
		if err := s.signOut(2_000); err == nil {
			t.Fatal("SignOutEverywhere with a failing audit write succeeded")
		}
		s.assertAliceUntouched(t)
	})
}

// TestSignOutEverywhereSerializesWithConcurrentIssuance races the sign-out
// against every operation that issues Plugin access -- an approval by the
// signing-out Browser session, a code exchange and a refresh -- on separate
// connections. Whichever commits first, nothing any of them returned works
// afterwards, and no live credential is left behind.
func TestSignOutEverywhereSerializesWithConcurrentIssuance(t *testing.T) {
	ctx := context.Background()
	for round := 0; round < 10; round++ {
		s := newSignOutScene(t)
		other, err := Open(s.j.JournalPath)
		if err != nil {
			t.Fatal(err)
		}
		pending := testPluginRequestAt(t, s.j, nil, 1_900)
		start := make(chan struct{})
		var wg sync.WaitGroup
		var signOutErr, approveErr, exchangeErr, refreshErr error
		var approved ApprovedPluginAuthorization
		var exchanged, refreshed IssuedPluginSession
		wg.Add(4)
		go func() {
			defer wg.Done()
			<-start
			signOutErr = s.signOut(2_000)
		}()
		go func() {
			defer wg.Done()
			<-start
			approved, approveErr = other.PluginAuthorizations().Approve(ctx, ApprovePluginAuthorization{
				RequestID: pending.RequestID, Principal: auth.Principal{UserID: "alice"},
				BrowserSessionHash: s.caller, NowMs: 2_000})
		}()
		go func() {
			defer wg.Done()
			<-start
			exchanged, exchangeErr = other.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(s.unredeemed, 2_000))
		}()
		go func() {
			defer wg.Done()
			<-start
			refreshed, refreshErr = other.PluginCredentials().Refresh(ctx, RefreshPluginSession{
				RefreshToken: string(s.rotated.RefreshToken), RequestID: newRequestID(t),
				ClientID: PluginClientID, NowMs: 2_000, Keys: testRecoveryKeys})
		}()
		close(start)
		wg.Wait()
		other.Close()

		if signOutErr != nil {
			t.Fatalf("round %d: SignOutEverywhere: %v", round, signOutErr)
		}
		if approveErr != nil && !errors.Is(approveErr, ErrSessionRevoked) {
			t.Fatalf("round %d: Approve: %v", round, approveErr)
		}
		if exchangeErr != nil && !errors.Is(exchangeErr, ErrInvalidPluginCode) {
			t.Fatalf("round %d: ExchangeCode: %v", round, exchangeErr)
		}
		if refreshErr != nil && !errors.Is(refreshErr, ErrInvalidPluginRefresh) {
			t.Fatalf("round %d: Refresh: %v", round, refreshErr)
		}
		if approved.Code != "" {
			if _, err := s.j.PluginCredentials().ExchangeCode(ctx, RedeemPluginCode{Code: string(approved.Code),
				ClientID: PluginClientID, RedirectURI: approved.RedirectURI, Scope: approved.Scope,
				CodeVerifier: testVerifier, NowMs: 2_001}); !errors.Is(err, ErrInvalidPluginCode) {
				t.Fatalf("round %d: a code approved around the sign-out = %v, want invalid", round, err)
			}
		}
		for _, issued := range []IssuedPluginSession{exchanged, refreshed} {
			if issued.AccessToken != "" {
				if _, err := s.j.PluginCredentials().Authenticate(ctx, string(issued.AccessToken), 2_001); !errors.Is(err, ErrInvalidPluginAccessToken) {
					t.Fatalf("round %d: access issued around the sign-out = %v, want refused", round, err)
				}
			}
			if issued.RefreshToken != "" {
				if _, err := refreshAt(s.j, issued.RefreshToken, newRequestID(t), 2_002); !errors.Is(err, ErrInvalidPluginRefresh) {
					t.Fatalf("round %d: refresh issued around the sign-out = %v, want refused", round, err)
				}
			}
		}
		for query, want := range map[string]int{
			`SELECT count(*) FROM plugin_sessions WHERE user_id = 'alice' AND revoked_at_ms IS NULL`:                            0,
			`SELECT count(*) FROM plugin_authorizations WHERE user_id = 'alice' AND status = 'approved'`:                        0,
			`SELECT count(*) FROM browser_sessions WHERE user_id = 'alice' AND revoked_at_ms IS NULL`:                           0,
			`SELECT count(*) FROM plugin_refresh_recoveries WHERE user_id = 'alice'`:                                            0,
			`SELECT count(*) FROM plugin_sessions WHERE user_id = 'bob' AND revoked_at_ms IS NULL`:                              1,
			`SELECT count(*) FROM browser_sessions WHERE user_id = 'bob' AND revoked_at_ms IS NULL`:                             1,
			`SELECT count(*) FROM account_actions WHERE user_id = 'alice' AND consumed_at_ms IS NULL AND expires_at_ms > 2_001`: 0,
		} {
			if got := refreshRows(t, s.j, query); got != want {
				t.Fatalf("round %d: %s = %d, want %d", round, query, got, want)
			}
		}
	}
}

// TestApprovalRequiresTheApprovingBrowserSessionToBeLive: the approval
// handler authenticated its session before Approve took the write lock, so
// Approve checks again; a session revoked in between issues nothing.
func TestApprovalRequiresTheApprovingBrowserSessionToBeLive(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		hash func(t *testing.T, j *Journal) string
	}{
		{"revoked", func(t *testing.T, j *Journal) string {
			hash := seedSession(t, j, "alice", "alice-revoked", 1, signOutFarFuture)
			if err := j.Sessions().Revoke(ctx, hash, 1_500); err != nil {
				t.Fatal(err)
			}
			return hash
		}},
		{"expired", func(t *testing.T, j *Journal) string {
			return seedSession(t, j, "alice", "alice-expired", 1, 2_000)
		}},
		{"another Account's", func(t *testing.T, j *Journal) string {
			verifiedPluginAccount(t, j, "bob")
			return seedSession(t, j, "bob", "bob-session", 1, signOutFarFuture)
		}},
		{"absent", func(*testing.T, *Journal) string { return "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := newTestJournal(t)
			verifiedPluginAccount(t, j, "alice")
			request := testPluginRequest(t, j, nil)
			approved, err := j.PluginAuthorizations().Approve(ctx, ApprovePluginAuthorization{
				RequestID: request.RequestID, Principal: auth.Principal{UserID: "alice"},
				BrowserSessionHash: tc.hash(t, j), NowMs: 2_000})
			if !errors.Is(err, ErrSessionRevoked) || approved.Code != "" {
				t.Fatalf("Approve = %v with code %q, want ErrSessionRevoked and no code", err, approved.Code)
			}
			if got := pluginAuthorizationStatus(t, j, request.RequestID); got != "pending" {
				t.Errorf("request status = %q, want pending", got)
			}
			var devices int
			if err := j.db.QueryRow(`SELECT count(*) FROM plugin_devices`).Scan(&devices); err != nil && !errors.Is(err, sql.ErrNoRows) {
				t.Fatal(err)
			}
			if devices != 0 {
				t.Errorf("devices = %d, want none created", devices)
			}
		})
	}
}
