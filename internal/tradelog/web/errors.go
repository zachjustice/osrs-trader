package web

// errors.go is the shared {detail, code} error contract: detail is a
// safe human-readable message, code is the machine-readable discriminator,
// and the status code itself follows a fixed mapping. writeError
// (used throughout this package's existing handlers) keeps its original
// two-argument shape and derives code from status automatically, so no
// existing call site needed to change for this issue; writeErrorCode is for
// the handful of new call sites (policy denial, origin mismatch, CSRF) that
// need a more specific code than the status implies.
import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
)

// errorBody is the wire shape of every JSON error response in this package.
type errorBody struct {
	Detail string `json:"detail"`
	Code   string `json:"code"`
}

// defaultCodeForStatus is the API's status-to-code table, minus the statuses
// this package never returns for a JSON API error (401/403/404/409/413/422/429
// stay generic here; a handler that needs a more specific discriminator --
// e.g. 403 "email_verification_required" -- calls writeErrorCode directly).
var defaultCodeForStatus = map[int]string{
	http.StatusBadRequest:            "bad_request",
	http.StatusUnauthorized:          "authentication_required",
	http.StatusForbidden:             "forbidden",
	http.StatusNotFound:              "not_found",
	http.StatusConflict:              "conflict",
	http.StatusRequestEntityTooLarge: "payload_too_large",
	http.StatusUnprocessableEntity:   "invalid_fields",
	http.StatusTooManyRequests:       "rate_limited",
	http.StatusInternalServerError:   "internal_error",
	http.StatusServiceUnavailable:    "unavailable",
}

// codeForStatus returns the discriminator for status, or "error" for
// any status this package has no specific mapping for.
func codeForStatus(status int) string {
	if code, ok := defaultCodeForStatus[status]; ok {
		return code
	}
	return "error"
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError mirrors FastAPI's HTTPException JSON body plus a
// machine-readable "code", derived from status. detail must never contain
// filesystem, SQL, or third-party library error text, which can carry
// personal values -- callers here already pass operator-safe strings;
// nothing in this function inspects err values.
func writeError(w http.ResponseWriter, status int, detail string) {
	writeErrorCode(w, status, codeForStatus(status), detail)
}

// writeErrorCode is writeError with an explicit code, for a response whose
// discriminator is more specific than its status.
func writeErrorCode(w http.ResponseWriter, status int, code, detail string) {
	writeJSON(w, status, errorBody{Detail: detail, Code: code})
}

// rejectQueryAndBody answers the request and reports true when a route that
// takes neither a query string nor a body was given one. Unlisted query
// parameters are not supported, and several routes here have no body grammar
// at all, so the same two checks open every such handler; route is the
// caller's own "METHOD /path" spelling, for a message that names what the
// client actually called.
//
// It deliberately runs AFTER a personal route has authenticated its caller:
// an unauthenticated request must get the same 401 whatever it put in its
// query string.
func rejectQueryAndBody(w http.ResponseWriter, r *http.Request, route string) bool {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, route+" accepts no query parameters")
		return true
	}
	if requestHasBody(r) {
		writeError(w, http.StatusUnprocessableEntity, route+" accepts no request body")
		return true
	}
	return false
}

// bodyTooLarge reports whether err is the sentinel http.MaxBytesReader
// returns once limitBody's cap is exceeded, so a handler can answer 413
// instead of folding an oversized body into its own 422 "malformed JSON"
// path. See limitBody in web.go for where the cap is applied.
func bodyTooLarge(err error) bool {
	var tooLarge *http.MaxBytesError
	return errors.As(err, &tooLarge)
}

// decodeErrorResponse maps a json.Decoder.Decode error to the status/detail
// a handler should answer with: 413 verbatim for a body over limitBody's
// cap (bodyTooLarge), otherwise the caller's own malformed-body detail as
// 422. Every write handler in this package that decodes a body calls this
// instead of assuming 422, so an oversized body is never folded into
// "malformed JSON".
func decodeErrorResponse(err error, malformedDetail string) (status int, detail string) {
	if bodyTooLarge(err) {
		return http.StatusRequestEntityTooLarge, "Request body exceeds the maximum allowed size."
	}
	return http.StatusUnprocessableEntity, malformedDetail
}

