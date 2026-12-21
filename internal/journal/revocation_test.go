package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// -- fakes and helpers -------------------------------------------------------

// useCredentialFamilyRevokers substitutes the package registry for the
// duration of one test. Like actionStageHook it is a mutable package-level
// variable, so a test that calls this must not call t.Parallel.
func useCredentialFamilyRevokers(t *testing.T, revokers ...credentialFamilyRevoker) {
	t.Helper()
	previous := credentialFamilyRevokers
	credentialFamilyRevokers = revokers
	t.Cleanup(func() { credentialFamilyRevokers = previous })
}

// recordingFamily is a stand-in for a second credential family, such as
// Plugin sessions. It proves
// two things a purely in-memory spy could not: that a second registered
// revoker really runs on the SAME transaction as the first, and that its
// durable write is rolled back when a later one fails.
//
// It writes a security_events row because that is a real table with no
// Account-owned semantics of its own to disturb; the marker never pretends
// to be one of the allowlisted lifecycle events.
type recordingFamily struct {
	name CredentialFamily
}

const recordingFamilyEventType = "test.family_revoked"

func (f recordingFamily) family() CredentialFamily { return f.name }

func (f recordingFamily) revokeAll(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64) error {
	_, err := conn.ExecContext(ctx, `INSERT INTO security_events
		(event_id, occurred_at_ms, actor_user_id, subject_user_id,
		 event_type, outcome, request_id, metadata_json)
		VALUES (?, ?, ?, ?, ?, ?, NULL, '{}')`,
		fmt.Sprintf("marker-%s-%d", f.name, nowMs), nowMs, string(userID), string(userID),
		recordingFamilyEventType, OutcomeSuccess,
	)
	return err
}

// failingFamily is the injected revoker failure: a family that refuses after
// earlier ones have already written.
type failingFamily struct {
	err error
}

func (failingFamily) family() CredentialFamily { return "failing" }

func (f failingFamily) revokeAll(context.Context, *sql.Conn, auth.UserID, int64) error {
	return f.err
}

// These are pre-existing sessions. Some fixtures deliberately have no
// password credential and cannot sign in to create one.
func seedSession(t *testing.T, j *Journal, userID auth.UserID, tokenHash string, nowMs, expiresAtMs int64) string {
	t.Helper()
	id, err := newSessionID()
	if err != nil {
		t.Fatal(err)
	}
	var uid, authenticatedAt any
	if userID != "" {
		uid, authenticatedAt = string(userID), nowMs
	}
	if _, err := j.db.Exec(`INSERT INTO browser_sessions
		(session_id, user_id, token_hash, data, created_at_ms, last_seen_at_ms,
		 expires_at_ms, authenticated_at_ms, user_agent_label)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'Browser')`,
		id, uid, tokenHash, []byte("data"), nowMs, nowMs, expiresAtMs, authenticatedAt); err != nil {
		t.Fatalf("seed session %s: %v", tokenHash, err)
	}
	return tokenHash
}

// sessionRevokedAtMs reads one session's tombstone directly.
func sessionRevokedAtMs(t *testing.T, j *Journal, tokenHash string) sql.NullInt64 {
	t.Helper()
	var revokedAtMs sql.NullInt64
	if err := j.db.QueryRow(
		`SELECT revoked_at_ms FROM browser_sessions WHERE token_hash = ?`, tokenHash,
	).Scan(&revokedAtMs); err != nil {
		t.Fatalf("read session %s: %v", tokenHash, err)
	}
	return revokedAtMs
}

// countEventsOfType counts security_events rows of one classification.
func countEventsOfType(t *testing.T, j *Journal, eventType string) int {
	t.Helper()
	var count int
	if err := j.db.QueryRow(
		`SELECT count(*) FROM security_events WHERE event_type = ?`, eventType).Scan(&count); err != nil {
		t.Fatalf("count %s events: %v", eventType, err)
	}
	return count
}

// passwordHash reads one Account's stored credential, or "" when it has none.
func passwordHash(t *testing.T, j *Journal, userID auth.UserID) string {
	t.Helper()
	var hash string
	err := j.db.QueryRow(
		`SELECT password_hash FROM password_credentials WHERE user_id = ?`, string(userID)).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read password credential for %s: %v", userID, err)
	}
	return hash
}

