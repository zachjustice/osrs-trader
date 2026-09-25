package web

// verification_api.go is issue #77's POST /api/auth/email/verification: the
// public resend, for somebody whose registration link never arrived or has
// since expired.
//
// It is the same journey registration_api.go starts, entered from the other
// end, and it inherits that file's three rules verbatim -- one generic 202
// for every accepted submission, no existing Account ever changed, and no
// route at all before the deployment can deliver. Two things are worth
// stating about this route specifically:
//
//   - The enumeration surface is WIDER here than at registration, because the
//     body is an address and nothing else, so the request costs an attacker
//     nothing to compose. The four states that write nothing -- nobody holds
//     the address, and an active, deactivated or disabled Account holds it --
//     are decided inside journal.Accounts.RequestVerification's transaction
//     and collapse into the same "no message follows" this handler sees for
//     all of them, and both send budgets are consumed before that call on
//     every branch. The same residual latency difference registration
//     documents applies unchanged, bounded by the same three-per-hour budget.
//
//   - Nothing here is authenticated, and nothing here needs to be. The
//     request names an address; the only thing it can cause is a message to
//     the address a pending Account ALREADY holds, carrying a token that
//     proves control of that mailbox. Submitting somebody else's address
//     sends them the link they were already waiting on and tells the sender
//     nothing.

import (
	"net/http"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/mail"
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
// @Description  Public, requires X-CSRF-Token. No query parameters. Body exactly {"email": string}. A pending Account holding that address is mailed a fresh single-use verification link valid 24 hours, which supersedes its older verification links; every other address -- unregistered, or held by an active, deactivated or disabled Account -- is left alone and mailed nothing. The response is the same generic 202 in all cases, no Account is created or changed, and no session is created. Unavailable with 503 when this deployment has no mail transport configured.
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
	// Syntax is a field error and may be explained (api.md: "Field errors may
	// explain syntax"); it describes only what the submitter just typed and
	// says nothing about any stored Account.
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
	requested, err := j.Accounts().RequestVerification(r.Context(), email.Key, nowMS())
	if err != nil {
		s.logger.Printf("flip web: request account verification: %v", err)
		writeError(w, http.StatusInternalServerError, "could not request a verification link")
		return
	}
	if requested.Verification == nil {
		// No pending Account holds this address -- nobody does, or the
		// Account holding it is active, deactivated or disabled. Nothing was
		// written, nothing is sent, and the answer is byte-identical to the
		// resend path's.
		writeJSON(w, http.StatusAccepted, messageResponse{Message: registrationAcceptedMessage})
		return
	}

	// Only now, with the action durably committed, may a message describing
	// it leave the process. The link comes from the deployment's canonical
	// origin, never a request header, and the recipient is the address the
	// transaction returned.
	link, err := s.mail.Links.Link(auth.ActionVerifyEmail, requested.Verification.Token)
	if err != nil {
		s.logger.Printf("flip web: render verification link: %v", err)
		writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", mailUnavailableDetail)
		return
	}
	if err := s.mail.Transport.Send(r.Context(), mail.Message{
		To:   requested.Address,
		Kind: mail.KindVerifyEmail,
		Link: link,
	}); err != nil {
		// The fresh action stays committed, and the older one stays
		// superseded: both are unredeemable by anybody who does not hold a
		// token, and asking again is how the person recovers. Reporting the
		// delivery failure is the honest answer.
		s.logger.Printf("flip web: send verification message: %v", err)
		writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", mailUnavailableDetail)
		return
	}
	// The same generic answer as every other branch, and -- as at
	// registration -- no session and no cookie.
	writeJSON(w, http.StatusAccepted, messageResponse{Message: registrationAcceptedMessage})
}
