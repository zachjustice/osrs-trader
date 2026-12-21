package journal

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

const testVerifier = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._~"

func testChallenge() string {
	sum := sha256.Sum256([]byte(testVerifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func testPluginRequest(t *testing.T, j *Journal, hint *string) PluginAuthorization {
	t.Helper()
	return testPluginRequestAt(t, j, hint, 1_000)
}

func testPluginRequestAt(t *testing.T, j *Journal, hint *string, nowMs int64) PluginAuthorization {
	t.Helper()
	request, err := j.PluginAuthorizations().Create(context.Background(), NewPluginAuthorization{
		ClientID: PluginClientID, RedirectURI: "http://127.0.0.1:49152/callback",
		CodeChallenge: testChallenge(), Scope: PluginDefaultScope,
		State:      "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_",
		DeviceName: "RuneLite desktop", RequestedDeviceID: hint, NowMs: nowMs,
	})
	if err != nil {
		t.Fatalf("Create authorization: %v", err)
	}
	return request
}

// pluginAuthorizationStatus returns the stored status of one request, or ""
// when no row for it exists at all. The two are different outcomes for the
// expiry collection below: a discarded request has no row, while a decided
// one keeps its row and its status.
func pluginAuthorizationStatus(t *testing.T, j *Journal, requestID string) string {
	t.Helper()
	var status string
	err := j.db.QueryRow(`SELECT status FROM plugin_authorizations WHERE request_id = ?`, requestID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return status
}

// TestCreateDiscardsRowsOnlyOnceBothTheRequestAndAnyCodeHaveExpired pins the
// shared retention predicate: request_expires_at_ms <= now AND
// (code_expires_at_ms IS NULL OR code_expires_at_ms <= now). A pending or
// denied row never has a code, so it is eligible the moment its own 30-minute
// request window closes -- the exact complement of what
// readPluginAuthorization admits, and by construction neither carries a
// user_id, device, or (for pending) a decision to lose. An approved row keeps
// its code_expires_at_ms and is NOT eligible merely because its request
// expired: approving it late enough that its own two-minute code outlives the
// request window proves the row survives that request's expiry, exactly
// until its own code expiry passes too.
func TestCreateDiscardsRowsOnlyOnceBothTheRequestAndAnyCodeHaveExpired(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")

	expiredPending := testPluginRequestAt(t, j, nil, 1_000)
	denied := testPluginRequestAt(t, j, nil, 1_000)
	if err := j.PluginAuthorizations().Deny(ctx, DenyPluginAuthorization{
		RequestID: denied.RequestID, Principal: auth.Principal{UserID: "alice"}, NowMs: 1_500,
	}); err != nil {
		t.Fatalf("Deny: %v", err)
	}
	// Approved just before its request expires, so its two-minute code
	// outlives that request window.
	approvedRequest := testPluginRequestAt(t, j, nil, 1_000)
	decidedAt := approvedRequest.RequestExpiresAtMs - 1
	approved := approvePluginRequest(t, j, approvedRequest, decidedAt)
	if expiredPending.RequestExpiresAtMs != 1_000+pluginRequestTTL {
		t.Fatalf("request expiry = %d, want %d", expiredPending.RequestExpiresAtMs, 1_000+pluginRequestTTL)
	}
	if approved.CodeExpiresAtMs == nil || *approved.CodeExpiresAtMs <= expiredPending.RequestExpiresAtMs {
		t.Fatalf("code expiry = %v, want it after the shared request expiry %d", approved.CodeExpiresAtMs, expiredPending.RequestExpiresAtMs)
	}

	// One millisecond before the pending/denied rows' shared request expiry:
	// nothing is collected, because this is still a moment at which Lookup
	// would admit the pending row.
	live := testPluginRequestAt(t, j, nil, expiredPending.RequestExpiresAtMs-1)
	if got := pluginAuthorizationStatus(t, j, expiredPending.RequestID); got != "pending" {
		t.Fatalf("status one ms before expiry = %q, want pending: an admissible request must not be discarded", got)
	}

	// Exactly at the request expiry: the pending and denied rows have no code
	// to wait on, so both are unreachable and go. The approved row's own code
	// has not expired yet, so it must survive this moment even though its
	// request has.
	atRequestExpiry := testPluginRequestAt(t, j, nil, expiredPending.RequestExpiresAtMs)
	if got := pluginAuthorizationStatus(t, j, expiredPending.RequestID); got != "" {
		t.Errorf("expired pending request status = %q, want no row at all", got)
	}
	if got := pluginAuthorizationStatus(t, j, denied.RequestID); got != "" {
		t.Errorf("expired denied request status = %q, want no row at all: a denied row is unowned and has no code to wait on", got)
	}
	if got := pluginAuthorizationStatus(t, j, approved.RequestID); got != "approved" {
		t.Errorf("approved request status at its request expiry = %q, want approved: its own code has not expired yet", got)
	}
	if _, err := j.PluginAuthorizations().Lookup(ctx, expiredPending.RequestID, expiredPending.RequestExpiresAtMs); !errors.Is(err, ErrPluginAuthorizationClosed) {
		t.Errorf("Lookup of a discarded request = %v, want closed", err)
	}

	// One millisecond before the approved row's own code expiry: still kept.
	before := testPluginRequestAt(t, j, nil, *approved.CodeExpiresAtMs-1)
	if got := pluginAuthorizationStatus(t, j, approved.RequestID); got != "approved" {
		t.Fatalf("approved status one ms before code expiry = %q, want approved", got)
	}

	// Exactly at the approved row's own code expiry: both deadlines have now
	// passed, so it goes too.
	testPluginRequestAt(t, j, nil, *approved.CodeExpiresAtMs)
	if got := pluginAuthorizationStatus(t, j, approved.RequestID); got != "" {
		t.Errorf("approved request status at code expiry = %q, want no row at all", got)
	}

	for _, kept := range []struct {
		name       string
		requestID  string
		wantStatus string
	}{
		{"unexpired pending", live.RequestID, "pending"},
		{"the request that swept the request-expiry boundary", atRequestExpiry.RequestID, "pending"},
		{"the request one ms before the code-expiry boundary", before.RequestID, "pending"},
	} {
		if got := pluginAuthorizationStatus(t, j, kept.requestID); got != kept.wantStatus {
			t.Errorf("%s request status = %q, want %q", kept.name, got, kept.wantStatus)
		}
	}
}

// TestCreateKeepsAnApprovedCodeThatExpiredBeforeItsRequestDid is the
// complementary boundary: an approval made SOON after the request was
// created has a code_expires_at_ms well before request_expires_at_ms, so the
// code half of the predicate is satisfied first. The row must still survive
// until the REQUEST also expires -- the predicate requires both, not either.
func TestCreateKeepsAnApprovedCodeThatExpiredBeforeItsRequestDid(t *testing.T) {
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	request := testPluginRequestAt(t, j, nil, 1_000)
	approved := approvePluginRequest(t, j, request, 2_000)
	if approved.CodeExpiresAtMs == nil || *approved.CodeExpiresAtMs >= request.RequestExpiresAtMs {
		t.Fatalf("code expiry = %v, want it well before the request expiry %d", approved.CodeExpiresAtMs, request.RequestExpiresAtMs)
	}

	// The code has already expired, but the request has not: the row must
	// still be present.
	testPluginRequestAt(t, j, nil, *approved.CodeExpiresAtMs)
	if got := pluginAuthorizationStatus(t, j, approved.RequestID); got != "approved" {
		t.Fatalf("approved status after code expiry alone = %q, want approved: the request has not expired", got)
	}

	// Now the request has also expired: both conditions hold, so it goes.
	testPluginRequestAt(t, j, nil, request.RequestExpiresAtMs)
	if got := pluginAuthorizationStatus(t, j, approved.RequestID); got != "" {
		t.Errorf("approved status once both have expired = %q, want no row at all", got)
	}
}

// TestCreateKeepsAConsumedCodeUntilItsOwnExpiry proves consuming a code early
// does not shorten its retention: a consumed row is kept exactly as long as
// an unconsumed approved one would have been, which is what lets it stay
// identifiable for replay handling during that same window.
func TestCreateKeepsAConsumedCodeUntilItsOwnExpiry(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	request := testPluginRequestAt(t, j, nil, 1_000)
	decidedAt := request.RequestExpiresAtMs - 1
	approved := approvePluginRequest(t, j, request, decidedAt)
	if _, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(approved, decidedAt+1)); err != nil {
		t.Fatalf("ExchangeCode: %v", err)
	}
	if got := pluginAuthorizationStatus(t, j, approved.RequestID); got != "consumed" {
		t.Fatalf("status after exchange = %q, want consumed", got)
	}
	codeExpiry := *approved.CodeExpiresAtMs
	if codeExpiry <= request.RequestExpiresAtMs {
		t.Fatalf("test setup: code expiry %d must outlive request expiry %d", codeExpiry, request.RequestExpiresAtMs)
	}

	testPluginRequestAt(t, j, nil, codeExpiry-1)
	if got := pluginAuthorizationStatus(t, j, approved.RequestID); got != "consumed" {
		t.Fatalf("consumed status one ms before its own expiry = %q, want consumed", got)
	}

	testPluginRequestAt(t, j, nil, codeExpiry)
	if got := pluginAuthorizationStatus(t, j, approved.RequestID); got != "" {
		t.Errorf("consumed status at its own expiry = %q, want no row at all", got)
	}
}

// TestCreateKeepsARevokedCodeUntilItsOwnExpiry covers the fifth status:
// device reauthorization revokes an earlier approved code (see
// TestPKCEHintRestorationRevokesEarlierCodeAtomically) without touching its
// code_expires_at_ms, so a revoked row is retained on exactly the same
// boundary an approved one would have been.
func TestCreateKeepsARevokedCodeUntilItsOwnExpiry(t *testing.T) {
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	request := testPluginRequestAt(t, j, nil, 1_000)
	decidedAt := request.RequestExpiresAtMs - 1
	original := approvePluginRequest(t, j, request, decidedAt)

	hint := original.DeviceID
	reauth := testPluginRequestAt(t, j, &hint, decidedAt+1)
	approvePluginRequest(t, j, reauth, decidedAt+2)
	if got := pluginAuthorizationStatus(t, j, original.RequestID); got != "revoked" {
		t.Fatalf("status after reauthorization = %q, want revoked", got)
	}
	codeExpiry := *original.CodeExpiresAtMs
	if codeExpiry <= request.RequestExpiresAtMs {
		t.Fatalf("test setup: code expiry %d must outlive request expiry %d", codeExpiry, request.RequestExpiresAtMs)
	}

	testPluginRequestAt(t, j, nil, codeExpiry-1)
	if got := pluginAuthorizationStatus(t, j, original.RequestID); got != "revoked" {
		t.Fatalf("revoked status one ms before its own expiry = %q, want revoked", got)
	}

	testPluginRequestAt(t, j, nil, codeExpiry)
	if got := pluginAuthorizationStatus(t, j, original.RequestID); got != "" {
		t.Errorf("revoked status at its own expiry = %q, want no row at all", got)
	}
}

// TestCreateDrainsABacklogLargerThanOneCleanupBatchAcrossCalls proves the
// per-call cleanup is bounded: a backlog of more than
// pluginAuthorizationCleanupBatch eligible rows drains gradually across
// several Create calls rather than costing one unbounded delete, and every
// newly created row survives the very cleanup pass that ran just before it
// was inserted.
func TestCreateDrainsABacklogLargerThanOneCleanupBatchAcrossCalls(t *testing.T) {
	j := newTestJournal(t)

	const backlogSize = pluginAuthorizationCleanupBatch + 50
	for i := 0; i < backlogSize; i++ {
		testPluginRequestAt(t, j, nil, 1_000)
	}
	countRows := func() int {
		t.Helper()
		var n int
		if err := j.db.QueryRow(`SELECT count(*) FROM plugin_authorizations`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := countRows(); got != backlogSize {
		t.Fatalf("rows before expiry = %d, want %d", got, backlogSize)
	}

	requestExpiry := int64(1_000 + pluginRequestTTL)
	first := testPluginRequestAt(t, j, nil, requestExpiry)
	if got, want := countRows(), backlogSize-pluginAuthorizationCleanupBatch+1; got != want {
		t.Fatalf("rows after first drain = %d, want %d (backlog minus one batch, plus this call's own row)", got, want)
	}
	if got := pluginAuthorizationStatus(t, j, first.RequestID); got != "pending" {
		t.Fatalf("row created by the first drain = %q, want pending: it must not sweep itself", got)
	}

	testPluginRequestAt(t, j, nil, requestExpiry)
	if got := countRows(); got != 2 {
		t.Fatalf("rows after second drain = %d, want 2: the remaining backlog is gone, leaving only the last two calls' own rows", got)
	}

	testPluginRequestAt(t, j, nil, requestExpiry)
	if got := countRows(); got != 3 {
		t.Fatalf("rows once the backlog is fully drained = %d, want 3: nothing left to collect", got)
	}
}

// TestCreateCollectsExpiredRequestsWithoutAnOwnersAccount proves the
// collection is genuinely unowned work: it runs on a journal that holds no
// Account at all, which is the state the public endpoint's very first caller
// finds, and it never touches a row belonging to anyone.
func TestCreateCollectsExpiredRequestsWithoutAnOwnersAccount(t *testing.T) {
	j := newTestJournal(t)
	first := testPluginRequestAt(t, j, nil, 1_000)
	testPluginRequestAt(t, j, nil, first.RequestExpiresAtMs)
	var count int
	if err := j.db.QueryRow(`SELECT count(*) FROM plugin_authorizations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("plugin_authorizations rows = %d, want 1: the expired request must be gone", count)
	}
}

func TestPKCEApprovalAndSingleUseExchange(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	if _, err := j.db.Exec(`UPDATE users SET email_verified_at_ms = 1 WHERE user_id = 'alice'`); err != nil {
		t.Fatal(err)
	}
	request := testPluginRequest(t, j, nil)
	approved, err := j.PluginAuthorizations().Approve(ctx, ApprovePluginAuthorization{
		RequestID: request.RequestID, Principal: auth.Principal{UserID: "alice"}, BrowserSessionHash: approverSession(t, j, "alice"), NowMs: 2_000,
	})
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if approved.DeviceID == "" || approved.Code == "" || approved.CodeExpiresAtMs == nil || *approved.CodeExpiresAtMs != 122_000 {
		t.Fatalf("approval = %+v", approved.PluginAuthorization)
	}
	credential, err := j.PluginCredentials().ExchangeCode(ctx, RedeemPluginCode{
		Code: string(approved.Code), ClientID: PluginClientID,
		RedirectURI: request.RedirectURI, Scope: request.Scope,
		CodeVerifier: testVerifier, NowMs: 3_000,
	})
	if err != nil {
		t.Fatalf("ExchangeCode: %v", err)
	}
	if credential.AccessToken == "" || credential.AccessExpiresAtMs != 3_603_000 ||
		credential.Session.ExpiresAtMs != 3_000+30*24*60*60*1000 || credential.Session.DeviceID != approved.DeviceID {
		t.Fatalf("credential/session mismatch: %+v", credential.Session)
	}
	if _, err := j.PluginCredentials().ExchangeCode(ctx, RedeemPluginCode{
		Code: string(approved.Code), ClientID: PluginClientID,
		RedirectURI: request.RedirectURI, Scope: request.Scope,
		CodeVerifier: testVerifier, NowMs: 3_001,
	}); !errors.Is(err, ErrInvalidPluginCode) {
		t.Fatalf("replay = %v, want invalid code", err)
	}
	for _, table := range []string{"plugin_sessions", "plugin_access_tokens"} {
		var count int
		if err := j.db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s count = %d, %v", table, count, err)
		}
	}
}

func TestPluginApprovalReservesSharedSessionCapacity(t *testing.T) {
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	for i := 0; i < MaxActiveSessionsPerAccount-1; i++ {
		if _, err := j.db.Exec(`INSERT INTO browser_sessions
			(token_hash, session_id, user_id, data, created_at_ms, last_seen_at_ms, expires_at_ms, authenticated_at_ms, user_agent_label)
			VALUES (?, ?, 'alice', X'00', 1, 1, 9999999, 1, 'test')`, fmt.Sprint("hash", i), fmt.Sprint("session", i)); err != nil {
			t.Fatal(err)
		}
	}
	first := testPluginRequest(t, j, nil)
	approved, err := j.PluginAuthorizations().Approve(context.Background(), ApprovePluginAuthorization{
		RequestID: first.RequestID, Principal: auth.Principal{UserID: "alice"}, BrowserSessionHash: "hash0", NowMs: 2_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if used, err := countSessionCapacity(context.Background(), j.db, "alice", 2_000); err != nil || used != MaxActiveSessionsPerAccount {
		t.Fatalf("login capacity with unexchanged code = %d, %v, want full", used, err)
	}
	second := testPluginRequest(t, j, nil)
	if _, err := j.PluginAuthorizations().Approve(context.Background(), ApprovePluginAuthorization{
		RequestID: second.RequestID, Principal: auth.Principal{UserID: "alice"}, BrowserSessionHash: "hash0", NowMs: 2_000,
	}); !errors.Is(err, ErrSessionLimitReached) {
		t.Fatalf("second approval = %v, want capacity refusal", err)
	}
	if got := pluginAuthorizationStatus(t, j, second.RequestID); got != "pending" {
		t.Fatalf("losing request status = %s", got)
	}
	if _, err := j.PluginCredentials().ExchangeCode(context.Background(), redeemPluginRequest(approved, 3_000)); err != nil {
		t.Fatalf("exchange reserved code: %v", err)
	}
	if used, err := countSessionCapacity(context.Background(), j.db, "alice", 3_000); err != nil || used != MaxActiveSessionsPerAccount {
		t.Fatalf("login capacity after exchange = %d, %v, want full", used, err)
	}
}

func verifiedPluginAccount(t *testing.T, j *Journal, userID string) {
	t.Helper()
	newTestAccount(t, j, userID)
	if _, err := j.db.Exec(`UPDATE users SET email_verified_at_ms = 1 WHERE user_id = ?`, userID); err != nil {
		t.Fatal(err)
	}
}

// approverSession returns the token hash of a live Browser session for
// userID to approve with, committing one only when none is live, so repeated
// approvals do not each spend a slot of the shared session capacity.
func approverSession(t *testing.T, j *Journal, userID auth.UserID) string {
	t.Helper()
	var hash string
	err := j.db.QueryRow(`SELECT token_hash FROM browser_sessions
		WHERE user_id = ? AND token_hash LIKE 'approver-%' AND revoked_at_ms IS NULL
		ORDER BY created_at_ms DESC LIMIT 1`, string(userID)).Scan(&hash)
	if err == nil {
		return hash
	}
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("find approver session: %v", err)
	}
	var n int
	if err := j.db.QueryRow(`SELECT count(*) FROM browser_sessions WHERE token_hash LIKE 'approver-%'`).Scan(&n); err != nil {
		t.Fatalf("count approver sessions: %v", err)
	}
	return seedSession(t, j, userID, fmt.Sprintf("approver-%s-%d", userID, n), 1, 999_999_999_999)
}

func approvePluginRequest(t *testing.T, j *Journal, request PluginAuthorization, nowMs int64) ApprovedPluginAuthorization {
	t.Helper()
	a, err := j.PluginAuthorizations().Approve(context.Background(), ApprovePluginAuthorization{
		RequestID: request.RequestID, Principal: auth.Principal{UserID: "alice"}, BrowserSessionHash: approverSession(t, j, "alice"), NowMs: nowMs,
	})
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	return a
}

func redeemPluginRequest(a ApprovedPluginAuthorization, nowMs int64) RedeemPluginCode {
	return RedeemPluginCode{Code: string(a.Code), ClientID: PluginClientID,
		RedirectURI: a.RedirectURI, Scope: a.Scope, CodeVerifier: testVerifier, NowMs: nowMs}
}

func TestPKCEExpiryAndExactBindings(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	r := testPluginRequest(t, j, nil)
	if r.RequestExpiresAtMs != 1_801_000 {
		t.Fatalf("request expiry = %d", r.RequestExpiresAtMs)
	}
	if _, err := j.PluginAuthorizations().Approve(ctx, ApprovePluginAuthorization{
		RequestID: r.RequestID, Principal: auth.Principal{UserID: "alice"}, BrowserSessionHash: approverSession(t, j, "alice"), NowMs: r.RequestExpiresAtMs,
	}); !errors.Is(err, ErrPluginAuthorizationClosed) {
		t.Fatalf("approval at expiry = %v", err)
	}
	a := approvePluginRequest(t, j, r, r.RequestExpiresAtMs-1)
	base := redeemPluginRequest(a, *a.CodeExpiresAtMs-1)
	for name, mutate := range map[string]func(*RedeemPluginCode){
		"wrong redirect": func(x *RedeemPluginCode) { x.RedirectURI += "/" },
		"wrong client":   func(x *RedeemPluginCode) { x.ClientID = "other" },
		"wrong scope":    func(x *RedeemPluginCode) { x.Scope = "offers:write" },
		"wrong verifier": func(x *RedeemPluginCode) { x.CodeVerifier = strings.Repeat("z", 43) },
		"exact expiry":   func(x *RedeemPluginCode) { x.NowMs = *a.CodeExpiresAtMs },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := base
			mutate(&candidate)
			if _, err := j.PluginCredentials().ExchangeCode(ctx, candidate); !errors.Is(err, ErrInvalidPluginCode) {
				t.Fatalf("exchange = %v", err)
			}
		})
	}
	// Approval near the request deadline still grants a full two-minute code.
	if _, err := j.PluginCredentials().ExchangeCode(ctx, base); err != nil {
		t.Fatalf("valid code before its own expiry: %v", err)
	}
}

func TestPKCEDeviceHintsAreAccountBound(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	verifiedPluginAccount(t, j, "bob")
	seedDevice(t, j, "bob", "foreign")
	seedDevice(t, j, "alice", "mine")
	if _, err := j.db.Exec(`UPDATE plugin_devices SET revoked_at_ms = 5 WHERE device_id = 'mine'`); err != nil {
		t.Fatal(err)
	}
	for _, hint := range []string{"foreign", "unknown"} {
		r := testPluginRequest(t, j, &hint)
		if _, err := j.PluginAuthorizations().Approve(ctx, ApprovePluginAuthorization{
			RequestID: r.RequestID, Principal: auth.Principal{UserID: "alice"}, BrowserSessionHash: approverSession(t, j, "alice"), NowMs: 2_000,
		}); !errors.Is(err, ErrInvalidDeviceHint) {
			t.Fatalf("hint %q error = %v", hint, err)
		}
		if _, err := j.PluginAuthorizations().Lookup(ctx, r.RequestID, 2_000); err != nil {
			t.Fatalf("hint %q changed authorization: %v", hint, err)
		}
	}
	var devices int
	if err := j.db.QueryRow(`SELECT count(*) FROM plugin_devices`).Scan(&devices); err != nil || devices != 2 {
		t.Fatalf("device count = %d, %v", devices, err)
	}
	hint := "mine"
	a := approvePluginRequest(t, j, testPluginRequest(t, j, &hint), 2_000)
	if a.DeviceID != "mine" {
		t.Fatalf("restored device = %q", a.DeviceID)
	}
	var revoked sql.NullInt64
	if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_devices WHERE device_id = 'mine'`).Scan(&revoked); err != nil || revoked.Valid {
		t.Fatalf("restoration = %v, %v", revoked, err)
	}
}

// -- Preview ------------------------------------------------------------

// TestPreviewResolvesDeviceHintOnlyInsidePrincipalAccount pins the preview's
// core scoping rule: a requested_device_id hint is resolved against the
// PRINCIPAL previewing the request, never against the request's own
// (nonexistent, since a pending row is unowned) owner, and a foreign
// Account's device and a random unknown UUID collapse to the identical
// PluginDeviceHintNone outcome -- there is no way to tell them apart from
// the response.
func TestPreviewResolvesDeviceHintOnlyInsidePrincipalAccount(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	verifiedPluginAccount(t, j, "bob")
	seedDevice(t, j, "bob", "foreign")
	seedDevice(t, j, "alice", "mine")
	seedDevice(t, j, "alice", "mine-revoked")
	if _, err := j.db.Exec(`UPDATE plugin_devices SET revoked_at_ms = 5 WHERE device_id = 'mine-revoked'`); err != nil {
		t.Fatal(err)
	}

	for name, hint := range map[string]*string{
		"no hint":         nil,
		"unknown hint":    strPtr("unknown"),
		"foreign account": strPtr("foreign"),
	} {
		t.Run(name, func(t *testing.T) {
			r := testPluginRequest(t, j, hint)
			preview, err := j.PluginAuthorizations().Preview(ctx, r.RequestID, "alice", 1_500)
			if err != nil {
				t.Fatalf("Preview: %v", err)
			}
			if preview.DeviceHint != PluginDeviceHintNone {
				t.Errorf("DeviceHint = %q, want %q", preview.DeviceHint, PluginDeviceHintNone)
			}
		})
	}

	t.Run("own active device", func(t *testing.T) {
		hint := "mine"
		r := testPluginRequest(t, j, &hint)
		preview, err := j.PluginAuthorizations().Preview(ctx, r.RequestID, "alice", 1_500)
		if err != nil {
			t.Fatalf("Preview: %v", err)
		}
		if preview.DeviceHint != PluginDeviceHintReauthorization {
			t.Errorf("DeviceHint = %q, want %q", preview.DeviceHint, PluginDeviceHintReauthorization)
		}
	})

	t.Run("own revoked device", func(t *testing.T) {
		hint := "mine-revoked"
		r := testPluginRequest(t, j, &hint)
		preview, err := j.PluginAuthorizations().Preview(ctx, r.RequestID, "alice", 1_500)
		if err != nil {
			t.Fatalf("Preview: %v", err)
		}
		if preview.DeviceHint != PluginDeviceHintRevoked {
			t.Errorf("DeviceHint = %q, want %q", preview.DeviceHint, PluginDeviceHintRevoked)
		}
	})

	// bob previewing HIS OWN request that hints at alice's device must not
	// see alice's device as his own reauthorization -- ownership binds to
	// the PRINCIPAL previewing, not to any account named by the request.
	t.Run("hint owned by a different account than the previewer", func(t *testing.T) {
		hint := "mine"
		r := testPluginRequest(t, j, &hint)
		preview, err := j.PluginAuthorizations().Preview(ctx, r.RequestID, "bob", 1_500)
		if err != nil {
			t.Fatalf("Preview: %v", err)
		}
		if preview.DeviceHint != PluginDeviceHintNone {
			t.Errorf("DeviceHint = %q, want %q for a hint outside the previewer's own account", preview.DeviceHint, PluginDeviceHintNone)
		}
	})
}

func strPtr(s string) *string { return &s }

// TestPreviewIsNonMutatingAndRepeatable pins that repeated preview is
// byte-for-byte non-mutating: no approval, denial, owner binding, device
// create/rename/restore, session creation, or code issue, however many
// times it is called.
func TestPreviewIsNonMutatingAndRepeatable(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	hint := "mine"
	seedDevice(t, j, "alice", "mine")
	r := testPluginRequest(t, j, &hint)

	for i := 0; i < 3; i++ {
		preview, err := j.PluginAuthorizations().Preview(ctx, r.RequestID, "alice", 1_500)
		if err != nil {
			t.Fatalf("Preview #%d: %v", i, err)
		}
		if preview.Status != PluginAuthorizationPending {
			t.Errorf("Preview #%d status = %q, want pending", i, preview.Status)
		}
		if preview.DeviceHint != PluginDeviceHintReauthorization {
			t.Errorf("Preview #%d DeviceHint = %q, want reauthorization", i, preview.DeviceHint)
		}
	}
	if got := pluginAuthorizationStatus(t, j, r.RequestID); got != "pending" {
		t.Errorf("request status after repeated preview = %q, want pending", got)
	}
	for _, table := range []string{"plugin_sessions", "plugin_access_tokens"} {
		var n int
		if err := j.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s rows = %d, want 0: preview must create nothing", table, n)
		}
	}
	var devices int
	if err := j.db.QueryRow(`SELECT count(*) FROM plugin_devices`).Scan(&devices); err != nil || devices != 1 {
		t.Fatalf("device count = %d, %v, want 1 (unchanged)", devices, err)
	}
	var revoked sql.NullInt64
	if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_devices WHERE device_id = 'mine'`).Scan(&revoked); err != nil || revoked.Valid {
		t.Fatalf("device revoked_at_ms = %v, %v, want untouched NULL", revoked, err)
	}
}

// TestPreviewRejectsUnknownExpiredDecidedAndConsumedRequests pins the one
// safe unavailable outcome every non-pending or nonexistent request_id must
// produce -- the same ErrPluginAuthorizationClosed Lookup already returns,
// so the HTTP edge cannot distinguish "never existed" from "already
// decided" from "expired".
func TestPreviewRejectsUnknownExpiredDecidedAndConsumedRequests(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")

	pending := testPluginRequestAt(t, j, nil, 1_000)
	approved := approvePluginRequest(t, j, testPluginRequestAt(t, j, nil, 1_000), 2_000)
	denied := testPluginRequestAt(t, j, nil, 1_000)
	if err := j.PluginAuthorizations().Deny(ctx, DenyPluginAuthorization{
		RequestID: denied.RequestID, Principal: auth.Principal{UserID: "alice"}, NowMs: 2_000,
	}); err != nil {
		t.Fatalf("Deny: %v", err)
	}
	if _, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(approved, 3_000)); err != nil {
		t.Fatalf("ExchangeCode: %v", err)
	}

	for name, requestID := range map[string]string{
		"unknown":  "11111111-1111-4111-8111-111111111111",
		"approved": approved.RequestID,
		"denied":   denied.RequestID,
		"consumed": approved.RequestID, // consumed by the exchange above
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := j.PluginAuthorizations().Preview(ctx, requestID, "alice", 2_500); !errors.Is(err, ErrPluginAuthorizationClosed) {
				t.Errorf("Preview(%s) = %v, want ErrPluginAuthorizationClosed", name, err)
			}
		})
	}

	// Expired: move the pending row's expiry into the past.
	if _, err := j.db.Exec(`UPDATE plugin_authorizations SET request_expires_at_ms = 1500 WHERE request_id = ?`, pending.RequestID); err != nil {
		t.Fatal(err)
	}
	if _, err := j.PluginAuthorizations().Preview(ctx, pending.RequestID, "alice", 2_500); !errors.Is(err, ErrPluginAuthorizationClosed) {
		t.Errorf("Preview(expired) = %v, want ErrPluginAuthorizationClosed", err)
	}
}

func TestPKCEConcurrentDecisionsAndRedemptionsHaveOneWinner(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	other, err := Open(j.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	r := testPluginRequest(t, j, nil)
	start := make(chan struct{})
	type decisionResult struct {
		approved ApprovedPluginAuthorization
		err      error
	}
	decisions := make(chan decisionResult, 2)
	approver := approverSession(t, j, "alice")
	for _, repo := range []*PluginAuthorizations{j.PluginAuthorizations(), other.PluginAuthorizations()} {
		go func(repo *PluginAuthorizations) {
			<-start
			a, err := repo.Approve(ctx, ApprovePluginAuthorization{RequestID: r.RequestID,
				Principal: auth.Principal{UserID: "alice"}, BrowserSessionHash: approver, NowMs: 2_000})
			decisions <- decisionResult{a, err}
		}(repo)
	}
	close(start)
	var winner ApprovedPluginAuthorization
	var won, lost int
	for i := 0; i < 2; i++ {
		result := <-decisions
		if result.err == nil {
			winner, won = result.approved, won+1
		} else if errors.Is(result.err, ErrPluginAuthorizationClosed) {
			lost++
		} else {
			t.Fatalf("decision = %v", result.err)
		}
	}
	if won != 1 || lost != 1 {
		t.Fatalf("decisions = %d wins, %d losses", won, lost)
	}
	var devices int
	if err := j.db.QueryRow(`SELECT count(*) FROM plugin_devices`).Scan(&devices); err != nil || devices != 1 {
		t.Fatalf("devices = %d, %v", devices, err)
	}
	start = make(chan struct{})
	redemptions := make(chan error, 2)
	for _, repo := range []*PluginCredentials{j.PluginCredentials(), other.PluginCredentials()} {
		go func(repo *PluginCredentials) {
			<-start
			_, err := repo.ExchangeCode(ctx, redeemPluginRequest(winner, 3_000))
			redemptions <- err
		}(repo)
	}
	close(start)
	won, lost = 0, 0
	for i := 0; i < 2; i++ {
		err := <-redemptions
		if err == nil {
			won++
		} else if errors.Is(err, ErrInvalidPluginCode) {
			lost++
		} else {
			t.Fatalf("redemption = %v", err)
		}
	}
	if won != 1 || lost != 1 {
		t.Fatalf("redemptions = %d wins, %d losses", won, lost)
	}
	for _, table := range []string{"plugin_sessions", "plugin_access_tokens"} {
		var count int
		if err := j.db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s count = %d, %v", table, count, err)
		}
	}
}

func TestPKCEWriteFailuresRollBackBeforeSecretsAreReturned(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	previous := pluginAuthorizationWriteHook
	t.Cleanup(func() { pluginAuthorizationWriteHook = previous })
	failure := errors.New("injected write failure")
	pluginAuthorizationWriteHook = func(at string) error {
		if at == "request" {
			return failure
		}
		return nil
	}
	if _, err := j.PluginAuthorizations().Create(ctx, NewPluginAuthorization{
		ClientID: PluginClientID, RedirectURI: "http://127.0.0.1:49152/callback",
		CodeChallenge: testChallenge(), Scope: PluginDefaultScope, State: "random-state",
		DeviceName: "RuneLite", NowMs: 1_000,
	}); !errors.Is(err, failure) {
		t.Fatalf("request failure = %v", err)
	}
	pluginAuthorizationWriteHook = previous
	var requests int
	if err := j.db.QueryRow(`SELECT count(*) FROM plugin_authorizations`).Scan(&requests); err != nil || requests != 0 {
		t.Fatalf("request count after rollback = %d, %v", requests, err)
	}
	// The expiry collection is in the same transaction as the insert, so a
	// failure between them must roll BOTH back: an expired request the caller
	// was never told about is still not allowed to disappear on a call that
	// created nothing.
	doomed := testPluginRequest(t, j, nil)
	pluginAuthorizationWriteHook = func(at string) error {
		if at == "expiry" {
			return failure
		}
		return nil
	}
	if _, err := j.PluginAuthorizations().Create(ctx, NewPluginAuthorization{
		ClientID: PluginClientID, RedirectURI: "http://127.0.0.1:49152/callback",
		CodeChallenge: testChallenge(), Scope: PluginDefaultScope, State: "random-state",
		DeviceName: "RuneLite", NowMs: doomed.RequestExpiresAtMs,
	}); !errors.Is(err, failure) {
		t.Fatalf("expiry failure = %v", err)
	}
	pluginAuthorizationWriteHook = previous
	if got := pluginAuthorizationStatus(t, j, doomed.RequestID); got != "pending" {
		t.Fatalf("status after a rolled-back collection = %q, want the row restored as pending", got)
	}
	if _, err := j.db.Exec(`DELETE FROM plugin_authorizations`); err != nil {
		t.Fatal(err)
	}
	denied := testPluginRequest(t, j, nil)
	pluginAuthorizationWriteHook = func(at string) error {
		if at == "denial" {
			return failure
		}
		return nil
	}
	if err := j.PluginAuthorizations().Deny(ctx, DenyPluginAuthorization{
		RequestID: denied.RequestID, Principal: auth.Principal{UserID: "alice"}, NowMs: 2_000,
	}); !errors.Is(err, failure) {
		t.Fatalf("denial failure = %v", err)
	}
	pluginAuthorizationWriteHook = previous
	if _, err := j.PluginAuthorizations().Lookup(ctx, denied.RequestID, 2_000); err != nil {
		t.Fatalf("denial failure changed request: %v", err)
	}
	for _, stage := range []string{"device", "approval", "event"} {
		r := testPluginRequest(t, j, nil)
		pluginAuthorizationWriteHook = func(at string) error {
			if at == stage {
				return failure
			}
			return nil
		}
		a, err := j.PluginAuthorizations().Approve(ctx, ApprovePluginAuthorization{RequestID: r.RequestID,
			Principal: auth.Principal{UserID: "alice"}, BrowserSessionHash: approverSession(t, j, "alice"), NowMs: 2_000})
		if !errors.Is(err, failure) || a.Code != "" {
			t.Fatalf("%s failure returned secret or wrong error: %+v, %v", stage, a.PluginAuthorization, err)
		}
		if _, err := j.PluginAuthorizations().Lookup(ctx, r.RequestID, 2_000); err != nil {
			t.Fatalf("%s failure changed request: %v", stage, err)
		}
	}
	pluginAuthorizationWriteHook = previous
	var devices int
	if err := j.db.QueryRow(`SELECT count(*) FROM plugin_devices`).Scan(&devices); err != nil || devices != 0 {
		t.Fatalf("devices after failed approvals = %d, %v", devices, err)
	}
	for _, stage := range []string{"consumption", "session", "access", "exchange_event"} {
		a := approvePluginRequest(t, j, testPluginRequest(t, j, nil), 2_000)
		pluginAuthorizationWriteHook = func(at string) error {
			if at == stage {
				return failure
			}
			return nil
		}
		issued, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(a, 3_000))
		if !errors.Is(err, failure) || issued.AccessToken != "" {
			t.Fatalf("%s failure returned secret or wrong error: %+v, %v", stage, issued.Session, err)
		}
		pluginAuthorizationWriteHook = previous
		if _, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(a, 3_000)); err != nil {
			t.Fatalf("%s failure consumed code: %v", stage, err)
		}
	}
	var sessions, access int
	if err := j.db.QueryRow(`SELECT count(*) FROM plugin_sessions`).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if err := j.db.QueryRow(`SELECT count(*) FROM plugin_access_tokens`).Scan(&access); err != nil {
		t.Fatal(err)
	}
	if sessions != 4 || access != 4 {
		t.Fatalf("after retries: sessions=%d access=%d", sessions, access)
	}
	// The audit event is the last intended write, so its own injected
	// failure must roll the consumption and BOTH credential rows back with
	// it: one exchange per stage succeeded on retry, and none of the failed
	// attempts left an event behind.
	var events int
	if err := j.db.QueryRow(`SELECT count(*) FROM security_events WHERE event_type = ?`,
		EventTypePluginTokenExchange).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 4 {
		t.Fatalf("exchange events = %d, want one per successful retry", events)
	}
}

func TestPKCECompositeDeviceForeignKeyAcrossConnections(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	verifiedPluginAccount(t, j, "bob")
	a := approvePluginRequest(t, j, testPluginRequest(t, j, nil), 2_000)
	first, err := j.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := j.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	for i, conn := range []*sql.Conn{first, second} {
		var enabled int
		if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&enabled); err != nil || enabled != 1 {
			t.Fatalf("connection %d foreign_keys = %d, %v", i, enabled, err)
		}
	}
	if _, err := second.ExecContext(ctx, `UPDATE plugin_authorizations SET user_id = 'bob' WHERE request_id = ?`, a.RequestID); err == nil {
		t.Fatal("cross-account device attachment was accepted")
	}
}

func TestPKCEJournalContainsOnlyCredentialDigests(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	a := approvePluginRequest(t, j, testPluginRequest(t, j, nil), 2_000)
	issued, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(a, 3_000))
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{string(a.Code), string(issued.AccessToken), testVerifier}
	rows, err := j.db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		for _, col := range tableColumns(t, j.db.DB, table) {
			query := fmt.Sprintf(`SELECT quote(%q) FROM %q`, col.name, table)
			values, err := j.db.Query(query)
			if err != nil {
				t.Fatal(err)
			}
			for values.Next() {
				var stored string
				if err := values.Scan(&stored); err != nil {
					t.Fatal(err)
				}
				for _, secret := range secrets {
					if strings.Contains(stored, secret) {
						t.Errorf("plaintext credential found in %s.%s", table, col.name)
					}
				}
			}
			if err := values.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestPKCEAccountChangeClosesUnredeemedCode(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	if _, err := j.db.Exec(`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms)
		VALUES ('alice', 'old', 1)`); err != nil {
		t.Fatal(err)
	}
	a := approvePluginRequest(t, j, testPluginRequest(t, j, nil), 2_000)
	if err := j.Accounts().ChangePassword(ctx, PasswordChange{
		UserID: "alice", ExpectedHash: "old", NewHash: "new", NowMs: 2_500,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(a, 3_000)); !errors.Is(err, ErrInvalidPluginCode) {
		t.Fatalf("code after password change = %v", err)
	}
	var status string
	if err := j.db.QueryRow(`SELECT status FROM plugin_authorizations WHERE request_id = ?`, a.RequestID).Scan(&status); err != nil || status != "revoked" {
		t.Fatalf("code status = %q, %v", status, err)
	}
}

func TestPKCEExchangeRechecksAccountAndLinkedDevice(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	for _, tc := range []struct {
		name    string
		mutate  string
		restore string
	}{
		{"inactive account", `UPDATE users SET status = 'disabled' WHERE user_id = 'alice'`, `UPDATE users SET status = 'active' WHERE user_id = 'alice'`},
		{"pending account", `UPDATE users SET status = 'pending', email_verified_at_ms = NULL WHERE user_id = 'alice'`, `UPDATE users SET status = 'active', email_verified_at_ms = 1 WHERE user_id = 'alice'`},
		{"revoked device", `UPDATE plugin_devices SET revoked_at_ms = 2_500 WHERE user_id = 'alice'`, `UPDATE plugin_devices SET revoked_at_ms = NULL WHERE user_id = 'alice'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := approvePluginRequest(t, j, testPluginRequest(t, j, nil), 2_000)
			if _, err := j.db.Exec(tc.mutate); err != nil {
				t.Fatal(err)
			}
			if _, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(a, 3_000)); !errors.Is(err, ErrInvalidPluginCode) {
				t.Fatalf("exchange = %v", err)
			}
			if _, err := j.db.Exec(tc.restore); err != nil {
				t.Fatal(err)
			}
			if _, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(a, 3_000)); err != nil {
				t.Fatalf("code was consumed on failed liveness check: %v", err)
			}
		})
	}
}