// -- the registry ------------------------------------------------------------

// TestBrowserSessionIsTheRegisteredCredentialFamily pins the one thing a
// reviewer cannot check by reading a handler: that the family which actually
// exists is in the registry, exactly once. A lifecycle change names no
// family, so dropping this entry would silently stop revoking sessions
// while every lifecycle test still passed.
func TestBrowserSessionIsTheRegisteredCredentialFamily(t *testing.T) {
	seen := map[CredentialFamily]int{}
	for _, revoker := range credentialFamilyRevokers {
		seen[revoker.family()]++
	}
	if seen[FamilyBrowserSession] != 1 {
		t.Errorf("FamilyBrowserSession registered %d times, want exactly 1 (registry = %v)",
			seen[FamilyBrowserSession], seen)
	}
	for family, count := range seen {
		if count != 1 {
			t.Errorf("credential family %q registered %d times, want 1", family, count)
		}
	}
}

// -- the successful revoking redemption --------------------------------------

// TestRedemptionRevokesEveryFamilyAndActionWithTheCredentialChange is the
// whole contract in one transaction: the credential moves, every registered
// family is closed for that Account and only that Account, every outstanding
// action of every purpose stops being redeemable, and the success event is
// written with the families it closed.
//
// The second registered revoker is a stand-in for the Plugin session
// family, and it is here to prove the registry is what fans the
// revocation out: the redemption below names ReplacePasswordHash and nothing
// else.
func TestRedemptionRevokesEveryFamilyAndActionWithTheCredentialChange(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "owner@example.com", "Owner", "active", "user", 1)
	seedUser(t, j, "u2", "other@example.com", "Other", "active", "user", 1)
	useCredentialFamilyRevokers(t, browserSessionFamily{}, recordingFamily{name: "plugin_session"})

	ctx := context.Background()
	const (
		issuedAtMs   = int64(1_000)
		redeemedAtMs = int64(2_000)
		farFuture    = int64(999_999_999_999)
	)
	caller := seedSession(t, j, "u1", "u1-caller", issuedAtMs, farFuture)
	elsewhere := seedSession(t, j, "u1", "u1-elsewhere", issuedAtMs, farFuture)
	stale := seedSession(t, j, "u1", "u1-already-expired", issuedAtMs, issuedAtMs+1)
	foreign := seedSession(t, j, "u2", "u2-session", issuedAtMs, farFuture)
	preAuth := seedSession(t, j, "", "pre-auth", issuedAtMs, farFuture)

	actions := j.AccountActions()
	reset := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: issuedAtMs})
	verification := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionVerifyEmail,
		Target: verifyTarget(t, "owner@example.com"), NowMs: issuedAtMs})
	changeEmail := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "new@example.com"), NowMs: issuedAtMs})
	foreignReset := mustIssue(t, actions, NewAction{UserID: "u2", Purpose: auth.ActionResetPassword, NowMs: issuedAtMs})

	redeemed, err := actions.Redeem(ctx, auth.ActionResetPassword, string(reset.Token), redeemedAtMs,
		RevokingEveryCredential{
			Mutation: ReplacePasswordHash{Hash: "argon2id$new"},
			Event:    EventTypeAccountPasswordReset,
		})
	if err != nil {
		t.Fatalf("Redeem: %v", err)
	}
	if redeemed.UserID != "u1" {
		t.Errorf("redeemed action owner = %q, want u1", redeemed.UserID)
	}

	if got := passwordHash(t, j, "u1"); got != "argon2id$new" {
		t.Errorf("password hash = %q, want the replacement", got)
	}
	for _, tokenHash := range []string{caller, elsewhere, stale} {
		revokedAtMs := sessionRevokedAtMs(t, j, tokenHash)
		if !revokedAtMs.Valid || revokedAtMs.Int64 != redeemedAtMs {
			t.Errorf("session %s revoked_at_ms = %v, want %d", tokenHash, revokedAtMs, redeemedAtMs)
		}
	}
	for _, tokenHash := range []string{foreign, preAuth} {
		if revokedAtMs := sessionRevokedAtMs(t, j, tokenHash); revokedAtMs.Valid {
			t.Errorf("session %s was revoked (%v); only the changing Account's sessions may be", tokenHash, revokedAtMs)
		}
	}

	for name, action := range map[string]IssuedAction{
		"the verification": verification,
		"the email change": changeEmail,
	} {
		if _, err := actions.Redeem(ctx, action.Purpose, string(action.Token), redeemedAtMs+1, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
			t.Errorf("%s of another purpose survived the credential change: error = %v, want ErrInvalidAction", name, err)
		}
	}
	if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(foreignReset.Token), redeemedAtMs+1, ConsumeOnly{}); err != nil {
		t.Errorf("another Account's action was revoked too: %v", err)
	}
	var consumed sql.NullInt64
	if err := j.db.QueryRow(
		`SELECT consumed_at_ms FROM account_actions WHERE action_id = ?`, verification.ID).Scan(&consumed); err != nil {
		t.Fatalf("read the revoked verification: %v", err)
	}
	if consumed.Valid {
		t.Error("revocation marked an unredeemed action consumed")
	}

	if got := countEventsOfType(t, j, recordingFamilyEventType); got != 1 {
		t.Errorf("the second registered family ran %d times, want 1", got)
	}
	var actor, subject, outcome, metadata string
	var occurredAtMs int64
	if err := j.db.QueryRow(
		`SELECT actor_user_id, subject_user_id, outcome, occurred_at_ms, metadata_json
		 FROM security_events WHERE event_type = ?`, string(EventTypeAccountPasswordReset),
	).Scan(&actor, &subject, &outcome, &occurredAtMs, &metadata); err != nil {
		t.Fatalf("read the lifecycle security event: %v", err)
	}
	if actor != "u1" || subject != "u1" || outcome != OutcomeSuccess || occurredAtMs != redeemedAtMs {
		t.Errorf("event = (actor %s, subject %s, %s, %d), want (u1, u1, %s, %d)",
			actor, subject, outcome, occurredAtMs, OutcomeSuccess, redeemedAtMs)
	}
	var recorded lifecycleMetadata
	if err := json.Unmarshal([]byte(metadata), &recorded); err != nil {
		t.Fatalf("decode metadata %q: %v", metadata, err)
	}
	want := []CredentialFamily{FamilyBrowserSession, "plugin_session"}
	if !slices.Equal(recorded.RevokedFamilies, want) {
		t.Errorf("metadata revoked_families = %v, want %v", recorded.RevokedFamilies, want)
	}
}