// decodeExactJSONObject reads r's body as exactly one JSON object into dst,
// capped at limit bytes, with unknown fields refused and nothing permitted
// after the object. It answers the request and reports false on any
// failure -- 413 for an oversized body (decodeErrorResponse), 422 for every
// malformed shape, with malformedDetail naming the route's own grammar.
//
// It lives here, beside the mapping it shares, rather than in any one
// feature's file: "unlisted fields are refused" is a security rule for
// every write route in this package -- an owner smuggled into a body must
// never be silently ignored -- and a route that spelled the sequence out
// slightly differently would be the one that got it wrong. The per-route
// cap stays a parameter because each route's own maximum is part of that
// route's contract, not a package-wide constant.
func decodeExactJSONObject(w http.ResponseWriter, r *http.Request, limit int64, malformedDetail string, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		status, detail := decodeErrorResponse(err, malformedDetail)
		writeError(w, status, detail)
		return false
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		const trailing = "Body must contain exactly one JSON object."
		if err == nil {
			writeError(w, http.StatusUnprocessableEntity, trailing)
			return false
		}
		status, detail := decodeErrorResponse(err, trailing)
		writeError(w, status, detail)
		return false
	}
	return true
}

// decodeClosedObject decodes one JSON object's members into the raw
// destinations fields names, refusing an unknown member, a repeated member,
// and anything before or after the object itself.
//
// It exists for the routes whose fields must stay json.RawMessage until
// decodeStrictJSONString inspects them (a password, a display name -- see
// that function on why unmarshaling straight into a Go string launders
// malformed UTF-8 into U+FFFD). For those, decodeExactJSONObject's
// DisallowUnknownFields is inert, because a type with its own UnmarshalJSON
// never reaches the struct decoder that enforces it, so the type has to close
// its own grammar; this is the one implementation of that.
//
// Refusing a REPEATED member is the half encoding/json would not give even on
// a plain struct: its ordinary decoding keeps the last duplicate, which makes
// a credential-bearing body's meaning depend on which parser read it -- a
// proxy or audit log that recorded the first value would disagree with the
// secret this server actually stored.
func decodeClosedObject(data []byte, fields map[string]*json.RawMessage) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return errors.New("body must be a JSON object")
	}
	seen := map[string]bool{}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		name, ok := token.(string)
		if !ok {
			return errors.New("body field name is not a string")
		}
		dst, known := fields[name]
		if !known {
			return fmt.Errorf("json: unknown field %q", name)
		}
		if seen[name] {
			return fmt.Errorf("json: duplicate field %q", name)
		}
		if err := dec.Decode(dst); err != nil {
			return err
		}
		seen[name] = true
	}
	token, err = dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '}' {
		return errors.New("body did not end as a JSON object")
	}
	return nil
}

// parseExactInt reads one JSON number that is a plain integer literal that
// fits int64. A fraction, an exponent, a string, null or an overflow is not
// one.
func parseExactInt(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return 0, false
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	return n, err == nil
}

func parseExactBool(raw json.RawMessage) (value, ok bool) {
	switch string(raw) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// parseFiniteNumber reads one JSON number (integer or fractional) into a
// float64. The standard decoder refuses a string, an overflow to infinity and
// anything that is not a number; null is refused here because it would
// otherwise decode as a silent zero.
func parseFiniteNumber(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return 0, false
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return 0, false
	}
	return f, true
}

// singleJSONValue reports whether body is exactly one JSON value with only
// whitespace after it.
func singleJSONValue(body []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	var v json.RawMessage
	if err := dec.Decode(&v); err != nil {
		return false
	}
	_, err := dec.Token()
	return errors.Is(err, io.EOF)
}
