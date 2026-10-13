package web

// email_change_api.go is issue #75's two-endpoint email change:
// POST /api/me/email proposes an address and proves the caller's current
// password; POST /api/auth/email/change-confirm proves control of that
// address and makes it authoritative.
//
// The split is the security property. A request is authenticated and
// changes nothing -- the current address stays authoritative, and all the
// request produces is a 30-minute single-use action whose link goes to the
// PROPOSED address and nowhere else. Confirmation is public (whoever opened
// the link is, by definition, not signed in as anyone yet) and carries its
// whole authority in the token, which is why it redeems through
// journal.AccountActions.ConfirmEmailChange: one transaction that replaces
// the identity, closes every credential family and every outstanding
// action, and appends the audit event, or commits nothing at all.
//
// Two rules run through every branch below:
//
//   - Nothing an attacker submits may reveal whether an address is
//     registered. A proposed address that somebody already holds -- a
//     stranger's, or the caller's own -- produces a byte-identical 202,
//     consumes the same send budget, and ends the caller's outstanding
//     change action just as a free address would, so neither the response,
//     nor the rate at which responses change, nor a link the caller is
//     already holding can be read as an answer. And every way a
//     confirmation can fail is one generic 422 invalid_action (see
//     journal.ErrInvalidAction).
//
//     One difference does remain, and it is worth naming rather than
//     implying otherwise: a free address is mailed and a claimed one is
//     not, so the claimed answer returns without waiting for an SMTP
//     round trip and is measurably faster. Closing that would mean taking
//     delivery off the response path entirely, which would also take
//     delivery failure off it -- a trade for whichever slice makes sending
//     asynchronous, not this one. The budget both paths consume is what
//     bounds how often the difference can be sampled.
//   - HTTP input never selects an owner. The request's Account is the
//     Principal the policy layer authorized; the confirmation's is whatever
//     the redeemed token names. Neither reads an id from a query parameter,
//     a header, or a body field.

import (
	"errors"
	"net/http"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/mail"
)

type requestEmailChangeRequest struct {
	NewEmail        string `json:"new_email"`
	CurrentPassword string `json:"current_password"`
}

type confirmEmailChangeRequest struct {
	Token string `json:"token"`
}

// messageResponse is api.md's shared Message type, the body of every
// deliberately uninformative 202 in the lifecycle surface.
type messageResponse struct {
	Message string `json:"message"`
}

// maxEmailChangeBodyBytes is a small per-route cap, exactly like
// maxLoginBodyBytes and maxProfileBodyBytes: both bodies here are one or two
// short strings.
const maxEmailChangeBodyBytes = 4 << 10

// emailChangeAcceptedMessage is the ONE answer POST /api/me/email gives to
// every request that got as far as being accepted -- whether a link was
// actually sent, or the proposed address turned out to be one somebody
// already holds. It describes what the person must do next without
// asserting that anything was delivered, because saying "we sent it" for an
// address that is already registered would be a lie, and saying anything
// else would be the disclosure api.md forbids.
const emailChangeAcceptedMessage = "If that address can be used, a confirmation link has been sent to it. " +
	"The link expires in 30 minutes, and your current address stays in place until you follow it."

// invalidActionDetail is the generic refusal every unusable confirmation
// token shares. It deliberately does not distinguish expired from unknown
// from already-used from claimed-by-someone-else.
const invalidActionDetail = "This link is no longer valid. Request a new one."

// mailUnavailableDetail is the uniform answer when this deployment has no
// mail transport configured, or its transport could not deliver: the
// operation cannot be proved, so it is not half-performed.
const mailUnavailableDetail = "Email delivery is unavailable. Try again later."

