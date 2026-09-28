package web

// authorize_api.go is issue #89's GET /api/auth/authorize: the fixed public
// client `flip-runelite`'s Authorization Code + S256 PKCE entry point,
// opened by the RuneLite Plugin's external-browser navigation
// (docs: issue #6's product decision, "loopback PKCE").
//
// This handler does exactly one thing: validate the incoming request as
// strictly as the loopback PKCE contract requires, then persist it as one
// unowned, 30-minute pending row through journal.PluginAuthorizations.Create
// (issue #103). It authorizes nothing and issues no credential -- there is
// no Browser session check here at all, deliberately: an anonymous caller
// and a signed-in caller create the identical shape of unowned row, because
// deciding what a caller sees or may do next is Browser preview (#90) and
// approval/denial (#91), neither of which this ticket implements. The
// created row's request_id is the "server-side opaque handle" #90's own
// preview route consumes; nothing here ever writes it into a `return_to`
// value or any other redirect target, so there is no raw request body,
// verifier, or owner for such a value to carry.
//
// Every validation this file performs is exactly the part
// journal.PluginAuthorizations.Create cannot: response_type and
// code_challenge_method are pure OAuth protocol markers Create never sees,
// the redirect_uri's loopback shape (host, port, path, absence of userinfo/
// fragment/query) is a security boundary Create leaves to its caller by
// design, and requested_device_id's UUID syntax is passed through by Create
// unexamined. Everything Create validates on its own -- client_id, S256
// challenge syntax, non-blank state/device_name, canonical scope -- is left
// to it rather than re-implemented here, so there is exactly one place that
// decides what a canonical PKCE request looks like.
//
// Taking no credential is what makes this the one route where abuse limiting
// is not optional. Every other public endpoint either writes nothing
// (`GET /api/auth/csrf`), consumes a credential whose own entropy is the real
// defense (the action-token redemptions), or spends a mail budget before it
// creates anything (`POST /api/auth/register`). Here a caller who presents
// nothing at all causes an INSERT, so a per-client-address budget
// (limits.go's authorizeStart) decides how fast the shared journal can be
// made to grow, and PluginAuthorizations.Create discards pending rows that
// have passed their expiry rather than accumulating them. Between the two,
// the pending population is bounded by what was admitted in the last 30
// minutes instead of by how long the process has been running. Neither
// mechanism is a substitute for the other: the limiter alone still grows
// without bound over time, and the expiry alone still lets one caller decide
// the bound.
import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// pluginRedirectCallbackPath is the one fixed local path every loopback
// redirect_uri must use. It is fixed for every Plugin build, not chosen per
// request, so validating it here is what makes "the fixed callback path"
// (issue #89's acceptance criteria) a real check rather than a comment.
const pluginRedirectCallbackPath = "/callback"

// pluginLoopbackHosts is the only two hosts issue #89 accepts, spelled
// exactly as the acceptance criteria states them: numeric IPv4 and IPv6
// loopback, never a DNS name (not even "localhost"), never a wildcard, and
// never any other address in the loopback block.
var pluginLoopbackHosts = map[string]bool{"127.0.0.1": true, "::1": true}

// pluginAuthorizeKnownParams is every protocol parameter this endpoint
// recognizes. A duplicate of one of THESE must be rejected; a parameter
// outside this set is simply ignored, whether it appears once or many
// times, per the acceptance criteria's "Unrecognized OAuth request
// parameters are ignored unless a cited standard requires otherwise" (no
// parameter this route accepts cites such a standard).
var pluginAuthorizeKnownParams = []string{
	"response_type", "client_id", "redirect_uri", "code_challenge",
	"code_challenge_method", "state", "scope", "device_name", "requested_device_id",
}

