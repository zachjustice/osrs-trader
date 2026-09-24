package web

// profile_api.go is issue #74's PUT /api/me/profile: a pending or active
// Browser Account changing its own non-unique display name. It requires
// only PolicyBrowser (see web.go's registration), not
// PolicyVerifiedBrowser -- a pending Account may already pick the label a
// verification email and every later page shows it under -- and it shares
// ownedJournal/journalForPrincipal with offers_api.go, so the Account this
// mutates is always the caller's own, never one named by request input.
import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/zachjustice/osrs-trader/internal/accounts"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

type updateProfileRequest struct {
	DisplayName string `json:"display_name"`
}

// updateProfileWire is what the handler actually decodes into: the wire
// contract is identical to updateProfileRequest's (display_name, a JSON
// string), but display_name is captured raw rather than unmarshaled
// straight into a Go string. Unmarshaling straight into a string silently
// substitutes U+FFFD for a malformed UTF-8 byte or an unpaired UTF-16
// surrogate escape instead of erroring; decodeStrictJSONString below
// refuses both instead of laundering them into an innocuous-looking
// replacement character. updateProfileRequest stays the Swagger-documented
// type -- and profileBody's test helper's encode target -- since its wire
// shape is unchanged; only how the server reads that same shape differs.
type updateProfileWire struct {
	DisplayName json.RawMessage `json:"display_name"`
}

type updateProfileResponse struct {
	User userJSON `json:"user"`
}

// maxProfileBodyBytes is a per-route cap far smaller than maxRequestBody,
// exactly like maxLoginBodyBytes and maxOverrideBodyBytes: this route's
// entire grammar is one short string field.
const maxProfileBodyBytes = 4 << 10

// profileBodyMalformedDetail is the 422 detail shared by every shape of
// malformed body this route can see -- a decode error the JSON scanner
// itself catches, and a display_name string decodeStrictJSONString refuses
// after the scanner accepted it as syntactically valid JSON.
const profileBodyMalformedDetail = `Body must be exactly {"display_name":string}.`

// @Summary      Update the caller's display name
// @Description  Browser (pending Accounts included), requires X-CSRF-Token. No query parameters. Body exactly {"display_name": string}, 1-80 Unicode characters after trimming, no control characters. Changes only the caller's own display name and Account timestamp -- never email, password, status, role, verification state, or any session/credential -- and returns the freshly committed User.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Security     BrowserSession
// @Param        X-CSRF-Token  header    string                    true  "token issued by GET /api/auth/csrf"
// @Param        body          body      updateProfileRequest      true  "display_name: 1-80 characters"
// @Success      200   {object}  updateProfileResponse
// @Failure      400   {object}  errorBody
// @Failure      401   {object}  errorBody
// @Failure      413   {object}  errorBody
// @Failure      415   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Router       /api/me/profile [put]
func (s *Server) handleUpdateProfile(w http.ResponseWriter, r *http.Request) {
	j, ok := s.ownedJournal(w, r, "could not update your profile")
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "PUT /api/me/profile accepts no query parameters")
		return
	}
	// The shared authenticated-Account mutation limiter, keyed by the
	// Principal ownedJournal just proved exists -- the same registry
	// logout, session revocation, and override writes share (limits.go).
	if res := s.limits.accountMuts.Take(string(j.UserID()), time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}
	if !hasJSONContentType(r) {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type",
			"Content-Type must be application/json.")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxProfileBodyBytes)
	var req updateProfileWire
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		status, detail := decodeErrorResponse(err, profileBodyMalformedDetail)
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

	// An absent field or an explicit JSON null both mean "nothing was
	// submitted" -- ValidateProfileDisplayName answers that with its own
	// specific Empty reason, so it is handled the same way it always was
	// rather than folded into the generic malformed-body detail below.
	var rawDisplayName string
	if req.DisplayName != nil && string(req.DisplayName) != "null" {
		decoded, ok := decodeStrictJSONString(req.DisplayName)
		if !ok {
			writeError(w, http.StatusUnprocessableEntity, profileBodyMalformedDetail)
			return
		}
		rawDisplayName = decoded
	}

	displayName, err := accounts.ValidateProfileDisplayName(rawDisplayName)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, profileDisplayNameErrorDetail(err))
		return
	}

	updated, err := j.UpdateDisplayName(displayName, nowMS())
	if err != nil {
		if errors.Is(err, journal.ErrAccountNotFound) {
			// The session reload at the top of this request (ownedJournal
			// -> journalForPrincipal -> authenticateBrowser) proved this
			// Account existed moments ago; losing it between then and this
			// write means it stopped existing mid-request, an event this
			// build has no path to trigger deliberately. Answer generically
			// rather than invent a status for a case that cannot currently
			// happen.
			s.logger.Printf("flip web: update display name: account vanished mid-request")
			writeError(w, http.StatusInternalServerError, "could not update your profile")
			return
		}
		s.logger.Printf("flip web: update display name: %v", err)
		writeError(w, http.StatusInternalServerError, "could not update your profile")
		return
	}

	// Advance the idle deadline on this successful mutation, exactly like
	// handleMe's own comment: a refresh failure (including a concurrent
	// revocation of this same session losing the race) must not invalidate
	// a request already authorized by the session state loaded at the top
	// of it. The next request re-authenticates from scratch.
	if sessionLoaded(r.Context()) {
		if err := s.commitSession(r.Context(), w); err != nil {
			s.logger.Printf("flip web: refresh session before profile response: %v", err)
		}
	}
	writeJSON(w, http.StatusOK, updateProfileResponse{User: toUserJSON(updated)})
}