// @Summary      Propose a new email address for the caller's Account
// @Description  Browser (pending Accounts included), requires X-CSRF-Token. No query parameters. Body exactly {"new_email": string, "current_password": string}. The current address stays authoritative: this only sends a single-use confirmation link, valid 30 minutes, to the proposed address. The response is the same generic 202 whether or not that address is already registered.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Security     BrowserSession
// @Param        X-CSRF-Token  header    string                     true  "token issued by GET /api/auth/csrf"
// @Param        body          body      requestEmailChangeRequest  true  "new_email and current_password"
// @Success      202   {object}  messageResponse
// @Failure      400   {object}  errorBody
// @Failure      401   {object}  errorBody
// @Failure      413   {object}  errorBody
// @Failure      415   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Failure      503   {object}  errorBody
// @Router       /api/me/email [post]
func (s *Server) handleRequestEmailChange(w http.ResponseWriter, r *http.Request) {
	principal := principalFromContext(r.Context())
	if principal == nil {
		// Unreachable through SecureHandler (PolicyBrowser already denied),
		// but the raw Handler() this package's own suite uses has no policy
		// layer -- fail closed rather than dereference a nil Principal.
		writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Browser session is required.")
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/me/email accepts no query parameters")
		return
	}
	if !s.mail.Configured() {
		// Before any limiter, credential check or write: an operation whose
		// proof cannot be delivered must not consume a budget or leave an
		// action behind.
		writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", mailUnavailableDetail)
		return
	}
	if res := s.limits.accountMuts.Take(string(principal.UserID), time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}
	if !hasJSONContentType(r) {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		return
	}

	var req requestEmailChangeRequest
	if !decodeExactJSONObject(w, r, maxEmailChangeBodyBytes, `Body must be exactly {"new_email":string,"current_password":string}.`, &req) {
		return
	}

	clientAddr, ok := s.security.resolveClientAddr(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !ok {
		writeErrorCode(w, http.StatusBadRequest, "invalid_forwarding", "Request forwarding information is malformed.")
		return
	}
	// Syntax is a field error and may be explained (api.md: "Field errors
	// may explain syntax"); it says nothing about any Account.
	proposed, err := auth.NormalizeEmail(req.NewEmail)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "new_email must be a valid email address.")
		return
	}
	if req.CurrentPassword == "" {
		writeError(w, http.StatusUnprocessableEntity, "current_password is required.")
		return
	}

	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for email change: %v", err)
		writeError(w, http.StatusInternalServerError, "could not start the email change")
		return
	}
	// The credential is looked up by the caller's Account id, never by the
	// address they are about to replace.
	cred, err := j.Accounts().LookupCredentialByUserID(principal.UserID)
	if err != nil {
		s.logger.Printf("flip web: look up credential for email change: %v", err)
		writeError(w, http.StatusInternalServerError, "could not start the email change")
		return
	}
	var hashPtr *auth.EncodedHash
	if cred != nil && cred.Hash != "" {
		hashPtr = &cred.Hash
	}
	// Bounded by internal/auth's fixed Argon2id slot count, and running the
	// same work schedule whether or not a stored hash exists -- see
	// handleLogin for the same call and the same reasoning.
	if _, err := auth.VerifyPassword([]byte(req.CurrentPassword), hashPtr); err != nil {
		if errors.Is(err, auth.ErrPasswordHashBusy) {
			writeRetryAfter(w, time.Second)
			return
		}
		writeErrorCode(w, http.StatusUnauthorized, "invalid_credentials", "Incorrect password.")
		return
	}

	// Both send budgets are taken here, BEFORE the claimed-address check
	// below, and are consumed identically whether or not a message follows
	// -- see mail.Limiters.AllowSend for why that ordering is the
	// enumeration defense and not a preference.
	if res := s.mail.Limits.AllowSend(clientAddr.String(), proposed.Key, time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}

	claimed, err := j.Accounts().EmailClaimed(proposed.Key)
	if err != nil {
		s.logger.Printf("flip web: check proposed address: %v", err)
		writeError(w, http.StatusInternalServerError, "could not start the email change")
		return
	}
	if claimed {
		// Somebody holds this address -- possibly this very caller, whose
		// current address it already is. Nothing is issued and nothing is
		// sent, and the answer is byte-identical to the success path's.
		//
		// The caller's outstanding change actions still die here, exactly as
		// they would have if the address had been free. Otherwise the
		// surviving action would answer the question the response refuses
		// to: propose a second address, then re-test the link already held,
		// and a link that still works has just reported that the second
		// address is registered. Superseding on both paths is also what
		// issue #5 asks for literally -- a newer request supersedes the
		// prior ones "regardless of target" -- and it costs this caller
		// nothing they did not ask for, since only the Account's own
		// authenticated owner can reach this line.
		if err := j.AccountActions().Supersede(r.Context(), principal.UserID, auth.ActionChangeEmail, nowMS()); err != nil {
			s.logger.Printf("flip web: supersede email-change actions: %v", err)
			writeError(w, http.StatusInternalServerError, "could not start the email change")
			return
		}
		writeJSON(w, http.StatusAccepted, messageResponse{Message: emailChangeAcceptedMessage})
		return
	}

	// Issuing supersedes every earlier change_email action of this Account
	// regardless of target (journal.AccountActions.IssueForBrowser), so a mistyped
	// address named a moment ago stops being confirmable the instant a
	// corrected one is requested.
	issued, err := j.AccountActions().IssueForBrowser(r.Context(), journal.NewAction{
		UserID:  principal.UserID,
		Purpose: auth.ActionChangeEmail,
		Target:  &proposed,
		NowMs:   nowMS(),
	}, sessionTokenHash(s.sessions.Token(r.Context())))
	if err != nil {
		if errors.Is(err, journal.ErrSessionRevoked) {
			s.sessions.WriteSessionCookie(r.Context(), w, "", time.Time{})
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Browser session is required.")
			return
		}
		s.logger.Printf("flip web: issue email-change action: %v", err)
		writeError(w, http.StatusInternalServerError, "could not start the email change")
		return
	}

	// Only now, with the action durably committed, may a message describing
	// it leave the process (internal/mail's package doc comment: a
	// Transport cannot un-send). The link is built from the deployment's
	// canonical origin -- mail.LinkBuilder takes no request and reads no
	// header, so no Host, Origin, Referer or forwarding value can influence
	// it -- and carries the token in a fragment.
	link, err := s.mail.Links.Link(auth.ActionChangeEmail, issued.Token)
	if err != nil {
		s.logger.Printf("flip web: render email-change link: %v", err)
		writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", mailUnavailableDetail)
		return
	}
	if err := s.mail.Transport.Send(r.Context(), mail.Message{
		To:   proposed.Display,
		Kind: mail.KindChangeEmail,
		Link: link,
	}); err != nil {
		// The action stays committed and simply expires unredeemed: it
		// authorizes nothing until somebody presents its token, and nobody
		// has it. Reporting the delivery failure is the honest answer --
		// the person is waiting for a message that is not coming.
		s.logger.Printf("flip web: send email-change confirmation: %v", err)
		writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", mailUnavailableDetail)
		return
	}
	writeJSON(w, http.StatusAccepted, messageResponse{Message: emailChangeAcceptedMessage})
}

