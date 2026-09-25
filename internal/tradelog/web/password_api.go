package web

// password_api.go is issue #76's PUT /api/me/password: a Browser Account
// replacing its own password after proving the current one.
//
// It requires only PolicyBrowser (see web.go's registration), not
// PolicyVerifiedBrowser. A pending Account must be able to change its own
// password before completing email verification -- somebody who suspects the
// password they just registered with is compromised should not have to finish
// a mail round trip first -- which is the same reason PUT /api/me/profile is
// PolicyBrowser (profile_api.go).
//
// Four rules run through the handler below:
//
//   - The credential proven is the credential replaced. The current password
//     is verified, the replacement is hashed, and only then is the row updated
//     conditionally on the hash that was proven
//     (journal.PasswordChange.ExpectedHash). Argon2id work stays outside the
//     journal's transaction, so a concurrent lifecycle change -- a reset
//     landing, an email confirmation closing every credential family -- cannot
//     be half-applied: the UPDATE matches no row and
//     journal.ErrPasswordCredentialChanged comes back instead.
//
//   - Nothing an attacker submits distinguishes one failure from another. A
//     wrong current password, an Account with no credential row at all, and a
//     credential that moved between the verify and the write all answer the
//     same generic 401 invalid_credentials, and the credential lookup is keyed
//     by the caller's Account id rather than by any address, so the check does
//     not depend on a value another route can change underneath it.
//
//   - Success revokes the caller's own Browser session along with every other
//     one, every other credential family, and every outstanding Account
//     action. That is deliberate rather than a convenience: a password change
//     is how somebody evicts a session they do not control, and a change that
//     spared the session that made it would leave the operator unable to say
//     which live sessions predate the new password. The response expires the
//     session cookie to match the tombstone the transaction already wrote.
//
//   - Submitting the current password as the replacement is permitted, and
//     still performs the full revocation above. It is a legitimate way to
//     evict every other session without memorizing a new secret, and refusing
//     it would answer a question about the stored credential that this route
//     does not otherwise answer.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password" binding:"required"`
	NewPassword     string `json:"new_password" binding:"required"`
}

// changePasswordWire retains both JSON string tokens until strict decoding,
// so malformed UTF-8 and unpaired UTF-16 surrogate escapes cannot become a
// different password through encoding/json's replacement-rune behavior.
type changePasswordWire struct {
	CurrentPassword json.RawMessage `json:"current_password"`
	NewPassword     json.RawMessage `json:"new_password"`
}

// UnmarshalJSON makes the two-member request grammar closed. encoding/json's
// ordinary struct decoding keeps the last duplicate key; a credential change
// must instead reject duplicate current_password or new_password values.
func (r *changePasswordWire) UnmarshalJSON(data []byte) error {
	r.CurrentPassword, r.NewPassword = nil, nil
	dec := json.NewDecoder(bytes.NewReader(data))
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return errors.New("password body must be a JSON object")
	}
	seenCurrent, seenNew := false, false
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		field, ok := token.(string)
		if !ok {
			return errors.New("password body field name is not a string")
		}
		switch field {
		case "current_password":
			if seenCurrent {
				return fmt.Errorf("json: duplicate field %q", field)
			}
			if err := dec.Decode(&r.CurrentPassword); err != nil {
				return err
			}
			seenCurrent = true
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
		return errors.New("password body did not end as a JSON object")
	}
	return nil
}

// maxChangePasswordBodyBytes is a per-route cap far smaller than
// maxRequestBody, like maxLoginBodyBytes and maxProfileBodyBytes -- but four
// times theirs, because this is the only route carrying TWO values bounded by
// auth.MaxPasswordBytes (1024 bytes each) rather than one short string. A
// password is accepted byte for byte, and encoding/json may spend six
// characters (\uXXXX) on one of those bytes, so a legitimate maximal pair can
// arrive as roughly 12KB of escaped JSON. A 4<<10 cap would answer 413 to a
// body this route is required to accept.
const maxChangePasswordBodyBytes = 16 << 10

const passwordBodyMalformedDetail = `Body must be exactly {"current_password":string,"new_password":string}.`