// TestAConfirmedEmailChangeRevokesEverythingToo covers the second
// LifecycleEventType through the redemption that emits it, so neither
// constant is a value only a comment describes. The identity moves and the
// sessions established under the old one die with it.
func TestAConfirmedEmailChangeRevokesEverythingToo(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "old@example.com", "Owner", "active", "user", 1)
	ctx := context.Background()
	const farFuture = int64(999_999_999_999)
	seedSession(t, j, "u1", "old-identity", 1_000, farFuture)

	actions := j.AccountActions()
	change := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "new@example.com"), NowMs: 1_000})

	if _, err := actions.Redeem(ctx, auth.ActionChangeEmail, string(change.Token), 2_000,
		RevokingEveryCredential{
			Mutation: ReplaceEmailWithTarget{},
			Event:    EventTypeAccountEmailChanged,
		}); err != nil {
		t.Fatalf("Redeem: %v", err)
	}

	var email string
	if err := j.db.QueryRow(`SELECT email FROM users WHERE user_id = 'u1'`).Scan(&email); err != nil {
		t.Fatalf("read the account email: %v", err)
	}
	if email != "new@example.com" {
		t.Errorf("email = %q, want the proven target", email)
	}
	if revokedAtMs := sessionRevokedAtMs(t, j, "old-identity"); !revokedAtMs.Valid || revokedAtMs.Int64 != 2_000 {
		t.Errorf("session revoked_at_ms = %v, want 2000: a changed identity must not keep its old sessions", revokedAtMs)
	}
	if got := countEventsOfType(t, j, string(EventTypeAccountEmailChanged)); got != 1 {
		t.Errorf("%d email-change events, want 1", got)
	}
}

