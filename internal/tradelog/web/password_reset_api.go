package web

// password_reset_api.go is issue #78's two-endpoint forgotten-password
// recovery: POST /api/auth/password/reset-request mails a single-use,
// 30-minute reset link to an eligible Account's registered address, and the
// public POST /api/auth/password/reset redeems that link's token to replace
// the password without ever creating a session.
//
// Both endpoints are public. Neither takes a Browser session: a person who
// forgot their password is, by definition, not signed in, and a reset link
// carries its whole authority in the token it redeems through
// journal.AccountActions.Redeem(auth.ActionResetPassword, ...,
// journal.RevokingEveryCredential{...}) -- one transaction that rechecks
// Account eligibility, replaces the password hash, closes every credential
// family and outstanding action, and appends the audit event, or commits
// nothing at all. That composition already exists (issue #71's actions,
// issue #72's revocation registry); this file is the HTTP surface over it,
// the same shape issue #75's email-change request/confirm pair and issue
// #76's PUT /api/me/password already established.
//
// Three rules run through every branch below:
//
//   - Nothing a submitter sends distinguishes an existing Account from an
//     absent one, or a pending/active one from a deactivated/disabled one.
//     Every case answers the same generic 202 Message, and only an eligible
//     pending or active Account gets an issued action and a sent message;
//     see requestPasswordResetAcceptedMessage.
//
//     One difference does remain, and it is worth naming rather than
//     implying otherwise: an ineligible or absent address returns 202
//     without ever touching the mail transport, while an eligible address
//     only reaches 202 if Transport.Send succeeds -- a failing or degraded
//     transport turns an eligible request into a 503 unavailable that an
//     ineligible one can never produce. Unlike the authenticated email
//     change (email_change_api.go), this route is public: the caller need
//     not hold any credential to submit an address, so this residual is the
//     one enumeration channel of consequence here, not a secondary one.
//     Closing it would mean taking delivery off the synchronous response
//     path entirely -- a bigger change than this endpoint's scope, and the
//     same trade email_change_api.go declines for its own request side. The
//     per-address, per-email-hash send budget (mail.Limiters.AllowSend)
//     bounds how often it can be sampled, the same defense that budget
//     already provides against everything else this handler could leak.
//   - Redemption's password bounds (auth.ValidatePassword) are checked
//     BEFORE auth.HashPassword's Argon2id work runs, exactly as
//     handleChangePassword orders its own check before its own hash: a
//     submitter who sends a password outside 15-128 Unicode characters
//     never makes this server pay for the expensive path. The bearer is
//     held to the same ordering: auth.ParseActionToken's cheap
//     length-and-alphabet check runs before HashPassword too, so a token
//     that was never going to parse -- and Redeem would reject regardless --
//     cannot be used to force Argon2id work merely by pairing it with an
//     in-bounds password.
//   - Every way redemption can fail for a bearer -- unknown, malformed,
//     expired, superseded, consumed, wrong-purpose, raced, or an Account no
//     longer eligible -- returns the one generic 422 invalid_action
//     (journal.ErrInvalidAction), and success creates no session: a person
//     who reset a password must sign in with it explicitly.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/mail"
)

type requestPasswordResetRequest struct {
	Email string `json:"email"`
}

// resetPasswordRequest documents the redemption body's shape for Swagger.
// The handler decodes through resetPasswordWire instead, which retains the
// raw JSON string tokens for byte-exact password decoding and closed-field
// checking -- the same split password_api.go's changePasswordRequest and
// changePasswordWire keep.
type resetPasswordRequest struct {
	Token       string `json:"token" binding:"required"`
	NewPassword string `json:"new_password" binding:"required"`
}

// resetPasswordWire retains both JSON string tokens until strict decoding,
// for the same reason changePasswordWire (password_api.go) does: a new
// password must be accepted byte for byte, so its raw quoted form is kept
// until decodeStrictJSONString converts it without encoding/json's
// replacement-rune behavior for invalid UTF-8 or unpaired surrogates.
type resetPasswordWire struct {
	Token       json.RawMessage `json:"token"`
	NewPassword json.RawMessage `json:"new_password"`
}

