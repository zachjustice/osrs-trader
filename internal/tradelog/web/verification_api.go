package web

// verification_api.go is the two public ends of issue #77's verification
// link: POST /api/auth/email/verification asks for one, and
// POST /api/auth/email/verify redeems it. Registration
// (registration_api.go) starts the same journey; these two finish it.
//
// The resend is for somebody whose registration link never arrived or has
// since expired, and it inherits registration's three rules verbatim -- one
// generic 202 for every accepted submission, no existing Account ever
// changed, and no route at all before the deployment can deliver. Two things
// are worth stating about that route specifically:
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
//
// Redemption is the other end, and its rules are different enough to state
// separately:
//
//   - It is the ONE route in this journey with no enumeration surface to
//     defend, because its body is a 256-bit token rather than an address.
//     What it must not disclose instead is WHY a token is unusable: unknown,
//     malformed, expired, already consumed, superseded by a newer link,
//     issued for another purpose, lost a race, or issued for an Account
//     that has since stopped being pending or changed its address are one
//     generic 422 invalid_action, decided inside
//     journal.AccountActions.Redeem's transaction.
//
//   - It needs no mail transport, and deliberately does not check for one.
//     A person holding a link that was delivered while the deployment could
//     send must still be able to finish, and this route sends nothing: the
//     503 registration and the resend answer with would refuse a redemption
//     that has everything it needs.
//
//   - It creates no session and touches no cookie. Following a link out of a
//     mailbox is not signing in (api.md step 04: "no login cookie"), and
//     unlike POST /api/auth/email/change-confirm there is nothing to expire
//     either -- the change-confirmation revokes every session of the Account
//     it moves, while activating a pending Account invalidates none of its
//     own. A Browser session opened while the Account was pending stays
//     exactly as valid as it was, and the policy layer reads the Account's
//     CURRENT status on the next request (see policy.go), so that session
//     observes the activation without being reissued.

import (
	"errors"
	"net/http"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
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

	j, err := s.rawJournal(r.Context())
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
		// branch below, where a message is sent.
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

// verifyEmailRequest is the documented wire shape of the redemption: exactly
// one JSON string, the value the SPA read out of the link's fragment.
//
// Like confirmEmailChangeRequest it decodes straight into a Go string.
// auth.ParseActionToken refuses anything outside the token alphabet, so the
// replacement-rune hazard registerWire exists for cannot change one token
// into another valid one here.
type verifyEmailRequest struct {
	Token string `json:"token" binding:"required"`
}

const verifyBodyMalformedDetail = `Body must be exactly {"token":string}.`

// verifiedMessage is the one answer a successful redemption gives. It says
// what the person must do next, because activation is deliberately not a
// sign-in: whatever session they do or do not have is untouched.
const verifiedMessage = "Your email address is verified and your account is active. Sign in to continue."

// @Summary      Verify an Account's email address
// @Description  Public, requires X-CSRF-Token. No query parameters. Body exactly {"token": string}, the value from the verification link's fragment. On success the pending Account whose authoritative address the link was sent to becomes active with its verification time recorded, and the link is consumed. No session is created, rotated or revoked, and no cookie is set or cleared: an existing Browser session simply observes the active Account on its next request. Malformed, unknown, expired, consumed, superseded, wrong-purpose and no-longer-eligible tokens are indistinguishable 422 invalid_action responses.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Param        X-CSRF-Token  header  string              true  "token issued by GET /api/auth/csrf"
// @Param        body          body    verifyEmailRequest  true  "token from the verification link"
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
	// The same client-address budget POST /api/auth/email/change-confirm
	// takes, from the same registry and for the same reason: the token's own
	// 256 bits are what put guessing out of reach (see auth.ActionTokenBytes),
	// so this bounds what an automated submitter can cost the server rather
	// than defending the token. It is deliberately NOT one of the mail send
	// budgets -- this route sends nothing, and charging a send here would let
	// a redemption attempt exhaust somebody else's ability to ask for a link.
	if res := s.limits.actionRedeem.Take(clientAddr.String(), time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}

	var req verifyEmailRequest
	if !decodeExactJSONObject(w, r, maxVerificationBodyBytes, verifyBodyMalformedDetail, &req) {
		return
	}

	j, err := s.rawJournal(r.Context())
	if err != nil {
		s.logger.Printf("flip web: open journal for email verification: %v", err)
		// Documented as never answering 503 (docs_contract_test.go): withdraw the
		// mark so the shared writer keeps this a 500.
		clearJournalUnavailable(r.Context())
		writeError(w, http.StatusInternalServerError, "could not verify the email address")
		return
	}
	// One transaction consumes the action and activates the Account, or
	// commits neither: ActivateVerifiedAccount re-checks inside it that the
	// Account is still pending and still holds the address the link was sent
	// to, so a precondition that changed after the link was issued refuses
	// WITHOUT burning the token (journal.AccountActions.Redeem). The redeemed
	// Action names the Account; nothing in this request does.
	if _, err := j.AccountActions().Redeem(r.Context(), auth.ActionVerifyEmail, req.Token,
		nowMS(), journal.ActivateVerifiedAccount{}); err != nil {
		if errors.Is(err, journal.ErrInvalidAction) {
			// Every unusable case, collapsed: malformed, unknown, expired,
			// consumed, superseded, issued for another purpose, lost to a
			// concurrent redemption, and issued for an Account that is no
			// longer pending or no longer holds that address.
			writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_action", invalidActionDetail)
			return
		}
		s.logger.Printf("flip web: verify email address: %v", err)
		writeError(w, http.StatusInternalServerError, "could not verify the email address")
		return
	}

	// No session is created and no cookie is written -- not even an expiring
	// one. See this file's doc comment: the Account's own pending session, if
	// it has one, is still valid and simply sees an active Account next time.
	writeJSON(w, http.StatusOK, messageResponse{Message: verifiedMessage})
}