// @Summary      Change the caller's password
// @Description  Browser (pending Accounts included), requires X-CSRF-Token. No query parameters. Body exactly current_password and new_password JSON strings. New passwords are 15-128 Unicode characters, preserve every supplied byte including spaces, and are bounded before Argon2id work. Success revokes every Browser session (including this one), every other credential family, and every outstanding Account action.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Security     BrowserSession
// @Param        X-CSRF-Token  header  string                 true  "token issued by GET /api/auth/csrf"
// @Param        body          body    changePasswordRequest  true  "current and new password"
// @Success      204  "no content"
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      413  {object}  errorBody
// @Failure      415  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Router       /api/me/password [put]
func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	u := principalFromContext(r.Context())
	if u == nil {
		writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Browser session is required.")
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "PUT /api/me/password accepts no query parameters")
		return
	}
	if result := s.limits.accountMuts.Take(string(u.UserID), time.Now()); !result.Allowed {
		writeRetryAfter(w, result.RetryAfter)
		return
	}
	if !hasJSONContentType(r) {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		return
	}

	// The shared decoder's DisallowUnknownFields is inert against
	// changePasswordWire's custom UnmarshalJSON, which is exactly why that
	// type refuses unknown fields itself; everything else the helper enforces
	// -- the per-route cap, 413 versus 422, nothing after the object -- is the
	// same contract every other write route in this package answers.
	var wire changePasswordWire
	if !decodeExactJSONObject(w, r, maxChangePasswordBodyBytes, passwordBodyMalformedDetail, &wire) {
		return
	}

	currentPassword, currentOK := decodeStrictJSONString(wire.CurrentPassword)
	newPassword, newOK := decodeStrictJSONString(wire.NewPassword)
	if wire.CurrentPassword == nil || wire.NewPassword == nil || !currentOK || !newOK {
		writeError(w, http.StatusUnprocessableEntity, passwordBodyMalformedDetail)
		return
	}
	// The 15-128 character rule is auth.ValidatePassword's, not this route's:
	// api.md step 04 states it once for every endpoint that stores a chosen
	// password, so registration and reset enforce the same function rather
	// than a copy of these bounds.
	if err := auth.ValidatePassword(newPassword); err != nil {
		writeError(w, http.StatusUnprocessableEntity, newPasswordErrorDetail(err))
		return
	}

	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for password change: %v", err)
		writeError(w, http.StatusInternalServerError, "could not change password")
		return
	}
	// The credential is looked up by the caller's Account id, never by the
	// address it happens to be registered under: an address can move (issue
	// #75's email change), and the Account id cannot.
	cred, err := j.Accounts().LookupCredentialByUserID(u.UserID)
	if err != nil {
		s.logger.Printf("flip web: lookup current credential: %v", err)
		writeError(w, http.StatusInternalServerError, "could not change password")
		return
	}
	// expected is the hash the update below is made conditional on, bound here
	// so the success path never dereferences a pointer. stored stays nil for an
	// Account with no credential row, which auth.VerifyPassword answers with
	// the same fixed Argon2id work schedule as a real hash -- see handleLogin
	// and handleRequestEmailChange for the same call and the same reasoning.
	var expected auth.EncodedHash
	var stored *auth.EncodedHash
	if cred != nil && cred.Hash != "" {
		expected = cred.Hash
		stored = &expected
	}
	if _, err := auth.VerifyPassword([]byte(currentPassword), stored); err != nil {
		if errors.Is(err, auth.ErrPasswordHashBusy) {
			writeRetryAfter(w, time.Second)
			return
		}
		writeErrorCode(w, http.StatusUnauthorized, "invalid_credentials", "Incorrect current password.")
		return
	}
	// VerifyPassword already rejects a nil stored hash, so this is unreachable
	// today. It is spelled out rather than assumed because the assumption is
	// invisible from here, and "no credential row" must answer the same generic
	// 401 as a wrong password on a credential-change path -- never a panic.
	if stored == nil {
		writeErrorCode(w, http.StatusUnauthorized, "invalid_credentials", "Incorrect current password.")
		return
	}

	newHash, err := auth.HashPassword([]byte(newPassword))
	if err != nil {
		if errors.Is(err, auth.ErrPasswordHashBusy) {
			writeRetryAfter(w, time.Second)
			return
		}
		s.logger.Printf("flip web: hash replacement password: %v", err)
		writeError(w, http.StatusInternalServerError, "could not change password")
		return
	}
	if err := j.Accounts().ChangePassword(r.Context(), journal.PasswordChange{
		UserID: u.UserID, ExpectedHash: expected, NewHash: newHash, NowMs: nowMS(),
	}); err != nil {
		if errors.Is(err, journal.ErrPasswordCredentialChanged) || errors.Is(err, journal.ErrInvalidAction) {
			writeErrorCode(w, http.StatusUnauthorized, "invalid_credentials", "Incorrect current password.")
			return
		}
		s.logger.Printf("flip web: replace password credential: %v", err)
		writeError(w, http.StatusInternalServerError, "could not change password")
		return
	}

	// The transaction tombstones the current durable Browser session too; the
	// matching response cookie makes the browser stop presenting it promptly.
	s.sessions.WriteSessionCookie(r.Context(), w, "", time.Time{})
	w.WriteHeader(http.StatusNoContent)
}

// newPasswordErrorDetail translates auth.ValidatePassword's typed reason into
// this route's response detail, the same shape profileDisplayNameErrorDetail
// uses for accounts.ValidateProfileDisplayName. The bounds are interpolated
// from the exported constants so the message cannot drift from the rule, and
// naming the reason is safe: it describes what the caller just typed about
// their own new password, not anything stored.
func newPasswordErrorDetail(err error) string {
	var invalid *auth.InvalidPasswordError
	if !errors.As(err, &invalid) {
		return "Invalid new password."
	}
	switch invalid.Reason {
	case auth.InvalidPasswordReasonTooShort:
		return fmt.Sprintf("new_password must contain at least %d Unicode characters.", auth.MinPasswordChars)
	case auth.InvalidPasswordReasonTooLong:
		return fmt.Sprintf("new_password must contain at most %d Unicode characters.", auth.MaxPasswordChars)
	case auth.InvalidPasswordReasonTooLarge:
		return fmt.Sprintf("new_password must be at most %d bytes.", auth.MaxPasswordBytes)
	default:
		return "Invalid new password."
	}
}