// TestRevokedSessionsAndActionsSurviveAReopen proves the revocation is
// durable columns rather than in-memory bookkeeping: a real process restart
// must not restore any of it.
func TestRevokedSessionsAndActionsSurviveAReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	seedUser(t, j, "u1", "durable@example.com", "Owner", "active", "user", 1)
	ctx := context.Background()
	const farFuture = int64(999_999_999_999)
	seedSession(t, j, "u1", "durable-session", 1_000, farFuture)
	actions := j.AccountActions()
	reset := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
	pending := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "new@example.com"), NowMs: 1_000})

	if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(reset.Token), 2_000,
		RevokingEveryCredential{
			Mutation: ReplacePasswordHash{Hash: "argon2id$new"},
			Event:    EventTypeAccountPasswordReset,
		}); err != nil {
		t.Fatalf("Redeem: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	if _, found, err := reopened.Sessions().Find(ctx, "durable-session", 3_000); err != nil || found {
		t.Errorf("Find after reopen = found=%v err=%v, want found=false", found, err)
	}
	if err := reopened.Sessions().commitAtRequestTime(ctx, "durable-session", []byte("resurrect"), 3_000, farFuture,
		&SessionOwner{UserID: "u1", AuthenticatedAtMs: 3_000}, "Browser"); !errors.Is(err, ErrSessionRevoked) {
		t.Errorf("Commit after reopen = %v, want ErrSessionRevoked", err)
	}
	if _, err := reopened.AccountActions().Redeem(ctx, auth.ActionChangeEmail, string(pending.Token), 3_000,
		ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
		t.Errorf("a revoked action was redeemable after reopen: %v", err)
	}
	if got := passwordHash(t, reopened, "u1"); got != "argon2id$new" {
		t.Errorf("password hash after reopen = %q, want the replacement", got)
	}
	if got := countEventsOfType(t, reopened, string(EventTypeAccountPasswordReset)); got != 1 {
		t.Errorf("%d lifecycle events after reopen, want 1", got)
	}
}

// TestAnInFlightSessionSaveCannotSurviveAFamilyRevocation is the session
// tombstone contract re-proved against the new revocation path: a request
// that loaded its session before the credential change and saves after it
// must be refused, not silently resurrected with a fresh expiry.
//
// The saving connection is a second *Journal over the same file, so this is
// the cross-process race rather than two goroutines sharing one pool.
func TestAnInFlightSessionSaveCannotSurviveAFamilyRevocation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	saver, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = saver.Close() })
	seedUser(t, saver, "u1", "inflight@example.com", "Owner", "active", "user", 1)
	changer, err := Open(path)
	if err != nil {
		t.Fatalf("Open second connection: %v", err)
	}
	t.Cleanup(func() { _ = changer.Close() })

	ctx := context.Background()
	const farFuture = int64(999_999_999_999)
	owner := &SessionOwner{UserID: "u1", AuthenticatedAtMs: 1_000}
	seedSession(t, saver, "u1", "in-flight", 1_000, farFuture)
	reset := mustIssue(t, changer.AccountActions(), NewAction{
		UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})

	loaded := make(chan struct{})
	allowSave := make(chan struct{})
	saveResult := make(chan error, 1)
	go func() {
		if _, found, err := saver.Sessions().Find(ctx, "in-flight", 1_500); err != nil || !found {
			saveResult <- fmt.Errorf("in-flight Find: found=%v err=%w", found, err)
			return
		}
		close(loaded)
		<-allowSave
		saveResult <- saver.Sessions().commitAtRequestTime(ctx, "in-flight", []byte("after"), 3_000, farFuture, owner, "Browser")
	}()

	<-loaded
	if _, err := changer.AccountActions().Redeem(ctx, auth.ActionResetPassword, string(reset.Token), 2_000,
		RevokingEveryCredential{
			Mutation: ReplacePasswordHash{Hash: "argon2id$new"},
			Event:    EventTypeAccountPasswordReset,
		}); err != nil {
		t.Fatalf("Redeem: %v", err)
	}
	close(allowSave)
	if err := <-saveResult; !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("in-flight Commit after revocation = %v, want ErrSessionRevoked", err)
	}
	if revokedAtMs := sessionRevokedAtMs(t, changer, "in-flight"); !revokedAtMs.Valid || revokedAtMs.Int64 != 2_000 {
		t.Errorf("revoked_at_ms = %v, want the unchanged 2000", revokedAtMs)
	}
	var data []byte
	if err := changer.db.QueryRow(
		`SELECT data FROM browser_sessions WHERE token_hash = 'in-flight'`).Scan(&data); err != nil {
		t.Fatalf("read session data: %v", err)
	}
	if string(data) != "data" {
		t.Errorf("session data = %q, want the original %q", data, "data")
	}
}

