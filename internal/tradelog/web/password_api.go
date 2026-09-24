package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
	"unicode/utf8"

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

const (
	maxChangePasswordBodyBytes = 16 << 10
	minPasswordCharacters      = 15
	maxPasswordCharacters      = 128
)

const passwordBodyMalformedDetail = `Body must be exactly {"current_password":string,"new_password":string}.`

// @Summary      Change the caller's password
// @Description  Browser (pending Accounts included), requires X-CSRF-Token. No query parameters. Body exactly current_password and new_password JSON strings. New passwords are 15-128 Unicode characters, preserve every supplied byte including spaces, and are bounded before Argon2id work. Success revokes every Browser session (including this one), every other credential family, and every outstanding Account action.
// @Tags         auth
// @Accept       json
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

	r.Body = http.MaxBytesReader(w, r.Body, maxChangePasswordBodyBytes)
	var wire changePasswordWire
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		status, detail := decodeErrorResponse(err, passwordBodyMalformedDetail)
		writeError(w, status, detail)
		return
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			writeError(w, http.StatusUnprocessableEntity, "Body must contain exactly one JSON object.")
			return
		}
		status, detail := decodeErrorResponse(err, "Body must contain exactly one JSON object.")
		writeError(w, status, detail)
		return
	}

	currentPassword, currentOK := decodeStrictJSONString(wire.CurrentPassword)
	newPassword, newOK := decodeStrictJSONString(wire.NewPassword)
	if wire.CurrentPassword == nil || wire.NewPassword == nil || !currentOK || !newOK {
		writeError(w, http.StatusUnprocessableEntity, passwordBodyMalformedDetail)
		return
	}
	if !validNewPassword(newPassword) {
		writeError(w, http.StatusUnprocessableEntity,
			"new_password must contain 15 through 128 Unicode characters and fit the password byte limit.")
		return
	}

	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for password change: %v", err)
		writeError(w, http.StatusInternalServerError, "could not change password")
		return
	}
	normalizedEmail, err := auth.NormalizeEmail(u.Email)
	if err != nil {
		s.logger.Printf("flip web: normalize authenticated email for password change: %v", err)
		writeError(w, http.StatusInternalServerError, "could not change password")
		return
	}
	cred, err := j.Accounts().LookupCredentialByEmail(normalizedEmail.Key)
	if err != nil {
		s.logger.Printf("flip web: lookup current credential: %v", err)
		writeError(w, http.StatusInternalServerError, "could not change password")
		return
	}
	var stored *auth.EncodedHash
	if cred != nil && cred.User.UserID == u.UserID && cred.Hash != "" {
		stored = &cred.Hash
	}
	if _, err := auth.VerifyPassword([]byte(currentPassword), stored); err != nil {
		if errors.Is(err, auth.ErrPasswordHashBusy) {
			writeRetryAfter(w, time.Second)
			return
		}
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
		UserID: u.UserID, ExpectedHash: *stored, NewHash: newHash, NowMs: nowMS(),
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

func validNewPassword(password string) bool {
	return len(password) <= auth.MaxPasswordBytes &&
		utf8.RuneCountInString(password) >= minPasswordCharacters &&
		utf8.RuneCountInString(password) <= maxPasswordCharacters
}