func TestPKCECreateRejectsNoncanonicalBindings(t *testing.T) {
	j := newTestJournal(t)
	base := NewPluginAuthorization{ClientID: PluginClientID, RedirectURI: "http://127.0.0.1:49152/callback",
		CodeChallenge: testChallenge(), Scope: PluginDefaultScope, State: "random-state", DeviceName: "RuneLite", NowMs: 1_000}
	for name, mutate := range map[string]func(*NewPluginAuthorization){
		"other client":     func(r *NewPluginAuthorization) { r.ClientID = "other" },
		"missing redirect": func(r *NewPluginAuthorization) { r.RedirectURI = "" },
		"plain challenge":  func(r *NewPluginAuthorization) { r.CodeChallenge = testVerifier },
		"duplicate scope":  func(r *NewPluginAuthorization) { r.Scope = "offers:write offers:write" },
		"reordered scopes": func(r *NewPluginAuthorization) { r.Scope = "offers:write trades:read" },
		"unknown scope":    func(r *NewPluginAuthorization) { r.Scope = "admin" },
	} {
		t.Run(name, func(t *testing.T) {
			req := base
			mutate(&req)
			if _, err := j.PluginAuthorizations().Create(context.Background(), req); !errors.Is(err, ErrInvalidPluginAuthorization) {
				t.Fatalf("Create = %v", err)
			}
		})
	}
}