// -- rollback ----------------------------------------------------------------

// TestAFailingRevokerRollsBackTheWholeCredentialChange is the security
// property stated as a test: a family that refuses must leave NOTHING
// committed -- not the new password, not the consumed token, not the other
// families' revocations, not the sessions of the family that had already
// succeeded.
//
// The failing revoker is registered AFTER the two that write, so the
// transaction really has durable work to undo rather than failing before it
// started.
func TestAFailingRevokerRollsBackTheWholeCredentialChange(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "rollback@example.com", "Owner", "active", "user", 1)
	injected := errors.New("injected family failure")
	useCredentialFamilyRevokers(t,
		browserSessionFamily{}, recordingFamily{name: "plugin_session"}, failingFamily{err: injected})

	ctx := context.Background()
	const farFuture = int64(999_999_999_999)
	seedSession(t, j, "u1", "survivor", 1_000, farFuture)
	actions := j.AccountActions()
	reset := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
	pending := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "new@example.com"), NowMs: 1_000})

	if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(reset.Token), 2_000,
		RevokingEveryCredential{
			Mutation: ReplacePasswordHash{Hash: "argon2id$new"},
			Event:    EventTypeAccountPasswordReset,
		}); !errors.Is(err, injected) {
		t.Fatalf("Redeem error = %v, want the injected revoker failure", err)
	}

	if got := passwordHash(t, j, "u1"); got != "" {
		t.Errorf("password hash = %q, want none: a failed revocation committed the credential change", got)
	}
	if revokedAtMs := sessionRevokedAtMs(t, j, "survivor"); revokedAtMs.Valid {
		t.Errorf("session revoked_at_ms = %v, want null: an earlier family's revocation survived a later failure", revokedAtMs)
	}
	if got := countEventsOfType(t, j, recordingFamilyEventType); got != 0 {
		t.Errorf("%d marker events survived, want 0", got)
	}
	if got := countEventsOfType(t, j, string(EventTypeAccountPasswordReset)); got != 0 {
		t.Errorf("%d lifecycle events survived a failed revocation, want 0", got)
	}

	// Neither the consumed token nor the swept action was spent.
	useCredentialFamilyRevokers(t, browserSessionFamily{})
	if _, err := actions.Redeem(ctx, auth.ActionChangeEmail, string(pending.Token), 2_100, ConsumeOnly{}); err != nil {
		t.Errorf("the swept action should still be redeemable after rollback: %v", err)
	}
	if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(reset.Token), 2_100,
		RevokingEveryCredential{
			Mutation: ReplacePasswordHash{Hash: "argon2id$new"},
			Event:    EventTypeAccountPasswordReset,
		}); err != nil {
		t.Errorf("the rolled-back reset action should still be redeemable: %v", err)
	}
}