// UnmarshalJSON makes the two-member request grammar closed, exactly like
// changePasswordWire: encoding/json's ordinary struct decoding keeps the
// last of a duplicate key, and a credential replacement must instead reject
// a duplicate token or new_password value outright.
func (r *resetPasswordWire) UnmarshalJSON(data []byte) error {
	r.Token, r.NewPassword = nil, nil
	dec := json.NewDecoder(bytes.NewReader(data))
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return errors.New("password reset body must be a JSON object")
	}
	seenToken, seenNew := false, false
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		field, ok := token.(string)
		if !ok {
			return errors.New("password reset body field name is not a string")
		}
		switch field {
		case "token":
			if seenToken {
				return fmt.Errorf("json: duplicate field %q", field)
			}
			if err := dec.Decode(&r.Token); err != nil {
				return err
			}
			seenToken = true
		case "new_password":
			if seenNew {
				return fmt.Errorf("json: duplicate field %q", field)
			}
			if err := dec.Decode(&r.NewPassword); err != nil {
				return err
			}
			seenNew = true
		default:
			return fmt.Errorf("json: unknown field %q", field)
		}
	}
	token, err = dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '}' {
		return errors.New("password reset body did not end as a JSON object")
	}
	return nil
}

// maxPasswordResetRequestBodyBytes is a per-route cap far smaller than
// maxRequestBody, like maxEmailChangeBodyBytes: this body is one short
// string.
const maxPasswordResetRequestBodyBytes = 4 << 10

// maxPasswordResetBodyBytes bounds the redemption body. Unlike
// maxChangePasswordBodyBytes it carries only ONE value bounded by
// auth.MaxPasswordBytes (1024 bytes) rather than two, plus a fixed
// 43-character token, so it needs a smaller margin for encoding/json's
// \uXXXX escaping of a legitimate maximal password.
const maxPasswordResetBodyBytes = 8 << 10

const passwordResetBodyMalformedDetail = `Body must be exactly {"token":string,"new_password":string}.`

// requestPasswordResetAcceptedMessage is the ONE answer
// POST /api/auth/password/reset-request gives once a request is accepted --
// whether a link was actually sent or the named address turned out to be
// absent, pending-but-ineligible in some other way, deactivated, or
// disabled. It describes what to do next without asserting delivery, for
// the same reason emailChangeAcceptedMessage does.
const requestPasswordResetAcceptedMessage = "If that email is registered and eligible, a password reset link has been sent to it. " +
	"The link expires in 30 minutes."

// eligibleForPasswordReset reports whether status may receive a reset
// action: pending (an unverified Account may still have forgotten its
// password) and active. Deactivated and disabled Accounts are excluded in
// both directions -- issue #5's "Password reset checks the current Account
// status again during redemption" -- and are re-checked at redemption time
// by journal.ReplacePasswordHash's own requireLiveAccount, so an Account
// that changes status between the request and a still-live token is refused
// there too.
func eligibleForPasswordReset(status auth.Status) bool {
	switch status {
	case auth.StatusPending, auth.StatusActive:
		return true
	default:
		return false
	}
}