type authorizeResponse struct {
	RequestID   string `json:"request_id"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
}

const authorizeInvalidRequestDetail = "The authorization request is invalid."

// @Summary      Begin a loopback PKCE Plugin authorization
// @Description  Public. Validates a fixed-client Authorization Code + S256 PKCE request from the RuneLite Plugin's external-browser navigation and persists it as one unowned, 30-minute pending request. A browser Accept: text/html navigation redirects to /authorize carrying only the opaque request_id; API callers continue to receive JSON. Creates no Account link, device, session, or code. redirect_uri must be an exact numeric 127.0.0.1 or [::1] loopback URI with a nonzero port and the fixed /callback path; code_challenge_method must be S256. Valid requests are limited per client address; an expired pending request is discarded rather than retained. Every response is Cache-Control: no-store.
// @Tags         auth
// @Produce      json
// @Param        response_type          query  string  true   "must be the literal value code"
// @Param        client_id              query  string  true   "must be the fixed public client id flip-runelite"
// @Param        redirect_uri           query  string  true   "exact numeric loopback URI with the fixed callback path"
// @Param        code_challenge         query  string  true   "S256 challenge, base64url(SHA-256(verifier))"
// @Param        code_challenge_method  query  string  true   "must be the literal value S256"
// @Param        state                  query  string  true   "opaque caller-chosen value, echoed unmodified at approval"
// @Param        scope                  query  string  false  "canonical space-delimited subset; omitted means every fixed scope"
// @Param        device_name            query  string  true   "untrusted installation label, shown at preview/approval only"
// @Param        requested_device_id    query  string  false  "untrusted same-Account reauthorization hint, a canonical UUID"
// @Success      200  {object}  authorizeResponse
// @Failure      400  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Router       /api/auth/authorize [get]
func (s *Server) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_request",
			"The authorization request query string is malformed.")
		return
	}
	for _, key := range pluginAuthorizeKnownParams {
		if len(values[key]) > 1 {
			writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_request",
				key+" must be present at most once.")
			return
		}
	}
	if values.Get("response_type") != "code" {
		writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_request", `response_type must be "code".`)
		return
	}
	if values.Get("client_id") != journal.PluginClientID {
		writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_request", "client_id is not recognized.")
		return
	}
	if values.Get("code_challenge_method") != "S256" {
		writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_request", `code_challenge_method must be "S256".`)
		return
	}
	redirectURI := values.Get("redirect_uri")
	if !validPluginLoopbackRedirectURI(redirectURI) {
		writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_request",
			"redirect_uri must be an exact numeric loopback URI (127.0.0.1 or [::1]) with a nonzero port and the fixed callback path.")
		return
	}
	var hint *string
	if raw := values.Get("requested_device_id"); raw != "" {
		canonical, ok := canonicalUUID(raw)
		if !ok {
			writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_request",
				"requested_device_id must be a canonical UUID.")
			return
		}
		hint = &canonical
	}

	// The budget goes here: after every check above, which is pure and cheap
	// and writes nothing, and before the only call in this handler that
	// persists anything. A malformed request costs the caller no budget
	// because it costs the journal no row (registration_api.go orders its
	// own send budget against validation for the same reason); a VALID
	// request is exactly the thing that has to be bounded, since this route
	// takes no credential and its row is created for anyone who asks.
	clientAddr, ok := s.security.resolveClientAddr(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !ok {
		writeErrorCode(w, http.StatusBadRequest, "invalid_forwarding",
			"Request forwarding information is malformed.")
		return
	}
	if res := s.limits.authorizeStart.Take(clientAddr.String(), time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}

	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for plugin authorization: %v", err)
		writeError(w, http.StatusInternalServerError, "could not start Plugin authorization")
		return
	}
	request, err := j.PluginAuthorizations().Create(r.Context(), journal.NewPluginAuthorization{
		ClientID:          values.Get("client_id"),
		RedirectURI:       redirectURI,
		CodeChallenge:     values.Get("code_challenge"),
		Scope:             values.Get("scope"),
		State:             values.Get("state"),
		DeviceName:        values.Get("device_name"),
		RequestedDeviceID: hint,
		NowMs:             nowMS(),
	})
	if err != nil {
		if errors.Is(err, journal.ErrInvalidPluginAuthorization) {
			writeErrorCode(w, http.StatusUnprocessableEntity, "invalid_request", authorizeInvalidRequestDetail)
			return
		}
		s.logger.Printf("flip web: create plugin authorization: %v", err)
		writeError(w, http.StatusInternalServerError, "could not start Plugin authorization")
		return
	}

	// Browser navigation starts at the same Plugin URL as API clients. Once
	// created, carry only the opaque handle into the page and account flow.
	// Explicit JSON clients retain the original response contract.
	if strings.Contains(r.Header.Get("Accept"), "text/html") &&
		!strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.Redirect(w, r, "/authorize?request_id="+url.QueryEscape(request.RequestID), http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, authorizeResponse{
		RequestID:   request.RequestID,
		ExpiresAtMs: request.RequestExpiresAtMs,
	})
}

// validPluginLoopbackRedirectURI is the redirect-parser security boundary
// the acceptance criteria calls out by name. It accepts only a numeric
// loopback host, a nonzero port, and the exact fixed callback path, and
// refuses userinfo, a fragment, a query string, an opaque (no-authority)
// form, and any scheme other than plain loopback HTTP -- the Plugin's local
// listener has no certificate to terminate TLS with, and HTTPS is this
// deployment's requirement for every NON-loopback hop, not this one.
//
// EscapedPath, not Path, is compared against the fixed path: EscapedPath
// returns the request's own raw encoding when that encoding is valid for
// the decoded path, so a percent-encoded variant of "/callback" (which
// Path would silently normalize away) is rejected rather than accepted as
// an alternate spelling of the one fixed path this contract names.
//
// The fragment and query check is on the raw string, not the parsed
// url.URL: net/url has no way to tell an absent fragment/query from an
// empty one -- "…/callback" and "…/callback#" both parse to Fragment ==
// "", and likewise RawQuery == "" for "…/callback" and "…/callback?" (the
// latter only sets the unrelated ForceQuery flag). The exact callback URI
// this contract names has neither component present at all, so a literal
// '#' or '?' anywhere in the raw redirect_uri is rejected outright; the
// fixed path never legitimately contains either character, encoded or not.
func validPluginLoopbackRedirectURI(raw string) bool {
	if raw == "" {
		return false
	}
	if strings.ContainsAny(raw, "#?") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Opaque != "" || u.User != nil {
		return false
	}
	if u.Scheme != "http" {
		return false
	}
	if !pluginLoopbackHosts[u.Hostname()] {
		return false
	}
	port := u.Port()
	if port == "" {
		return false
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return false
	}
	return u.EscapedPath() == pluginRedirectCallbackPath
}

// canonicalUUID reports whether raw is exactly a canonical 8-4-4-4-12
// hyphenated UUID (case-insensitively) -- not a URN, not an unhyphenated
// digest, not anything else uuid.Parse's looser grammar also accepts -- and
// returns its canonical lowercase form. This mirrors the same check
// internal/journal's owner-migration code uses for the identical reason: a
// requested_device_id is an untrusted hint that is never resolved here, but
// its SHAPE is this route's own responsibility since
// journal.PluginAuthorizations.Create stores it unexamined.
func canonicalUUID(raw string) (string, bool) {
	parsed, err := uuid.Parse(raw)
	if err != nil || len(raw) != 36 || !strings.EqualFold(parsed.String(), raw) {
		return "", false
	}
	return parsed.String(), true
}