// TestRevokingRedemptionRollsBackFromEveryStage covers the boundaries the
// injected-revoker test cannot reach: after every family has been revoked,
// and after the success event has been written. Both must leave the
// Account exactly as it was.
func TestRevokingRedemptionRollsBackFromEveryStage(t *testing.T) {
	for _, stage := range revokingActionStages {
		t.Run(string(stage), func(t *testing.T) {
			j := newTestJournal(t)
			seedUser(t, j, "u1", "stages@example.com", "Owner", "active", "user", 1)
			ctx := context.Background()
			const farFuture = int64(999_999_999_999)
			seedSession(t, j, "u1", "stage-session", 1_000, farFuture)
			actions := j.AccountActions()
			reset := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
			pending := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
				Target: verifyTarget(t, "new@example.com"), NowMs: 1_000})

			injected := errors.New("injected failure")
			failActionStage(t, stage, injected)
			if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(reset.Token), 2_000,
				RevokingEveryCredential{
					Mutation: ReplacePasswordHash{Hash: "argon2id$new"},
					Event:    EventTypeAccountPasswordReset,
				}); !errors.Is(err, injected) {
				t.Fatalf("Redeem error = %v, want the injected failure (was stage %q reached?)", err, stage)
			}

			if got := passwordHash(t, j, "u1"); got != "" {
				t.Errorf("password hash = %q, want none", got)
			}
			if revokedAtMs := sessionRevokedAtMs(t, j, "stage-session"); revokedAtMs.Valid {
				t.Errorf("session revoked_at_ms = %v, want null", revokedAtMs)
			}
			if got := countEventsOfType(t, j, string(EventTypeAccountPasswordReset)); got != 0 {
				t.Errorf("%d lifecycle events survived, want 0", got)
			}

			actionStageHook = nil
			if _, err := actions.Redeem(ctx, auth.ActionChangeEmail, string(pending.Token), 2_100, ConsumeOnly{}); err != nil {
				t.Errorf("the swept action should still be redeemable after rollback: %v", err)
			}
		})
	}
}

// -- caller mistakes ---------------------------------------------------------

func TestRevokingEveryCredentialRefusesMisconfiguration(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "misconfig@example.com", "Owner", "active", "user", 1)
	actions := j.AccountActions()
	ctx := context.Background()

	t.Run("an event type outside the allowlist", func(t *testing.T) {
		issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
		if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(issued.Token), 1_100,
			RevokingEveryCredential{
				Mutation: ReplacePasswordHash{Hash: "argon2id$new"},
				Event:    "account.something_else",
			}); !errors.Is(err, ErrUnknownLifecycleEvent) {
			t.Fatalf("Redeem error = %v, want ErrUnknownLifecycleEvent", err)
		}
		if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(issued.Token), 1_200, ConsumeOnly{}); err != nil {
			t.Errorf("the refused redemption burned the token: %v", err)
		}
	})

	t.Run("a purpose the wrapped mutation does not authorize", func(t *testing.T) {
		issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionVerifyEmail,
			Target: verifyTarget(t, "misconfig@example.com"), NowMs: 1_000})
		if _, err := actions.Redeem(ctx, auth.ActionVerifyEmail, string(issued.Token), 1_100,
			RevokingEveryCredential{
				Mutation: ReplacePasswordHash{Hash: "argon2id$new"},
				Event:    EventTypeAccountPasswordReset,
			}); !errors.Is(err, ErrActionMutationUnauthorized) {
			t.Fatalf("Redeem error = %v, want ErrActionMutationUnauthorized: wrapping must not widen authority", err)
		}
	})

	t.Run("no wrapped mutation at all", func(t *testing.T) {
		issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
		if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(issued.Token), 1_100,
			RevokingEveryCredential{Event: EventTypeAccountPasswordReset},
		); !errors.Is(err, ErrActionMutationUnauthorized) {
			t.Fatalf("Redeem error = %v, want ErrActionMutationUnauthorized", err)
		}
	})
}