// @Summary      Request a password reset link
// @Description  Public, requires X-CSRF-Token. No query parameters. Body exactly {"email": string}. Sends a single-use reset link, valid 30 minutes, to the address when it belongs to a pending or active Account; the response is the same generic 202 for an absent, pending, active, deactivated, or disabled Account, and consumes the same send budget on every branch.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Param        X-CSRF-Token  header    string                        true  "token issued by GET /api/auth/csrf"
// @Param        body          body      requestPasswordResetRequest   true  "email"
// @Success      202   {object}  messageResponse
// @Failure      400   {object}  errorBody
// @Failure      413   {object}  errorBody
// @Failure      415   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Failure      503   {object}  errorBody
// @Router       /api/auth/password/reset-request [post]
func (s *Server) handleRequestPasswordReset(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/auth/password/reset-request accepts no query parameters")
		return
	}
	if !s.mail.Configured() {
		// Before any limiter or write: an operation whose proof cannot be
		// delivered must not consume a budget or leave an action behind.
		writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", mailUnavailableDetail)
		return
	}
	if !hasJSONContentType(r) {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		return
	}

	var req requestPasswordResetRequest
	if !decodeExactJSONObject(w, r, maxPasswordResetRequestBodyBytes, `Body must be exactly {"email":string}.`, &req) {
		return
	}

	clientAddr, ok := s.security.resolveClientAddr(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !ok {
		writeErrorCode(w, http.StatusBadRequest, "invalid_forwarding", "Request forwarding information is malformed.")
		return
	}
	// Syntax is a field error and may be explained; it says nothing about
	// any Account.
	normalized, err := auth.NormalizeEmail(req.Email)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "email must be a valid email address.")
		return
	}

	// Taken BEFORE the eligibility lookup below, and consumed identically
	// whether or not a message follows -- see mail.Limiters.AllowSend for
	// why that ordering is the enumeration defense and not a preference.
	// There is no per-Account limiter here (unlike the authenticated email
	// change request): this route has no Principal to key one by, and the
	// per-address, per-email-hash budget is the whole defense.
	if res := s.mail.Limits.AllowSend(clientAddr.String(), normalized.Key, time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}

	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for password reset request: %v", err)
		writeError(w, http.StatusInternalServerError, "could not start the password reset")
		return
	}
	cred, err := j.Accounts().LookupCredentialByEmail(normalized.Key)
	if err != nil {
		s.logger.Printf("flip web: look up account for password reset request: %v", err)
		writeError(w, http.StatusInternalServerError, "could not start the password reset")
		return
	}
	if cred == nil || !eligibleForPasswordReset(cred.User.Status) {
		// No Account, or one a reset must not act on. Nothing is issued and
		// nothing is sent, and the answer is byte-identical to the success
		// path's.
		writeJSON(w, http.StatusAccepted, messageResponse{Message: requestPasswordResetAcceptedMessage})
		return
	}

	// Issuing supersedes every earlier reset_password action of this
	// Account (journal.AccountActions.Issue), so a link requested a moment
	// ago stops being redeemable the instant a fresh one is requested.
	issued, err := j.AccountActions().Issue(r.Context(), journal.NewAction{
		UserID:  cred.User.UserID,
		Purpose: auth.ActionResetPassword,
		NowMs:   nowMS(),
	})
	if err != nil {
		s.logger.Printf("flip web: issue password-reset action: %v", err)
		writeError(w, http.StatusInternalServerError, "could not start the password reset")
		return
	}

	// Only now, with the action durably committed, may a message
	// describing it leave the process.
	link, err := s.mail.Links.Link(auth.ActionResetPassword, issued.Token)
	if err != nil {
		s.logger.Printf("flip web: render password-reset link: %v", err)
		writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", mailUnavailableDetail)
		return
	}
	if err := s.mail.Transport.Send(r.Context(), mail.Message{
		To:   cred.User.Email,
		Kind: mail.KindResetPassword,
		Link: link,
	}); err != nil {
		// The action stays committed and simply expires unredeemed: it
		// authorizes nothing until somebody presents its token, and nobody
		// has it.
		s.logger.Printf("flip web: send password-reset link: %v", err)
		writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", mailUnavailableDetail)
		return
	}
	writeJSON(w, http.StatusAccepted, messageResponse{Message: requestPasswordResetAcceptedMessage})
}

