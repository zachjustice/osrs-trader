package web

// errors.go is the shared {detail, code} error contract from
// plans/userlogin/contracts/api.md's "Common rules and types": detail is a
// safe human-readable message, code is the machine-readable discriminator,
// and the status code itself follows that file's fixed mapping. writeError
// (used throughout this package's existing handlers) keeps its original
// two-argument shape and derives code from status automatically, so no
// existing call site needed to change for this issue; writeErrorCode is for
// the handful of new call sites (policy denial, origin mismatch, CSRF) that
// need a more specific code than the status implies.
import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// errorBody is the wire shape of every JSON error response in this package.
type errorBody struct {
	Detail string `json:"detail"`
	Code   string `json:"code"`
}

// defaultCodeForStatus is api.md's status table, minus the statuses this
// package never returns for a JSON API error (401/403/404/409/413/422/429
// stay generic here; a handler that needs a more specific discriminator --
// e.g. 403 "email_verification_required" once step 04 exists -- calls
// writeErrorCode directly).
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

// codeForStatus returns api.md's discriminator for status, or "error" for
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

// writeError mirrors FastAPI's HTTPException JSON body plus api.md's
// machine-readable "code", derived from status. detail must never contain
// filesystem, SQL, or third-party library error text (api.md: "Do not
// expose SQL/errors containing personal values") -- callers here already
// pass operator-safe strings; nothing in this function inspects err values.
func writeError(w http.ResponseWriter, status int, detail string) {
	writeErrorCode(w, status, codeForStatus(status), detail)
}

// writeErrorCode is writeError with an explicit code, for a response whose
// discriminator is more specific than its status.
func writeErrorCode(w http.ResponseWriter, status int, code, detail string) {
	writeJSON(w, status, errorBody{Detail: detail, Code: code})
}

// rejectQueryAndBody answers the request and reports true when a route that
// takes neither a query string nor a body was given one. api.md's common
// rule is that unlisted query parameters are not supported, and several
// routes here have no body grammar at all, so the same two checks open every
// such handler; route is the caller's own "METHOD /path" spelling, for a
// message that names what the client actually called.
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