// decodeStrictJSONString decodes raw -- one JSON string token, exactly as
// json.Decoder captured it into a json.RawMessage field -- into the Go
// string it denotes, or reports ok=false rather than ever substituting
// U+FFFD the way unmarshaling straight into a string field would.
//
// The standard decoder has already proven raw syntactically valid JSON
// before handing it here: a balanced pair of quotes, every escape one of
// ["\/bfnrtu], and exactly four hex digits after every \u. What it does NOT
// validate is the two things this function exists to catch: a raw byte
// sequence that is not valid UTF-8, and a \uXXXX escape in the UTF-16
// surrogate range (0xD800-0xDFFF) with no valid pairing -- both of which
// its own unquoting step would otherwise paper over with a replacement
// character instead of refusing.
func decodeStrictJSONString(raw json.RawMessage) (string, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", false
	}
	body := raw[1 : len(raw)-1]

	var out strings.Builder
	out.Grow(len(body))
	const noSurrogate = -1
	highSurrogate := noSurrogate

	for i := 0; i < len(body); {
		if body[i] != '\\' {
			r, size := utf8.DecodeRune(body[i:])
			if r == utf8.RuneError && size <= 1 {
				return "", false
			}
			if highSurrogate != noSurrogate {
				return "", false
			}
			out.WriteRune(r)
			i += size
			continue
		}
		if i+1 >= len(body) {
			return "", false
		}
		if body[i+1] != 'u' {
			if highSurrogate != noSurrogate {
				return "", false
			}
			var lit byte
			switch body[i+1] {
			case '"':
				lit = '"'
			case '\\':
				lit = '\\'
			case '/':
				lit = '/'
			case 'b':
				lit = '\b'
			case 'f':
				lit = '\f'
			case 'n':
				lit = '\n'
			case 'r':
				lit = '\r'
			case 't':
				lit = '\t'
			default:
				return "", false
			}
			out.WriteByte(lit)
			i += 2
			continue
		}
		if i+6 > len(body) {
			return "", false
		}
		v, err := strconv.ParseUint(string(body[i+2:i+6]), 16, 32)
		if err != nil {
			return "", false
		}
		r := rune(v)
		i += 6
		switch {
		case highSurrogate != noSurrogate:
			if r < 0xDC00 || r > 0xDFFF {
				return "", false
			}
			out.WriteRune(utf16.DecodeRune(rune(highSurrogate), r))
			highSurrogate = noSurrogate
		case r >= 0xD800 && r <= 0xDBFF:
			highSurrogate = int(r)
		case r >= 0xDC00 && r <= 0xDFFF:
			return "", false
		default:
			out.WriteRune(r)
		}
	}
	if highSurrogate != noSurrogate {
		return "", false
	}
	return out.String(), true
}

// hasJSONContentType reports whether r's Content-Type header names
// application/json, ignoring parameters like charset. A missing or
// malformed header, or any other media type, is rejected -- this route's
// only accepted body shape is JSON, and a client sending anything else has
// not read the API's contract.
func hasJSONContentType(r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return mediaType == "application/json"
}

// profileDisplayNameErrorDetail turns an *accounts.InvalidDisplayNameError
// into the safe, specific 422 detail this route answers with. It never
// echoes the candidate value -- InvalidDisplayNameError itself carries only
// the reason, never the rejected string.
func profileDisplayNameErrorDetail(err error) string {
	var invalid *accounts.InvalidDisplayNameError
	if !errors.As(err, &invalid) {
		return "Invalid display name."
	}
	switch invalid.Reason {
	case accounts.InvalidDisplayNameReasonEmpty:
		return "display_name must contain at least one non-whitespace character."
	case accounts.InvalidDisplayNameReasonTooLong:
		return "display_name must be at most 80 characters."
	case accounts.InvalidDisplayNameReasonControlCharacter:
		return "display_name must not contain control characters."
	default:
		return "Invalid display name."
	}
}