// @Summary      Confirm a proposed email address
// @Description  Public, requires X-CSRF-Token. No query parameters. Body exactly {"token": string}, the value from the confirmation link's fragment. On success the proposed address becomes authoritative, every Browser session and Account action is revoked, and any presented session cookie is expired; no session is created. Invalid, expired, used, superseded and conflicting tokens are indistinguishable 422 invalid_action responses.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Param        X-CSRF-Token  header  string                     true  "token issued by GET /api/auth/csrf"
// @Param        body          body    confirmEmailChangeRequest  true  "token from the confirmation link"
// @Success      204   "no content"
// @Failure      400   {object}  errorBody
// @Failure      413   {object}  errorBody
// @Failure      415   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Router       /api/auth/email/change-confirm [post]
func (s *Server) handleConfirmEmailChange(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/auth/email/change-confirm accepts no query parameters")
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
	// kind of client-address budget login has. The token's own 256 bits put
	// guessing out of reach (see auth.ActionTokenBytes), so this is not the
	// defence against forgery -- it bounds what an automated submitter can
	// cost this server.
	if res := s.limits.actionRedeem.Take(clientAddr.String(), time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}

	var req confirmEmailChangeRequest
	if !decodeExactJSONObject(w, r, maxEmailChangeBodyBytes, `Body must be exactly {"token":string}.`, &req) {
		return
	}

	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for email-change confirmation: %v", err)
		writeError(w, http.StatusInternalServerError, "could not confirm the email change")
		return
	}
	change, err := j.AccountActions().ConfirmEmailChange(r.Context(), req.Token, nowMS())
	if err != nil {
		if errors.Is(err, journal.ErrInvalidAction) {
			// Every unusable case, collapsed: malformed, unknown, expired,
			// superseded, consumed, wrong purpose, ineligible Account, and
			// a target another Account claimed first.
			writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_action", invalidActionDetail)
			return
		}
		s.logger.Printf("flip web: confirm email change: %v", err)
		writeError(w, http.StatusInternalServerError, "could not confirm the email change")
		return
	}

	// The confirmation already revoked every Browser session of the Account
	// that changed. Expiring the cookie this request presented (if any)
	// stops the browser from replaying a token that now authenticates
	// nothing, and creates no session in its place -- following a
	// confirmation link is not a sign-in.
	if _, err := r.Cookie(browserSessionCookieName); err == nil {
		s.sessions.WriteSessionCookie(r.Context(), w, "", time.Time{})
	}

	// The advisory is best-effort, by contract: the identity change is
	// already durable, and a transport failure must not roll it back or
	// turn a completed change into an error the person would retry. It is
	// sent to the FORMER address only, carries no token and no link, and is
	// logged without either address.
	if s.mail.Configured() {
		if err := s.mail.Transport.Send(r.Context(), mail.Message{
			To:   change.FormerAddress,
			Kind: mail.KindEmailChanged,
		}); err != nil {
			s.logger.Printf("flip web: send email-change advisory to the former address: %v", err)
		}
	} else {
		s.logger.Printf("flip web: email change committed with no mail transport configured; the former address was not notified")
	}

	w.WriteHeader(http.StatusNoContent)
}
