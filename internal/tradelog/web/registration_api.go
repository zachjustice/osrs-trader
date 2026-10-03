package web

// registration_api.go is issue #77's POST /api/auth/register: the public
// entry point that creates a pending Account and mails it the single-use
// link that will activate it.
//
// Three rules run through the handler below.
//
//   - Nothing in the response depends on whether the submitted address is
//     already registered. A free address, an address a PENDING Account holds,
//     and an address an active, deactivated, or disabled Account holds all
//     produce the same 202 with the same body, and the branch between them is
//     taken inside journal.Accounts.Register's transaction so this handler is
//     never told which one happened beyond whether a message follows. Both
//     send budgets are consumed identically on all three paths, so the rate at
//     which responses change is not an oracle either.
//
//     One difference remains, and naming it is better than implying it is
//     absent: a registration that mails something waits for an SMTP round
//     trip, and one that does not returns sooner, so the two are measurably
//     different in latency and -- with a broken transport -- in status, since a
//     delivery failure is reported as 503 rather than hidden behind a 202 that
//     promises a message nobody will receive. This is exactly the trade
//     POST /api/me/email already documents (email_change_api.go); closing it
//     means taking delivery off the response path entirely, which is a change
//     for whichever slice makes sending asynchronous. The three-per-hour
//     budget is what bounds how often the difference can be sampled.
//
//   - An existing Account is never overwritten. The prepared password hash,
//     display name, and freshly minted Account id are all discarded when the
//     address turns out to be taken, so submitting somebody else's address
//     cannot change their credential, their label, their role, their status, or
//     their authoritative address -- it can only ask their mailbox to finish a
//     verification it was already waiting on.
//
//   - Registration is unavailable before it could deliver. The mail
//     configuration check is the FIRST thing past the query-string check and
//     runs before any budget is spent and any row is written, so a deployment
//     with no transport cannot leave behind an Account that has no way to prove
//     its address.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/zachjustice/osrs-trader/internal/accounts"
	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/mail"
)

// registerRequest is the documented wire shape: exactly three JSON strings.
// It is the Swagger type and the tests' encode target; the handler decodes
// registerWire, whose members stay raw until decodeStrictJSONString has
// inspected them.
type registerRequest struct {
	Email       string `json:"email" binding:"required"`
	Password    string `json:"password" binding:"required"`
	DisplayName string `json:"display_name" binding:"required"`
}

// registerWire captures the same three members as json.RawMessage so a
// malformed UTF-8 byte or an unpaired UTF-16 surrogate escape cannot become a
// different password or label through encoding/json's replacement-rune
// behavior (see decodeStrictJSONString). Its UnmarshalJSON closes the grammar:
// unknown and repeated members are both refused.
type registerWire struct {
	Email       json.RawMessage
	Password    json.RawMessage
	DisplayName json.RawMessage
}

func (r *registerWire) UnmarshalJSON(data []byte) error {
	*r = registerWire{}
	return decodeClosedObject(data, map[string]*json.RawMessage{
		"email":        &r.Email,
		"password":     &r.Password,
		"display_name": &r.DisplayName,
	})
}

// maxRegisterBodyBytes matches maxChangePasswordBodyBytes rather than the
// 4KiB the single-short-string routes use: this body carries a password
// bounded by auth.MaxPasswordBytes, and encoding/json may spend six
// characters (\uXXXX) on one of its bytes, so a legitimate maximal submission
// arrives as several KB of escaped JSON. A tighter cap would answer 413 to a
// body this route is required to accept.
const maxRegisterBodyBytes = 16 << 10

const registerBodyMalformedDetail = `Body must be exactly {"email":string,"password":string,"display_name":string}.`

// registrationAcceptedMessage is the ONE answer this route gives every
// submission it accepted, whether an Account was created, an existing pending
// Account was sent a fresh link, or an address somebody already holds was
// quietly left alone. Like emailChangeAcceptedMessage it describes what the
// person must do next without asserting that anything was delivered.
const registrationAcceptedMessage = "If that address can be used, a verification link has been sent to it. " +
	"The link expires in 24 hours. Sign in after verifying your address."

