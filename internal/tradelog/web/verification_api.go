package web

// Resends share registration's budgets and generic reply. Redemption
// needs no mail service. Activation retires pending sessions.

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// requestVerificationRequest is the documented wire shape: exactly one JSON
// string.
//
// Unlike registerRequest it decodes straight into a Go string rather than
// through registerWire's raw members, for the reason that machinery exists:
// it protects values that must survive byte for byte -- a password, a label
// -- from encoding/json's replacement-rune behavior. An address cannot,
// because auth.NormalizeEmail refuses anything a replacement rune could
// produce. This is the same treatment confirmEmailChangeRequest gets.
type requestVerificationRequest struct {
	Email string `json:"email" binding:"required"`
}

// maxVerificationBodyBytes matches the other single-short-string routes'
// cap rather than maxRegisterBodyBytes: this body carries an address, which
// auth.NormalizeEmail bounds far below 4KiB.
const maxVerificationBodyBytes = 4 << 10

const verificationBodyMalformedDetail = `Body must be exactly {"email":string}.`

// @Summary      Resend an Account verification link
// @Description  Public, requires X-CSRF-Token. No query parameters. Body exactly {"email": string}. The signup browser or a signed-in pending Account can request a fresh single-use verification link valid 24 hours, which supersedes its older verification links. Other requests send nothing. The response is the same generic 202 in all cases, no Account is created or changed, and no session is created. Unavailable with 503 when this deployment has no mail transport configured.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Param        X-CSRF-Token  header  string                      true  "token issued by GET /api/auth/csrf"
// @Param        body          body    requestVerificationRequest  true  "email"
// @Success      202   {object}  messageResponse
// @Failure      400   {object}  errorBody
// @Failure      413   {object}  errorBody
// @Failure      415   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Failure      503   {object}  errorBody
// @Router       /api/auth/email/verification [post]
func (s *Server) handleRequestVerification(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/auth/email/verification accepts no query parameters")
		return
	}
	if !s.mail.Configured() {
		// Before any budget and any write, exactly as registration does: a
		// route whose entire effect is a message must not half-perform when
		// there is no transport to send it.
		writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", mailUnavailableDetail)
		return
	}
	if !hasJSONContentType(r) {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type",
			"Content-Type must be application/json.")
		return
	}
	clientAddr, ok := s.security.resolveClientAddr(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !ok {
		writeErrorCode(w, http.StatusBadRequest, "invalid_forwarding",
			"Request forwarding information is malformed.")
		return
	}

	var req requestVerificationRequest
	if !decodeExactJSONObject(w, r, maxVerificationBodyBytes, verificationBodyMalformedDetail, &req) {
		return
	}
	// Syntax is a field error and may be explained; it describes only what
	// the submitter just typed and says nothing about any stored Account.
	email, err := auth.NormalizeEmail(req.Email)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "email must be a valid email address.")
		return
	}

	// Both send budgets, taken here and identically on every branch below --
	// see mail.Limiters.AllowSend for why that ordering is the enumeration
	// defense rather than a preference.
	if res := s.mail.Limits.AllowSend(clientAddr.String(), email.Key, time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}

	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for verification request: %v", err)
		writeError(w, http.StatusInternalServerError, "could not request a verification link")
		return
	}
	// Only the normalized lookup key crosses this boundary: the address a
	// message is sent to comes back out of the transaction, so no submitted
	// spelling can redirect one.
	var requester journal.VerificationRequester
	if token := signupBrowserToken(r, s.signupCookieName(email.Key)); token != "" {
		requester.ResendKey = token.Hash()
	}
	user, err := s.authenticateBrowser(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not request a verification link")
		return
	}
	if user != nil {
		requester.UserID = user.UserID
	}
	requested, err := j.Accounts().RequestVerification(r.Context(), email.Key, requester, nowMS())
	if err != nil {
		s.logger.Printf("flip web: request account verification: %v", err)
		writeError(w, http.StatusInternalServerError, "could not request a verification link")
		return
	}
	if requested.Verification != nil {
		s.queueMail(j, mailJob{issued: requested.Verification, to: requested.Address})
	}
	writeJSON(w, http.StatusAccepted, messageResponse{Message: registrationAcceptedMessage})
}

type verifyEmailRequest struct {
	Token       string `json:"token" binding:"required"`
	NewPassword string `json:"new_password,omitempty"`
}

type verifyEmailWire struct{ Token, NewPassword json.RawMessage }

func (wire *verifyEmailWire) UnmarshalJSON(data []byte) error {
	return decodeClosedObject(data, map[string]*json.RawMessage{"token": &wire.Token, "new_password": &wire.NewPassword})
}

const verifiedMessage = "Your email address is verified and your account is active. Sign in to continue."

// @Summary      Verify an Account's email address
// @Description  Public, requires X-CSRF-Token. No query parameters. Body {"token": string}, with an optional "new_password" (15-128 Unicode characters, including spaces). Consume the single-use verification link, activate the Account and revoke existing sessions and actions together. The Account keeps its signup password unless new_password replaces it. When more than one browser signed up for the address, new_password is required: omitting it returns 422 password_required and leaves the link usable. Success expires any presented Browser cookie and requires a fresh sign-in. Unusable tokens return 422 invalid_action.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Param        X-CSRF-Token  header  string              true  "token issued by GET /api/auth/csrf"
// @Param        body          body    verifyEmailRequest  true  "token from the verification link, and new_password when required"
// @Success      200   {object}  messageResponse
// @Failure      400   {object}  errorBody
// @Failure      413   {object}  errorBody
// @Failure      415   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Router       /api/auth/email/verify [post]
func (s *Server) handleVerifyEmail(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/auth/email/verify accepts no query parameters")
		return
	}
	if !s.allowActionRedemption(w, r) {
		return
	}
	const malformed = `Body must be {"token":string}, optionally with "new_password":string.`
	var wire verifyEmailWire
	if !decodeExactJSONObject(w, r, maxVerificationBodyBytes, malformed, &wire) {
		return
	}
	token, ok := decodeStrictJSONString(wire.Token)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, malformed)
		return
	}
	var activation journal.ActivateVerifiedAccount
	if wire.NewPassword != nil {
		password, ok := decodeStrictJSONString(wire.NewPassword)
		if !ok {
			writeError(w, http.StatusUnprocessableEntity, malformed)
			return
		}
		if activation.Hash, ok = s.hashActionPassword(w, token, password); !ok {
			return
		}
	}

	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for email verification: %v", err)
		writeError(w, http.StatusInternalServerError, "could not verify the email address")
		return
	}
	if _, err := j.AccountActions().Redeem(r.Context(), auth.ActionVerifyEmail, token,
		nowMS(), activation); err != nil {
		if errors.Is(err, journal.ErrInvalidAction) {
			// Every unusable case, collapsed: malformed, unknown, expired,
			// consumed, superseded, issued for another purpose, lost to a
			// concurrent redemption, and issued for an Account that is no
			// longer pending or no longer holds that address.
			writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_action", invalidActionDetail)
			return
		}
		if errors.Is(err, journal.ErrActivationPasswordRequired) {
			writeErrorCode(w, http.StatusUnprocessableEntity, "password_required", "Choose a password to activate this account.")
			return
		}
		s.logger.Printf("flip web: verify email address: %v", err)
		writeError(w, http.StatusInternalServerError, "could not verify the email address")
		return
	}

	if _, err := r.Cookie(browserSessionCookieName); err == nil {
		s.sessions.WriteSessionCookie(r.Context(), w, "", time.Time{})
	}
	writeJSON(w, http.StatusOK, messageResponse{Message: verifiedMessage})
}
