package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// The SCS store is reached after password verification. Finish another
// writer's transaction at that boundary, without a race against the clock.
type interleavedLoginStore struct {
	*sessionStore
	beforeCommit func()
}

func (st *interleavedLoginStore) CommitCtx(ctx context.Context, hash string, data []byte, expiry time.Time) error {
	st.beforeCommit()
	return st.sessionStore.CommitCtx(ctx, hash, data, expiry)
}

func TestLoginRejectsSupersededCredentialsAtCommit(t *testing.T) {
	const replacement = "secret words for a replacement password"
	const changedEmail = "changed@example.com"
	hashPassword := func(password string) auth.EncodedHash {
		hash, err := auth.HashPassword([]byte(password))
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}
	originalHash, newHash := hashPassword(authTestPassword), hashPassword(replacement)

	for _, change := range []string{"password reset", "password change", "email change", "disabled", "deactivated", "activation", "eligibility only", "Test Account rotation"} {
		t.Run(change, func(t *testing.T) {
			s := secureTestServer(t)
			other := openJournal(t, s.journalPath)
			ctx := t.Context()
			email, id := "login@example.com", auth.UserID("login")
			switch change {
			case "Test Account rotation":
				batch, err := other.Accounts().ProvisionTestAccounts(ctx, 1, []auth.EncodedHash{originalHash}, nowMS())
				if err != nil {
					t.Fatal(err)
				}
				email, id = batch[0].Email, batch[0].UserID
			case "activation", "eligibility only":
				seedCredential(t, s.journalPath, id, email, authTestPassword, "pending", false)
			default:
				seedCredential(t, s.journalPath, id, email, authTestPassword, "active", true)
			}

			seedCredential(t, s.journalPath, "bystander", "bystander@example.com", authTestPassword, "active", true)
			browser := newAuthClient(t, s)
			login := func(email, password string) []byte { return loginBody("  "+strings.ToUpper(email)+"  ", password) }
			if rr := browser.postCSRF("/api/auth/login", login("bystander@example.com", authTestPassword)); rr.Code != http.StatusOK {
				t.Fatalf("prior login = %d: %s", rr.Code, rr.Body)
			}
			wrong := browser.postCSRF("/api/auth/login", login(email, "incorrect"))
			if wrong.Code != http.StatusUnauthorized {
				t.Fatalf("wrong password = %d", wrong.Code)
			}

			currentEmail, currentPassword := email, authTestPassword
			interleaved := false
			store := s.sessions.Store.(*sessionStore)
			s.sessions.Store = &interleavedLoginStore{sessionStore: store, beforeCommit: func() {
				interleaved = true
				now := nowMS()
				actions := other.AccountActions()
				issue := func(purpose auth.ActionPurpose, target *auth.NormalizedEmail) string {
					issued, err := actions.Issue(ctx, journal.NewAction{UserID: id, Purpose: purpose, Target: target, NowMs: now})
					if err != nil {
						t.Fatal(err)
					}
					return string(issued.Token)
				}
				var err error
				switch change {
				case "password reset":
					token := issue(auth.ActionResetPassword, nil)
					_, err = actions.Redeem(ctx, auth.ActionResetPassword, token, now, journal.RevokingEveryCredential{
						Mutation: journal.ReplacePasswordHash{Hash: newHash},
						Event:    journal.EventTypeAccountPasswordReset,
					})
					currentPassword = replacement
				case "password change":
					cred, lookupErr := other.Accounts().LookupCredentialByUserID(id)
					if lookupErr != nil || cred == nil {
						t.Fatal(lookupErr)
					}
					err = other.Accounts().ChangePassword(ctx, journal.PasswordChange{
						UserID: id, ExpectedHash: cred.Hash, NewHash: newHash, NowMs: now,
					})
					currentPassword = replacement
				case "email change":
					target, normalizeErr := auth.NormalizeEmail(changedEmail)
					if normalizeErr != nil {
						t.Fatal(normalizeErr)
					}
					_, err = actions.ConfirmEmailChange(ctx, issue(auth.ActionChangeEmail, &target), now)
					currentEmail = changedEmail
				case "disabled", "deactivated":
					_, err = openJournalFile(t, s.journalPath).Exec("UPDATE users SET status=? WHERE user_id=?", change, string(id))
				case "activation":
					target, normalizeErr := auth.NormalizeEmail(email)
					if normalizeErr != nil {
						t.Fatal(normalizeErr)
					}
					token := issue(auth.ActionVerifyEmail, &target)
					_, err = actions.Redeem(ctx, auth.ActionVerifyEmail, token, now, journal.ActivateVerifiedAccount{Hash: newHash})
					currentPassword = replacement
				case "eligibility only":
					// Isolate eligibility from password replacement. A proof
					// obtained while pending cannot start an active session.
					_, err = openJournalFile(t, s.journalPath).Exec("UPDATE users SET status='active', email_verified_at_ms=? WHERE user_id=?", now, string(id))
				case "Test Account rotation":
					_, err = other.Accounts().ProvisionTestAccounts(ctx, 1, []auth.EncodedHash{newHash}, now)
					currentPassword = replacement
				}
				if err != nil {
					t.Fatal(err)
				}
			}}
			rr := browser.postCSRF("/api/auth/login", login(email, authTestPassword))
			s.sessions.Store = store
			if !interleaved {
				t.Fatal("password proof never reached session commit")
			}
			if rr.Code != wrong.Code || rr.Body.String() != wrong.Body.String() {
				t.Errorf("stale login = %d %s, want ordinary wrong-password response", rr.Code, rr.Body)
			}
			for _, cookie := range rr.Result().Cookies() {
				if cookie.Name == browserSessionCookieName {
					t.Error("stale login wrote a Browser session cookie")
				}
			}
			if sessions, err := other.Sessions().ListActive(ctx, id, "", nowMS()); err != nil || len(sessions) != 0 {
				t.Errorf("target has %d active sessions, err = %v", len(sessions), err)
			}
			me := browser.do(http.MethodGet, "/api/me", nil, nil)
			if me.Code != http.StatusOK || decode[meResponse](t, me.Body.Bytes()).User.UserID != "bystander" {
				t.Errorf("failed login disturbed prior session: %d %s", me.Code, me.Body)
			}
			if change == "disabled" || change == "deactivated" {
				return
			}
			fresh := newAuthClient(t, s)
			if rr := fresh.postCSRF("/api/auth/login", login(currentEmail, currentPassword)); rr.Code != http.StatusOK {
				t.Fatalf("current login = %d: %s", rr.Code, rr.Body)
			}
			if rr := fresh.do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusOK || decode[meResponse](t, rr.Body.Bytes()).User.UserID != string(id) {
				t.Errorf("current session = %d: %s", rr.Code, rr.Body)
			}
		})
	}
}