// TestRevokeAccountAccessRefusesAnUnownedSweep keeps the owner predicate a
// precondition rather than an accident of the callers that happen to exist:
// an empty owner would otherwise be a WHERE clause matching nothing, which
// looks exactly like a successful revocation.
func TestRevokeAccountAccessRefusesAnUnownedSweep(t *testing.T) {
	j := newTestJournal(t)
	ctx := context.Background()
	err := withImmediateTx(ctx, j.db, func(ctx context.Context, conn *sql.Conn) error {
		if _, err := revokeAccountAccess(ctx, conn, "", 1_000); !errors.Is(err, ErrNoOwner) {
			t.Errorf("revokeAccountAccess with no owner = %v, want ErrNoOwner", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("transaction: %v", err)
	}
}

// -- the revoking transitions ------------------------------------------------

// revokingTransition is one Account lifecycle change that redeems through
// RevokingEveryCredential, named and applied. Every credential family must
// be closed by ALL of them, so a family-focused test proves its contract by
// ranging over revokingTransitions rather than restating the list: a
// transition reachable through one path but not the others would be a hole
// in exactly one lifecycle.
//
// revoke seeds whatever the transition needs beyond the Account itself
// (an issued action, an expected password hash) and applies the change at
// nowMs against the Account named "alice".
type revokingTransition struct {
	name   string
	revoke func(t *testing.T, j *Journal, nowMs int64)
}

// newRevocableTestJournal is the Account state every revokingTransition
// expects: "alice", one Linked device, and the password credential whose
// hash the password-change transition presents as ExpectedHash. Seeding it
// here rather than restating the precondition in each family's table keeps
// the transitions runnable by construction -- a table that seeded a
// different hash would fail inside ChangePassword rather than saying so.
func newRevocableTestJournal(t *testing.T) *Journal {
	t.Helper()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedDevice(t, j, "alice", "device-a")
	if _, err := j.db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('alice', 'old', 1)`,
	); err != nil {
		t.Fatalf("seed password credential: %v", err)
	}
	return j
}

// revokingTransitions is every revoking transition this build has. A new
// one (deactivation, administrator disable, deletion, explicit
// administrative revocation) belongs HERE, so that every
// family's table picks it up at once instead of one of them silently losing
// coverage.
//
// Each transition expects the Journal newRevocableTestJournal returns.
func revokingTransitions() []revokingTransition {
	ctx := context.Background()
	return []revokingTransition{
		{
			name: "password reset",
			revoke: func(t *testing.T, j *Journal, nowMs int64) {
				t.Helper()
				actions := j.AccountActions()
				reset := mustIssue(t, actions, NewAction{UserID: "alice", Purpose: auth.ActionResetPassword, NowMs: 1_000})
				if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(reset.Token), nowMs,
					RevokingEveryCredential{
						Mutation: ReplacePasswordHash{Hash: "new"},
						Event:    EventTypeAccountPasswordReset,
					}); err != nil {
					t.Fatalf("Redeem reset: %v", err)
				}
			},
		},
		{
			name: "password change",
			revoke: func(t *testing.T, j *Journal, nowMs int64) {
				t.Helper()
				if err := j.Accounts().ChangePassword(ctx, PasswordChange{
					UserID: "alice", ExpectedHash: "old", NewHash: "new", NowMs: nowMs,
				}); err != nil {
					t.Fatalf("ChangePassword: %v", err)
				}
			},
		},
		{
			name: "confirmed email change",
			revoke: func(t *testing.T, j *Journal, nowMs int64) {
				t.Helper()
				actions := j.AccountActions()
				change := mustIssue(t, actions, NewAction{UserID: "alice", Purpose: auth.ActionChangeEmail,
					Target: verifyTarget(t, "new@example.com"), NowMs: 1_000})
				if _, err := actions.Redeem(ctx, auth.ActionChangeEmail, string(change.Token), nowMs,
					RevokingEveryCredential{
						Mutation: ReplaceEmailWithTarget{},
						Event:    EventTypeAccountEmailChanged,
					}); err != nil {
					t.Fatalf("Redeem email change: %v", err)
				}
			},
		},
		{
			name: "sign out everywhere",
			revoke: func(t *testing.T, j *Journal, nowMs int64) {
				t.Helper()
				caller := seedSession(t, j, "alice", "alice-signing-out", 1, 999_999_999_999)
				if err := j.Accounts().SignOutEverywhere(ctx, SignOut{
					UserID: "alice", BrowserSessionHash: caller, NowMs: nowMs,
				}); err != nil {
					t.Fatalf("SignOutEverywhere: %v", err)
				}
			},
		},
	}
}
