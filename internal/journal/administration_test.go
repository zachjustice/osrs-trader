package journal

import (
	"maps"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

func TestAdministrationRetiresAccessAndPreservesBilling(t *testing.T) {
	for _, action := range []AdministrationAction{AdminDisable, AdminEnable, AdminRevoke} {
		t.Run(string(action), func(t *testing.T) {
			s := newSignOutScene(t)
			j := s.j
			if _, err := j.db.Exec(`INSERT INTO password_credentials VALUES ('alice','original',1);
				INSERT INTO billing_accounts(user_id,customer_id,subscription_id,subscription_status,capacity)
				VALUES ('alice','customer','subscription','active',3)`); err != nil {
				t.Fatal(err)
			}
			if action == AdminEnable {
				// An older manual disable could have left credentials live.
				if _, err := j.db.Exec(`UPDATE users SET status='disabled' WHERE user_id='alice'`); err != nil {
					t.Fatal(err)
				}
			}
			billing := dumpRows(t, j, `SELECT * FROM billing_accounts`)
			before := journalRows(t, j)
			req := AdministrationRequest{Action: action, UserID: "alice", Reason: "access review"}
			preview, err := req.Preview(t.Context(), j.JournalPath, 2_000)
			if err != nil || journalRows(t, j) != before {
				t.Fatalf("preview changed the journal or failed: %v", err)
			}
			got, err := req.Apply(t.Context(), j.JournalPath, "operator", uuid.New(), 2_000)
			if err != nil || !reflect.DeepEqual(got, preview) {
				t.Fatalf("apply: %+v, want %+v, error %v", got, preview, err)
			}
			want := auth.StatusActive
			if action == AdminDisable {
				want = auth.StatusDisabled
			}
			user, err := j.Accounts().LookupUser("alice")
			if err != nil || user == nil || user.Status != want || !user.EmailVerified || passwordHash(t, j, "alice") != "original" {
				t.Fatalf("Account after %s: %+v, %v", action, user, err)
			}
			if dumpRows(t, j, `SELECT * FROM billing_accounts`) != billing || refreshRows(t, j, `SELECT count(*) FROM billing_cancellations`) != 0 {
				t.Fatal("administration changed billing")
			}
			if countEventsOfType(t, j, "operator."+string(action)) != 1 {
				t.Fatal("missing operator event")
			}
			s.assertAccessRetired(t, 2_000)
		})
	}
}

func TestAdministrationGuardsAccountTransitions(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "admin", "admin@example.com", "Admin", "active", "admin", 1)
	seedUser(t, j, "other", "other@example.com", "Other", "pending", "admin", 1)
	seedUser(t, j, "closed", "closed@example.com", "Closed", "deactivated", "user", 1)
	seedUser(t, j, "restored", "restored@example.com", "Restored", "disabled", "user", 1)
	if _, err := j.db.Exec(`INSERT INTO password_credentials VALUES ('other','original',1)`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id     auth.UserID
		action AdministrationAction
		want   auth.Status
	}{
		{"admin", AdminDisable, ""},
		{"other", AdminEnable, ""},
		{"closed", AdminDisable, ""},
		{"closed", AdminEnable, ""},
		{"restored", AdminEnable, ""},
		{"other", AdminDisable, auth.StatusDisabled},
		{"other", AdminEnable, auth.StatusPending},
		{"admin", AdminRevoke, auth.StatusActive},
	} {
		before := journalRows(t, j)
		req := AdministrationRequest{Action: tc.action, UserID: tc.id, Reason: "access review"}
		_, previewErr := req.Preview(t.Context(), j.JournalPath, 2_000)
		_, err := req.Apply(t.Context(), j.JournalPath, "operator", uuid.New(), 2_000)
		if tc.want == "" {
			if previewErr == nil || err == nil || journalRows(t, j) != before {
				t.Fatalf("%s %s must refuse without mutation: %v %v", tc.action, tc.id, previewErr, err)
			}
			continue
		}
		user, lookupErr := j.Accounts().LookupUser(tc.id)
		if previewErr != nil || err != nil || lookupErr != nil || user.Status != tc.want {
			t.Fatalf("%s %s: %+v, %v %v %v", tc.action, tc.id, user, previewErr, err, lookupErr)
		}
	}
	// A second active administrator allows a disable. The first admin's
	// verified address remains eligible for reset even without a password.
	seedUser(t, j, "second", "second@example.com", "Second", "active", "admin", 1)
	for _, action := range []AdministrationAction{AdminDisable, AdminEnable} {
		req := AdministrationRequest{Action: action, UserID: "admin", Reason: "access review"}
		if _, err := req.Apply(t.Context(), j.JournalPath, "operator", uuid.New(), 2_000); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAdministrationRollsBackWhenAuditFails(t *testing.T) {
	s := newSignOutScene(t)
	if _, err := s.j.db.Exec(`CREATE TRIGGER reject_operator_event BEFORE INSERT ON security_events
		WHEN NEW.event_type LIKE 'operator.%' BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	before := journalRows(t, s.j)
	for _, req := range []AdministrationRequest{
		{Action: AdminDisable, UserID: "alice", Reason: "incident"},
		{Action: AdminRevoke, UserID: "alice", Reason: "incident"},
		{Action: AdminCleanup, Reason: "retention"},
	} {
		if _, err := req.Apply(t.Context(), s.j.JournalPath, "operator", uuid.New(), 100*testDayMs); err == nil || journalRows(t, s.j) != before {
			t.Fatalf("%s failed to roll back after audit failure", req.Action)
		}
	}
	s.assertAliceUntouched(t)
}

func TestAdministrationRollsBackIncompleteRevocation(t *testing.T) {
	s := newSignOutScene(t)
	if _, err := s.j.db.Exec(`CREATE TRIGGER skip_grant BEFORE UPDATE ON plugin_authorizations
		BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	before := journalRows(t, s.j)
	req := AdministrationRequest{Action: AdminDisable, UserID: "alice", Reason: "incident"}
	if _, err := req.Apply(t.Context(), s.j.JournalPath, "operator", uuid.New(), 2_000); err == nil || journalRows(t, s.j) != before {
		t.Fatal("disabled an Account without retiring its approved grant")
	}
}

func TestAdministrationCleanupRetentionAndLimits(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "alice", "alice@example.com", "Alice", "active", "user", 1)
	const now = 100 * testDayMs
	marker := uuid.New()
	if _, err := j.db.Exec(`INSERT INTO security_events(event_id,occurred_at_ms,event_type,outcome,metadata_json)
		VALUES (?,1,'operator.cleanup','success','{}'),('boundary',?,'operator.revoke','success','{}')`, marker.String(), now-90*testDayMs); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`WITH RECURSIVE batch(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM batch WHERE n<257)
		INSERT INTO security_events(event_id,occurred_at_ms,event_type,outcome,metadata_json)
		SELECT 'event'||n,1,'operator.revoke','success','{}' FROM batch;
		WITH RECURSIVE batch(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM batch WHERE n<257)
		INSERT INTO account_actions(action_id,user_id,token_hash,purpose,created_at_ms,expires_at_ms)
		SELECT 'action'||n,'alice','reset'||n,'reset_password',1,2 FROM batch`); err != nil {
		t.Fatal(err)
	}
	req := AdministrationRequest{Action: AdminCleanup, Reason: "retention"}
	before := journalRows(t, j)
	if _, err := req.Apply(t.Context(), j.JournalPath, "operator", marker, now); err == nil || journalRows(t, j) != before {
		t.Fatal("cleanup reused an existing event ID")
	}
	preview, err := req.Preview(t.Context(), j.JournalPath, now)
	if err != nil || journalRows(t, j) != before {
		t.Fatalf("preview changed the journal or failed: %v", err)
	}
	got, err := req.Apply(t.Context(), j.JournalPath, "operator", uuid.New(), now)
	if err != nil || !maps.Equal(got.Cleanup, preview.Cleanup) || got.Cleanup["security_events"] != 256 || got.Cleanup["account_actions"] != 256 {
		t.Fatalf("preview %+v applied %+v: %v", preview, got, err)
	}
	again, err := req.Apply(t.Context(), j.JournalPath, "operator", uuid.New(), now)
	if err != nil || again.Cleanup["security_events"] != 2 || again.Cleanup["account_actions"] != 1 {
		t.Fatalf("second batch: %+v, %v", again, err)
	}
	if refreshRows(t, j, `SELECT count(*) FROM security_events WHERE event_id='boundary'`) != 1 || countEventsOfType(t, j, "operator.cleanup") != 2 {
		t.Fatal("removed audit events within retention")
	}
}

func TestAdministrationCleanupKeepsReplacementChain(t *testing.T) {
	ctx := t.Context()
	j := newTestJournal(t)
	seedUser(t, j, "alice", "alice@example.com", "Alice", "active", "user", 1)
	actions := j.AccountActions()
	issue := func(at int64) IssuedAction {
		return mustIssue(t, actions, NewAction{UserID: "alice", Purpose: auth.ActionResetPassword, NowMs: at})
	}
	delivered := issue(1_000)
	if err := actions.MarkDelivered(ctx, delivered.Action); err != nil {
		t.Fatal(err)
	}
	middle := issue(2_000)
	latest := issue(3_000)
	if err := actions.WithdrawUndelivered(ctx, middle.Action, 3_100); err != nil {
		t.Fatal(err)
	}

	req := AdministrationRequest{Action: AdminCleanup, Reason: "retention"}
	preview, err := req.Preview(ctx, j.JournalPath, 3_200)
	if err != nil {
		t.Fatal(err)
	}
	got, err := req.Apply(ctx, j.JournalPath, "operator", uuid.New(), 3_200)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(preview.Cleanup, got.Cleanup) || got.Cleanup["account_actions"] != 0 {
		t.Errorf("cleanup while a replacement is pending: preview %+v, applied %+v", preview, got)
	}

	if err := actions.WithdrawUndelivered(ctx, latest.Action, 3_300); err != nil {
		t.Fatal(err)
	}
	if _, err := actions.Redeem(ctx, delivered.Purpose, string(delivered.Token), 3_400, ConsumeOnly{}); err != nil {
		t.Fatalf("lost the delivered reset after both replacements were refused: %v", err)
	}
	got, err = req.Apply(ctx, j.JournalPath, "operator", uuid.New(), 3_500)
	if err != nil || got.Cleanup["account_actions"] != 2 {
		t.Fatalf("cleanup after both refusals: %+v, %v", got, err)
	}
}

func TestAdministrationCleanupCollectsExpiredChainAcrossBatches(t *testing.T) {
	ctx := t.Context()
	j := newTestJournal(t)
	seedUser(t, j, "alice", "alice@example.com", "Alice", "active", "user", 1)
	actions := j.AccountActions()
	for at := int64(1_000); at <= 3_000; at += 1_000 {
		reset := mustIssue(t, actions, NewAction{UserID: "alice", Purpose: auth.ActionResetPassword, NowMs: at})
		if err := actions.MarkDelivered(ctx, reset.Action); err != nil {
			t.Fatal(err)
		}
	}
	req := AdministrationRequest{Action: AdminCleanup, Reason: "retention"}
	for _, remaining := range []int{2, 1, 0} {
		got, err := req.Apply(ctx, j.JournalPath, "operator", uuid.New(), testDayMs)
		if err != nil || got.Cleanup["account_actions"] != 1 {
			t.Fatalf("cleanup with %d expired links: %+v, %v", remaining+1, got, err)
		}
		if count := refreshRows(t, j, "SELECT count(*) FROM account_actions"); count != remaining {
			t.Fatalf("%d expired links remain, want %d", count, remaining)
		}
	}
}

func TestAdministrationCleanupPreservesLiveAccess(t *testing.T) {
	s := newSignOutScene(t)
	j := s.j
	seedSession(t, j, "", "expired", 1, 2_000)
	seedSession(t, j, "", "live", 1, 2_001)
	if _, err := j.db.Exec(`UPDATE browser_sessions SET expires_at_ms=2000,revoked_at_ms=1700 WHERE token_hash='alice-other';
		UPDATE plugin_sessions SET expires_at_ms=2000 WHERE user_id='bob';
		UPDATE plugin_access_tokens SET expires_at_ms=2000 WHERE user_id='alice' AND created_at_ms=1000;
		UPDATE plugin_refresh_recoveries SET expires_at_ms=2000;
		UPDATE account_actions SET expires_at_ms=2000 WHERE user_id='bob';
		UPDATE plugin_authorizations SET request_expires_at_ms=2000;
		UPDATE plugin_authorizations SET code_expires_at_ms=2000 WHERE status='consumed'`); err != nil {
		t.Fatal(err)
	}
	req := AdministrationRequest{Action: AdminCleanup, Reason: "retention"}
	got, err := req.Apply(t.Context(), j.JournalPath, "operator", uuid.New(), 2_000)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"browser_sessions", "plugin_sessions", "plugin_access_tokens", "plugin_refresh_recoveries", "account_actions", "plugin_authorizations"} {
		if got.Cleanup[table] != 1 {
			t.Errorf("%s removed %d parent rows, want 1", table, got.Cleanup[table])
		}
	}
	if !sessionRevokedAtMs(t, j, s.otherBrowser).Valid || refreshRows(t, j, `SELECT count(*) FROM browser_sessions WHERE token_hash='live'`) != 1 {
		t.Fatal("removed an owned Browser tombstone or a live anonymous session")
	}
	if refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens WHERE user_id='bob'`) != 0 || refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens WHERE user_id='alice'`) != s.aliceRefreshDigests {
		t.Fatal("refresh evidence must follow session lifetime")
	}
	if _, err := j.PluginCredentials().Authenticate(t.Context(), string(s.rotated.AccessToken), 2_001); err != nil {
		t.Fatalf("live Plugin access: %v", err)
	}
	if _, err := j.PluginCredentials().ExchangeCode(t.Context(), redeemPluginRequest(s.unredeemed, 2_001)); err != nil {
		t.Fatalf("live approval after request expiry: %v", err)
	}
	if _, err := j.AccountActions().Redeem(t.Context(), s.reset.Purpose, string(s.reset.Token), 2_001, ConsumeOnly{}); err != nil {
		t.Fatalf("live reset: %v", err)
	}
}

func TestAdministrationRequiresPermanentRetirement(t *testing.T) {
	s := newSignOutScene(t)
	// Retiring a link at the operator's clock would leave it usable by
	// a request that sampled its clock before waiting on the write lock.
	if _, err := s.j.db.Exec(`CREATE TRIGGER keep_prior_expiry AFTER UPDATE OF expires_at_ms ON account_actions
		WHEN NEW.expires_at_ms = NEW.created_at_ms BEGIN
			UPDATE account_actions SET expires_at_ms=2000 WHERE action_id=NEW.action_id;
		END`); err != nil {
		t.Fatal(err)
	}
	before := journalRows(t, s.j)
	req := AdministrationRequest{Action: AdminRevoke, UserID: "alice", Reason: "incident"}
	if _, err := req.Apply(t.Context(), s.j.JournalPath, "operator", uuid.New(), 2_000); err == nil || journalRows(t, s.j) != before {
		t.Fatal("reported revocation while a prior link retained a nonempty validity interval")
	}
}