func TestPKCEDenialEndsRequestWithoutCreatingDevice(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	r := testPluginRequest(t, j, nil)
	if err := j.PluginAuthorizations().Deny(ctx, DenyPluginAuthorization{
		RequestID: r.RequestID, Principal: auth.Principal{UserID: "alice"}, NowMs: 2_000,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := j.PluginAuthorizations().Approve(ctx, ApprovePluginAuthorization{
		RequestID: r.RequestID, Principal: auth.Principal{UserID: "alice"}, BrowserSessionHash: approverSession(t, j, "alice"), NowMs: 2_001,
	}); !errors.Is(err, ErrPluginAuthorizationClosed) {
		t.Fatalf("approval after denial = %v", err)
	}
	var devices int
	if err := j.db.QueryRow(`SELECT count(*) FROM plugin_devices`).Scan(&devices); err != nil || devices != 0 {
		t.Fatalf("devices after denial = %d, %v", devices, err)
	}
}

func TestPKCEHintRestorationRevokesEarlierCodeAtomically(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	old := approvePluginRequest(t, j, testPluginRequest(t, j, nil), 2_000)
	if _, err := j.db.Exec(`UPDATE plugin_devices SET revoked_at_ms = 2_500 WHERE device_id = ?`, old.DeviceID); err != nil {
		t.Fatal(err)
	}
	hint := old.DeviceID
	request := testPluginRequest(t, j, &hint)
	previous := pluginAuthorizationWriteHook
	t.Cleanup(func() { pluginAuthorizationWriteHook = previous })
	failure := errors.New("failure after device restoration")
	pluginAuthorizationWriteHook = func(stage string) error {
		if stage == "device" {
			return failure
		}
		return nil
	}
	if _, err := j.PluginAuthorizations().Approve(ctx, ApprovePluginAuthorization{
		RequestID: request.RequestID, Principal: auth.Principal{UserID: "alice"}, BrowserSessionHash: approverSession(t, j, "alice"), NowMs: 3_000,
	}); !errors.Is(err, failure) {
		t.Fatalf("failed restoration = %v", err)
	}
	pluginAuthorizationWriteHook = previous
	var status string
	var revokedAt sql.NullInt64
	if err := j.db.QueryRow(`SELECT status FROM plugin_authorizations WHERE request_id = ?`, old.RequestID).Scan(&status); err != nil || status != "approved" {
		t.Fatalf("old code after rollback = %q, %v", status, err)
	}
	if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_devices WHERE device_id = ?`, hint).Scan(&revokedAt); err != nil || !revokedAt.Valid || revokedAt.Int64 != 2_500 {
		t.Fatalf("device after rollback = %v, %v", revokedAt, err)
	}

	restored := approvePluginRequest(t, j, request, 3_000)
	if restored.DeviceID != old.DeviceID {
		t.Fatalf("restored device = %q, want %q", restored.DeviceID, old.DeviceID)
	}
	if err := j.db.QueryRow(`SELECT status FROM plugin_authorizations WHERE request_id = ?`, old.RequestID).Scan(&status); err != nil || status != "revoked" {
		t.Fatalf("old code after restoration = %q, %v", status, err)
	}
	if _, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(old, 3_001)); !errors.Is(err, ErrInvalidPluginCode) {
		t.Fatalf("old code after restoration = %v, want invalid code", err)
	}
	if _, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(restored, 3_001)); err != nil {
		t.Fatalf("new code after restoration = %v", err)
	}
}

func TestPKCEHintRestorationClosesEarlierSessionsAtomically(t *testing.T) {
	ctx := context.Background()
	previous := pluginAuthorizationWriteHook
	t.Cleanup(func() { pluginAuthorizationWriteHook = previous })
	for _, stage := range []string{"old_codes", "device", "old_sessions"} {
		t.Run(stage, func(t *testing.T) {
			j := newTestJournal(t)
			verifiedPluginAccount(t, j, "alice")
			first := approvePluginRequest(t, j, testPluginRequest(t, j, nil), 2_000)
			old, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(first, 3_000))
			if err != nil {
				t.Fatal(err)
			}
			// A second live session for the same device must close too.
			second := issuePluginSessionForDevice(t, j, "alice", first.DeviceID, 3_300, 50_000)
			if _, err := j.db.Exec(`UPDATE plugin_devices SET revoked_at_ms = 4_000 WHERE device_id = ?`, first.DeviceID); err != nil {
				t.Fatal(err)
			}
			hint := first.DeviceID
			r := testPluginRequest(t, j, &hint)
			failure := errors.New("failure after " + stage)
			pluginAuthorizationWriteHook = func(at string) error {
				if at == stage {
					return failure
				}
				return nil
			}
			if a, err := j.PluginAuthorizations().Approve(ctx, ApprovePluginAuthorization{
				RequestID: r.RequestID, Principal: auth.Principal{UserID: "alice"}, BrowserSessionHash: approverSession(t, j, "alice"), NowMs: 5_000,
			}); !errors.Is(err, failure) || a.Code != "" {
				t.Fatalf("failed restoration returned code or wrong error: %v", err)
			}
			pluginAuthorizationWriteHook = previous
			var deviceRevoked, sessionRevoked sql.NullInt64
			if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_devices WHERE device_id = ?`, hint).Scan(&deviceRevoked); err != nil {
				t.Fatal(err)
			}
			if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_sessions WHERE session_id = ?`, old.Session.ID).Scan(&sessionRevoked); err != nil {
				t.Fatal(err)
			}
			if !deviceRevoked.Valid || deviceRevoked.Int64 != 4_000 || sessionRevoked.Valid {
				t.Fatalf("partial restoration: device=%v session=%v", deviceRevoked, sessionRevoked)
			}
			if _, err := j.PluginAuthorizations().Lookup(ctx, r.RequestID, 5_000); err != nil {
				t.Fatalf("request changed after rollback: %v", err)
			}
			approved := approvePluginRequest(t, j, r, 5_000)
			if approved.DeviceID != hint {
				t.Fatalf("restored device = %s, want %s", approved.DeviceID, hint)
			}
			if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_sessions WHERE session_id = ?`, old.Session.ID).Scan(&sessionRevoked); err != nil || !sessionRevoked.Valid || sessionRevoked.Int64 != 5_000 {
				t.Fatalf("earlier session was revived: %v, %v", sessionRevoked, err)
			}
			if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_sessions WHERE session_id = ?`, second.Session.ID).Scan(&sessionRevoked); err != nil || !sessionRevoked.Valid || sessionRevoked.Int64 != 5_000 {
				t.Fatalf("second session was revived: %v, %v", sessionRevoked, err)
			}
		})
	}
}

// -- Exchange ------------------------------------------------------------

// TestExchangeWithoutARestatedScopeInheritsTheStoredGrant pins the binding
// the HTTP token endpoint relies on: an authorization-code exchange presents
// no scope at all (RFC 6749 has no `scope` parameter for this grant), and the
// session it creates inherits exactly the canonical string the operator
// consented to.
func TestExchangeWithoutARestatedScopeInheritsTheStoredGrant(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	request, err := j.PluginAuthorizations().Create(ctx, NewPluginAuthorization{
		ClientID: PluginClientID, RedirectURI: "http://127.0.0.1:49152/callback",
		CodeChallenge: testChallenge(), Scope: "trades:read offers:write",
		State: "state-value", DeviceName: "RuneLite", NowMs: 1_000,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	approved := approvePluginRequest(t, j, request, 2_000)
	redeem := redeemPluginRequest(approved, 3_000)
	redeem.Scope = ""
	issued, err := j.PluginCredentials().ExchangeCode(ctx, redeem)
	if err != nil {
		t.Fatalf("ExchangeCode without a restated scope: %v", err)
	}
	if issued.Session.Scope != "trades:read offers:write" {
		t.Errorf("session scope = %q, want the stored grant", issued.Session.Scope)
	}
	var stored string
	if err := j.db.QueryRow(`SELECT scope FROM plugin_sessions WHERE session_id = ?`, issued.Session.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "trades:read offers:write" {
		t.Errorf("stored session scope = %q, want the stored grant", stored)
	}
}

// TestExchangeRevalidatesTheStoredScope covers the recheck that has no
// caller input to compare against: a row whose scope is no longer a
// canonical subset of the fixed allowlist mints nothing, whether or not the
// caller restates it.
func TestExchangeRevalidatesTheStoredScope(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	approved := approvePluginRequest(t, j, testPluginRequest(t, j, nil), 2_000)
	if _, err := j.db.Exec(`UPDATE plugin_authorizations SET scope = 'offers:write trades:read' WHERE request_id = ?`,
		approved.RequestID); err != nil {
		t.Fatal(err)
	}
	redeem := redeemPluginRequest(approved, 3_000)
	redeem.Scope = ""
	if _, err := j.PluginCredentials().ExchangeCode(ctx, redeem); !errors.Is(err, ErrInvalidPluginCode) {
		t.Fatalf("exchange of a noncanonical grant = %v, want invalid code", err)
	}
	for _, table := range []string{"plugin_sessions", "plugin_access_tokens"} {
		var count int
		if err := j.db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s count = %d, %v, want nothing created", table, count, err)
		}
	}
}

// TestExchangeRechecksSharedSessionCapacity proves the recheck is real in
// both directions: it refuses at the cap without consuming the code, and it
// does NOT refuse merely because the code's own reservation is still counted
// (a count taken before the consumption would refuse every exchange made
// while the Account sat exactly at the cap).
func TestExchangeRechecksSharedSessionCapacity(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	approved := approvePluginRequest(t, j, testPluginRequest(t, j, nil), 2_000)
	// The approving session would otherwise be one more slot than the
	// arithmetic below counts.
	if _, err := j.db.Exec(`DELETE FROM browser_sessions WHERE token_hash LIKE 'approver-%'`); err != nil {
		t.Fatal(err)
	}
	seedBrowserSessions(t, j, "alice", MaxActiveSessionsPerAccount)
	if _, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(approved, 3_000)); !errors.Is(err, ErrSessionLimitReached) {
		t.Fatalf("exchange over the cap = %v, want capacity refusal", err)
	}
	if got := pluginAuthorizationStatus(t, j, approved.RequestID); got != "approved" {
		t.Fatalf("status after a refused exchange = %q, want the code left approved", got)
	}
	var sessions int
	if err := j.db.QueryRow(`SELECT count(*) FROM plugin_sessions`).Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("plugin_sessions = %d, %v, want nothing created", sessions, err)
	}

	// Drop back to exactly one slot short of the cap. The Account now sits AT
	// the cap only because this code's own reservation fills the last slot,
	// which must not refuse the exchange that releases it.
	if _, err := j.db.Exec(`DELETE FROM browser_sessions WHERE session_id = ?`,
		fmt.Sprint("browser", MaxActiveSessionsPerAccount-1)); err != nil {
		t.Fatal(err)
	}
	if used, err := countSessionCapacity(ctx, j.db, "alice", 3_000); err != nil || used != MaxActiveSessionsPerAccount {
		t.Fatalf("capacity before the exchange = %d, %v, want full", used, err)
	}
	if _, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(approved, 3_000)); err != nil {
		t.Fatalf("exchange of the code holding the last slot: %v", err)
	}
}

func seedBrowserSessions(t *testing.T, j *Journal, userID string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := j.db.Exec(`INSERT INTO browser_sessions
			(token_hash, session_id, user_id, data, created_at_ms, last_seen_at_ms, expires_at_ms, authenticated_at_ms, user_agent_label)
			VALUES (?, ?, ?, X'00', 1, 1, 9999999, 1, 'test')`,
			fmt.Sprint("browser-hash", i), fmt.Sprint("browser", i), userID); err != nil {
			t.Fatal(err)
		}
	}
}

// TestExchangeRecordsOneSafeAuditEvent pins the event shape: its own
// event_type (distinct from the Browser decision's, so an audit reader can
// select either alone), a coarse outcome, and allowlisted request/device
// identifiers only -- never the code, the verifier, the access token, the
// session id, the callback, the state, or the untrusted device label.
func TestExchangeRecordsOneSafeAuditEvent(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	approved := approvePluginRequest(t, j, testPluginRequest(t, j, nil), 2_000)
	issued, err := j.PluginCredentials().ExchangeCode(ctx, redeemPluginRequest(approved, 3_000))
	if err != nil {
		t.Fatalf("ExchangeCode: %v", err)
	}
	var actor, subject, outcome, requestID, metadata string
	var occurred int64
	if err := j.db.QueryRow(`SELECT actor_user_id, subject_user_id, outcome, request_id, metadata_json, occurred_at_ms
		FROM security_events WHERE event_type = ?`, EventTypePluginTokenExchange).Scan(
		&actor, &subject, &outcome, &requestID, &metadata, &occurred); err != nil {
		t.Fatalf("read exchange event: %v", err)
	}
	if actor != "alice" || subject != "alice" || outcome != "issued" || requestID != approved.RequestID || occurred != 3_000 {
		t.Errorf("event = actor %q subject %q outcome %q request %q at %d", actor, subject, outcome, requestID, occurred)
	}
	if want := `{"request_id":"` + approved.RequestID + `","device_id":"` + approved.DeviceID + `"}`; metadata != want {
		t.Errorf("metadata = %s, want %s", metadata, want)
	}
	for _, secret := range []string{string(approved.Code), string(issued.AccessToken), testVerifier,
		issued.Session.ID, approved.RedirectURI, approved.State, approved.DeviceName} {
		if strings.Contains(metadata, secret) {
			t.Errorf("audit metadata carries %q", secret)
		}
	}
	// The decision event keeps its own type, so a query for one never
	// returns the other.
	var decisions int
	if err := j.db.QueryRow(`SELECT count(*) FROM security_events WHERE event_type = ?`,
		EventTypePluginAuthorizationDecision).Scan(&decisions); err != nil || decisions != 1 {
		t.Fatalf("decision events = %d, %v, want exactly the approval's own", decisions, err)
	}
}

// TestPluginAuthorizationTimingInvariant pins the stored side of what Approve,
// Deny and ExchangeCode check: a decision lands strictly before the request
// expires, and a consumption lands strictly before its code expires. A code
// decided just before request expiry still consumes after it, inside its own
// lifetime.
func TestPluginAuthorizationTimingInvariant(t *testing.T) {
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	if _, err := j.db.Exec(`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms) VALUES ('d1', 'alice', 'Laptop', 1)`); err != nil {
		t.Fatal(err)
	}
	seq := 0
	insert := func(status string, decided, codeExpires, consumed any) error {
		seq++
		owner := any(nil)
		device := any(nil)
		code := any(nil)
		if codeExpires != nil {
			owner, device, code = "alice", "d1", fmt.Sprintf("code-%d", seq)
		}
		_, err := j.db.Exec(`INSERT INTO plugin_authorizations
			(request_id, client_id, redirect_uri, code_challenge, scope, state, device_name,
			 user_id, device_id, status, created_at_ms, request_expires_at_ms, decided_at_ms, code_hash, code_expires_at_ms, consumed_at_ms)
			VALUES (?, 'flip-runelite', 'http://127.0.0.1/cb', 'challenge', 'trades:read', 'state', 'Laptop',
			 ?, ?, ?, 1000, 2000, ?, ?, ?, ?)`,
			fmt.Sprintf("r%d", seq), owner, device, status, decided, code, codeExpires, consumed)
		return err
	}
	for _, c := range []struct {
		name                           string
		status                         string
		decided, codeExpires, consumed any
		ok                             bool
	}{
		{"denied at creation", "denied", 1000, nil, nil, true},
		{"denied just before request expiry", "denied", 1999, nil, nil, true},
		{"denied at request expiry", "denied", 2000, nil, nil, false},
		{"approved just before request expiry, code outliving it", "approved", 1999, 121_999, nil, true},
		{"approved at request expiry", "approved", 2000, 122_000, nil, false},
		{"revoked after request expiry", "revoked", 2001, 122_001, nil, false},
		{"consumed at its decision", "consumed", 1999, 121_999, 1999, true},
		{"consumed after request expiry inside code lifetime", "consumed", 1999, 121_999, 121_998, true},
		{"consumed at code expiry", "consumed", 1999, 121_999, 121_999, false},
		{"consumed after code expiry", "consumed", 1999, 121_999, 122_000, false},
		{"consumed but decided at request expiry", "consumed", 2000, 122_000, 2001, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := insert(c.status, c.decided, c.codeExpires, c.consumed); (err == nil) != c.ok {
				t.Errorf("insert err = %v, want ok %v", err, c.ok)
			}
		})
	}

	if err := insert("approved", 1500, 1600, nil); err != nil {
		t.Fatal(err)
	}
	approved := fmt.Sprintf("r%d", seq)
	if err := insert("consumed", 1500, 1600, 1550); err != nil {
		t.Fatal(err)
	}
	consumed := fmt.Sprintf("r%d", seq)
	for _, c := range []struct {
		name, stmt, id string
	}{
		{"consume at code expiry", `UPDATE plugin_authorizations SET status = 'consumed', consumed_at_ms = 1600 WHERE request_id = ?`, approved},
		{"shorten a code over its consumption", `UPDATE plugin_authorizations SET code_expires_at_ms = 1550 WHERE request_id = ?`, consumed},
		{"shorten a request onto its decision", `UPDATE plugin_authorizations SET request_expires_at_ms = 1500 WHERE request_id = ?`, approved},
		{"move a decision to request expiry", `UPDATE plugin_authorizations SET decided_at_ms = 2000, code_expires_at_ms = 2100 WHERE request_id = ?`, approved},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := j.db.Exec(c.stmt, c.id); err == nil {
				t.Error("update succeeded, want the timing invariant to refuse it")
			}
		})
	}
	if _, err := j.db.Exec(`UPDATE plugin_authorizations SET status = 'consumed', consumed_at_ms = 1599 WHERE request_id = ?`, approved); err != nil {
		t.Errorf("consume one ms before code expiry: %v", err)
	}
}