// @Summary      Redeem a password reset link
// @Description  Public, requires X-CSRF-Token. No query parameters. Body exactly {"token": string, "new_password": string}, the token from the reset link's fragment. New passwords are 15-128 Unicode characters, preserve every supplied byte including spaces, and are bounded before Argon2id work. Success replaces the password hash, revokes every Browser session and outstanding Account action, expires any presented session cookie, and creates no session. Invalid, expired, used, superseded, wrong-purpose, raced and ineligible tokens are indistinguishable 422 invalid_action responses.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Param        X-CSRF-Token  header  string                true  "token issued by GET /api/auth/csrf"
// @Param        body          body    resetPasswordRequest   true  "token and new_password"
// @Success      204   "no content"
// @Failure      400   {object}  errorBody
// @Failure      413   {object}  errorBody
// @Failure      415   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Router       /api/auth/password/reset [post]
func (s *Server) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/auth/password/reset accepts no query parameters")
		return
	}
	if !hasJSONContentType(r) {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		return
	}

	clientAddr, ok := s.security.resolveClientAddr(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !ok {
		writeErrorCode(w, http.StatusBadRequest, "invalid_forwarding", "Request forwarding information is malformed.")
		return
	}
	// A public endpoint that consumes a bearer credential gets the same
	// client-address budget the email-change confirmation does -- see
	// handleConfirmEmailChange for the same call and the same reasoning.
	if res := s.limits.actionRedeem.Take(clientAddr.String(), time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}

	var wire resetPasswordWire
	if !decodeExactJSONObject(w, r, maxPasswordResetBodyBytes, passwordResetBodyMalformedDetail, &wire) {
		return
	}

	tokenStr, tokenOK := decodeStrictJSONString(wire.Token)
	newPassword, newOK := decodeStrictJSONString(wire.NewPassword)
	if wire.Token == nil || wire.NewPassword == nil || !tokenOK || !newOK {
		writeError(w, http.StatusUnprocessableEntity, passwordResetBodyMalformedDetail)
		return
	}
	// The 15-128 character rule is auth.ValidatePassword's, checked before
	// any Argon2id work: a submitter who sends a password outside bounds
	// never makes this server pay for hashing it, exactly as
	// handleChangePassword orders its own check.
	if err := auth.ValidatePassword(newPassword); err != nil {
		writeError(w, http.StatusUnprocessableEntity, newPasswordErrorDetail(err))
		return
	}
	// A syntactically invalid bearer can never redeem -- Redeem calls
	// auth.ParseActionToken itself and would fail here regardless -- so a
	// cheap length-and-alphabet check runs before Argon2id, not after it.
	// Without this, an unauthenticated caller could force full hashing work
	// with a token that was never going to parse, by paying only for
	// ValidatePassword to get past the check above; that would spend the
	// shared Argon2id slot pool login also depends on. The response is
	// unchanged: Redeem would have produced this same 422 invalid_action
	// once it reached the token, just after hashing instead of before it.
	if _, err := auth.ParseActionToken(tokenStr); err != nil {
		writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_action", invalidActionDetail)
		return
	}

	newHash, err := auth.HashPassword([]byte(newPassword))
	if err != nil {
		if errors.Is(err, auth.ErrPasswordHashBusy) {
			writeRetryAfter(w, time.Second)
			return
		}
		s.logger.Printf("flip web: hash reset password: %v", err)
		writeError(w, http.StatusInternalServerError, "could not reset password")
		return
	}

	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for password reset: %v", err)
		writeError(w, http.StatusInternalServerError, "could not reset password")
		return
	}
	_, err = j.AccountActions().Redeem(r.Context(), auth.ActionResetPassword, tokenStr, nowMS(),
		journal.RevokingEveryCredential{
			Mutation: journal.ReplacePasswordHash{Hash: newHash},
			Event:    journal.EventTypeAccountPasswordReset,
		})
	if err != nil {
		if errors.Is(err, journal.ErrInvalidAction) {
			// Every unusable case, collapsed: malformed, unknown, expired,
			// superseded, consumed, wrong purpose, and an Account no longer
			// eligible.
			writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_action", invalidActionDetail)
			return
		}
		s.logger.Printf("flip web: redeem password reset: %v", err)
		writeError(w, http.StatusInternalServerError, "could not reset password")
		return
	}

	// The redemption already revoked every Browser session of the Account
	// whose password changed. Expiring the cookie this request presented
	// (if any) stops the browser from replaying a token that now
	// authenticates nothing, and creates no session in its place --
	// redeeming a reset link is not a sign-in.
	if _, err := r.Cookie(browserSessionCookieName); err == nil {
		s.sessions.WriteSessionCookie(r.Context(), w, "", time.Time{})
	}

	w.WriteHeader(http.StatusNoContent)
}