// @Summary      Register an Account
// @Description  Public, requires X-CSRF-Token. No query parameters. Body exactly {"email": string, "password": string, "display_name": string}. Passwords are 15-128 Unicode characters and are stored byte for byte; display names are 1-80 characters with no control characters. A new Account is created pending and is mailed a single-use verification link valid 24 hours; no session is created and no login cookie is set. The response is the same generic 202 whether or not the address is already registered, and an address an existing Account holds is never overwritten. Unavailable with 503 when this deployment has no mail transport configured.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Param        X-CSRF-Token  header  string           true  "token issued by GET /api/auth/csrf"
// @Param        body          body    registerRequest  true  "email, password and display_name"
// @Success      202   {object}  messageResponse
// @Failure      400   {object}  errorBody
// @Failure      413   {object}  errorBody
// @Failure      415   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Failure      503   {object}  errorBody
// @Router       /api/auth/register [post]
func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/auth/register accepts no query parameters")
		return
	}
	if !s.mail.Configured() {
		// Before any budget and any write: see this file's doc comment on why
		// an Account that cannot be sent a verification must not be created.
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

	var wire registerWire
	if !decodeExactJSONObject(w, r, maxRegisterBodyBytes, registerBodyMalformedDetail, &wire) {
		return
	}
	email, emailOK := decodeStrictJSONString(wire.Email)
	password, passwordOK := decodeStrictJSONString(wire.Password)
	displayName, displayNameOK := decodeStrictJSONString(wire.DisplayName)
	if wire.Email == nil || wire.Password == nil || wire.DisplayName == nil ||
		!emailOK || !passwordOK || !displayNameOK {
		writeError(w, http.StatusUnprocessableEntity, registerBodyMalformedDetail)
		return
	}

	// Every policy this route applies is the shared one
	// accounts.ValidateRegistration composes, and it costs nothing -- so it
	// runs before the send budget, which in turn runs before the Argon2id work
	// inside Prepare. A field error may be explained (api.md: "Field errors may
	// explain syntax"); each of these describes only what the submitter just
	// typed about themselves and says nothing about any stored Account.
	valid, err := accounts.ValidateRegistration(accounts.RegistrationRequest{
		Email: email, Password: password, DisplayName: displayName,
	})
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, registrationFieldDetail(err))
		return
	}

	// Both send budgets, taken here and identically on every branch below --
	// see mail.Limiters.AllowSend for why that ordering is the enumeration
	// defense rather than a preference.
	if res := s.mail.Limits.AllowSend(clientAddr.String(), valid.Email.Key, time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}

	// Hashing happens HERE, outside the journal's transaction and after the
	// budget: an Argon2id hash inside the write lock would turn every
	// concurrent registration's wait into a busy timeout, and one before the
	// limiter would be an amplifier.
	write, err := valid.Prepare(nowMS())
	if err != nil {
		if errors.Is(err, auth.ErrPasswordHashBusy) {
			writeRetryAfter(w, time.Second)
			return
		}
		s.logger.Printf("flip web: prepare registration: %v", err)
		writeError(w, http.StatusInternalServerError, "could not complete registration")
		return
	}

	j, err := s.rawJournalCtx(r.Context())
	if err != nil {
		s.logger.Printf("flip web: open journal for registration: %v", err)
		writeError(w, http.StatusInternalServerError, "could not complete registration")
		return
	}
	registration, err := j.Accounts().Register(r.Context(), write)
	if err != nil {
		s.logger.Printf("flip web: register account: %v", err)
		writeError(w, http.StatusInternalServerError, "could not complete registration")
		return
	}
	if registration.Verification == nil {
		// An Account that is not pending holds this address. Nothing was
		// written, nothing is sent, and the answer is byte-identical to the
		// other two paths'.
		writeJSON(w, http.StatusAccepted, messageResponse{Message: registrationAcceptedMessage})
		return
	}

	// Only now, with the action durably committed, may a message describing it
	// leave the process (internal/mail's package doc comment: a Transport
	// cannot un-send). The link is built from the deployment's canonical origin
	// -- mail.LinkBuilder takes no request and reads no header, so no Host,
	// Origin, Referer or forwarding value can influence it -- and carries the
	// token in a fragment. The recipient is the address the transaction
	// returned, never one echoed from this request.
	link, err := s.mail.Links.Link(auth.ActionVerifyEmail, registration.Verification.Token)
	if err != nil {
		s.logger.Printf("flip web: render verification link: %v", err)
		writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", mailUnavailableDetail)
		return
	}
	if err := s.mail.Transport.Send(r.Context(), mail.Message{
		To:   registration.Address,
		Kind: mail.KindVerifyEmail,
		Link: link,
	}); err != nil {
		// The Account and its action stay committed. The action authorizes
		// nothing until somebody presents its token and nobody has it, and the
		// Account is pending, so it can do nothing a verified one could;
		// requesting a fresh verification is how it recovers. Reporting the
		// delivery failure is the honest answer -- the person is waiting for a
		// message that is not coming.
		s.logger.Printf("flip web: send verification message: %v", err)
		writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", mailUnavailableDetail)
		return
	}
	// No session, no cookie: registering is not signing in, and the Account
	// cannot sign in usefully until it has proven the address anyway.
	writeJSON(w, http.StatusAccepted, messageResponse{Message: registrationAcceptedMessage})
}

// registrationFieldDetail translates accounts.ValidateRegistration's typed
// refusals into this route's response details, the same way
// newPasswordErrorDetail and profileDisplayNameErrorDetail do for theirs. The
// bounds are interpolated from the exported constants so a message cannot
// drift from the rule it describes.
func registrationFieldDetail(err error) string {
	var invalidEmail *auth.InvalidEmailError
	if errors.As(err, &invalidEmail) {
		return "email must be a valid email address."
	}
	var invalidPassword *auth.InvalidPasswordError
	if errors.As(err, &invalidPassword) {
		switch invalidPassword.Reason {
		case auth.InvalidPasswordReasonTooShort:
			return fmt.Sprintf("password must contain at least %d Unicode characters.", auth.MinPasswordChars)
		case auth.InvalidPasswordReasonTooLong:
			return fmt.Sprintf("password must contain at most %d Unicode characters.", auth.MaxPasswordChars)
		case auth.InvalidPasswordReasonTooLarge:
			return fmt.Sprintf("password must be at most %d bytes.", auth.MaxPasswordBytes)
		default:
			return "Invalid password."
		}
	}
	return profileDisplayNameErrorDetail(err)
}
