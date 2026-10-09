package web

// token_api.go is issue #92's POST /api/auth/token: the second and last leg
// of the loopback PKCE flow the RuneLite Plugin uses (issue #6's product
// decision, "loopback PKCE"). Issue #89 created the pending request, #90
// previewed it, #91 turned a verified Browser Principal's consent into a
// two-minute authorization code delivered to the Plugin's own loopback
// listener. This route is where that code -- and only the holder of the
// verifier whose S256 hash the code was bound to -- becomes a usable Plugin
// access credential.
//
// What this endpoint deliberately is NOT:
//
//   - It does not accept Browser identity. A cookie is refused outright, not
//     ignored: this is the one route where "the presented credential names
//     the Account" must mean the CODE and nothing else, so a request that
//     also carries a session is ambiguous by construction. It takes no CSRF
//     token for the same reason -- there is no cookie-authenticated action
//     here to protect (api.md: "Token acquisition endpoints using
//     form-encoded public-client grants do not accept browser cookies and do
//     not use cookie identity").
//   - It does not authenticate the client. Both accepted IDs are PUBLIC
//     capability names, not secrets, and a public client that shipped a secret
//     inside a RuneLite plugin jar would be handing it to every user. An
//     `Authorization` header -- the channel a confidential client would use
//     -- is answered 401 `invalid_client` exactly as RFC 6749 §5.2 requires
//     when client authentication was attempted and is not supported.
//
// Both grants return a refresh credential (ADR 0012, issue #232). The
// refresh_token grant rotates it inside the same Plugin session: the session
// is the credential family, so a refresh adds an access credential and
// replaces the refresh credential without creating a session, changing the
// Account or Linked device, or widening the scope. The grant also carries a
// 256-bit refresh_request_id, which lets the journal tell an interrupted retry
// of one operation apart from reuse of a consumed credential. It is a secret
// and never logged; neither it nor the client id authenticates anything.
//
// A retry of a committed refresh with its original refresh_request_id
// recovers the same pair for 24 hours (issue #233). Recovery never extends
// access: when the recovered access credential has under a second left, the
// 200 response omits access_token and expires_in and carries only
// refresh_token, token_type and scope. The Plugin saves that refresh
// credential and rotates again before any personal traffic. A recovery or
// rotation the deployment key cannot serve is 503 temporarily_unavailable
// with Retry-After, never invalid_grant, and changes nothing.
//
// Every failure a code holder can cause collapses into one sanitized
// `invalid_grant`, because the journal's own conditional consume cannot tell
// this handler which predicate failed and must not: a replayed code, an
// unknown code, a malformed code, the wrong verifier, a redirect that does
// not match the stored one byte for byte, a code past its two-minute
// deadline, a revoked Linked device, and an Account that is no longer active
// and verified are all one outcome with one message (ErrInvalidPluginCode).
// Distinguishing them would let whoever intercepted a callback URL probe
// which part of the binding they still need.
//
// One refusal is not this handler's own: a request presenting BOTH a cookie
// and a bearer header is answered by the policy layer's uniform
// checkCredentialConflict guard before any route sees it. The guard keeps
// its package-wide error shape for every other route, but recognizes this
// registered token route and renders its OAuth invalid_request response. The
// rule still applies uniformly regardless of policy, and this handler still
// refuses each credential on its own, so no combination reaches the grant.
//
// The redirect URI is compared for EXACT equality against the value stored
// with the code, and nothing here re-parses it. The dynamic-port allowance
// that RFC 8252 §7.3 requires of a loopback client applies when ACCEPTING an
// authorization request (authorize_api.go's validPluginLoopbackRedirectURI,
// which admits any port) -- never here, where the port the Plugin's listener
// actually bound is already part of the code's binding.
import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// maxTokenRequestBodyBytes caps the form body. The longer grammar is five
// short parameters -- the longest, a 128-character verifier, plus a 43-
// character code and a loopback URI -- so a couple of kilobytes is generous
// for every legitimate request and small enough that an oversized body is
// refused before it is parsed.
const maxTokenRequestBodyBytes int64 = 2048

// pluginTokenFormContentType is the only media type this route accepts. The
// token endpoint's request is form-encoded by RFC 6749 §4.1.3; JSON is not
// an alternate spelling of it, and accepting both would give one credential
// exchange two parsers.
const pluginTokenFormContentType = "application/x-www-form-urlencoded"

// The two grants this build supports.
const (
	pluginTokenGrantType   = "authorization_code"
	pluginRefreshGrantType = "refresh_token"
)

// pluginTokenGrantParams are the parameters each grant reads. A parameter
// that belongs only to the OTHER grant is refused rather than ignored: a
// request carrying both a code and a refresh credential is ambiguous about
// which one names the Account.
var pluginTokenGrantParams = map[string][]string{
	pluginTokenGrantType:   {"code", "redirect_uri", "code_verifier"},
	pluginRefreshGrantType: {"refresh_token", "refresh_request_id"},
}

// pluginTokenRefusedParams are the RECOGNIZED OAuth parameters this route
// refuses rather than ignores, because each one means the caller believes
// something about this endpoint that is not true, and silently dropping it
// would let that belief stand:
//
//   - client_secret/client_assertion/client_assertion_type: client
//     authentication, which a fixed public client has none of.
//   - scope: an authorization-code exchange has no scope parameter at all
//     (RFC 6749 §4.1.3). The granted scope is read out of the code's own row,
//     so a submitted one could only be an attempt to widen or narrow what the
//     operator consented to. A refresh inherits its session's scope for the
//     same reason; RFC 6749 §6's optional narrowing is not offered.
//   - device_id/requested_device_id/user_id/owner_id/account_id: HTTP input
//     must never select an owner or a device (root AGENTS.md). The code's
//     stored binding names both.
//
// Everything else unrecognized -- a parameter from a future standard
// extension, a client's own debugging field -- is IGNORED rather than
// refused, per RFC 6749 §3.2 ("the authorization server MUST ignore
// unrecognized request parameters"). The parameters each grant reads are
// pluginTokenGrantParams plus grant_type and client_id.
var pluginTokenRefusedParams = []string{
	"client_secret", "client_assertion", "client_assertion_type",
	"scope",
	"device_id", "requested_device_id", "user_id", "owner_id", "account_id",
}

// oauthErrorBody is RFC 6749 §5.2's error response -- this route's own error
// schema, deliberately NOT the package-wide {detail, code} errorBody, because
// an OAuth client library parses `error` and would not find it there. Every
// non-2xx response from this route uses this shape, including the transport
// failures (413/415/429) the surrounding middleware does not generate itself.
//
// error_description is always an operator-safe fixed sentence. No SQL text,
// library error, submitted value, code, verifier, redirect query, device
// label, Account id, or device id can reach it.
type oauthErrorBody struct {
	Error            string `json:"error" binding:"required" enums:"invalid_request,invalid_client,invalid_grant,unsupported_grant_type,unsupported_token_type,access_denied,slow_down,server_error,temporarily_unavailable"`
	ErrorDescription string `json:"error_description,omitempty"`
}

// tokenResponse is the exact, closed success shape of both grants: the bearer
// credential, its type, its whole-second remaining lifetime, the granted
// scope, and the refresh credential that replaces any presented one. There is
// deliberately no Account id, device id, session id or request id -- a Plugin
// needs none of them to use the credential, and GET /api/me (issue #93's
// bearer-accepting policy) is how identity is learned.
// token_type, scope and refresh_token are always present. access_token and
// expires_in are present together on every answer except a refresh recovery
// whose access credential has already expired (issue #233): that answer
// omits both rather than advertise a credential that cannot be used.
// There is deliberately no example value for either credential: a
// realistic-looking credential in a published contract is one a reader may
// try, and one a scanner may flag.
type tokenResponse struct {
	AccessToken  string `json:"access_token,omitempty"`
	TokenType    string `json:"token_type" binding:"required" enums:"Bearer"`
	ExpiresIn    int64  `json:"expires_in,omitempty" example:"3600" minimum:"1"`
	Scope        string `json:"scope" binding:"required"`
	RefreshToken string `json:"refresh_token" binding:"required"`
}

const (
	tokenInvalidGrantDetail = "The authorization grant is invalid, expired, or already used."
	tokenMalformedDetail    = "The token request is malformed."
)

// @Summary      Exchange a PKCE authorization code, or rotate a refresh credential, for Plugin credentials
// @Description  Public, form-encoded public-client grant with two grant types, for public client IDs flip-runelite (legacy 12-hour access) and flip-runelite-persistent (one-hour access). The client ID is bound at approval and fixes access lifetime for the family; upgrading a Plugin preserves its existing family lifetime. grant_type=authorization_code exchanges one approved authorization code plus the S256 code_verifier it was bound to: it takes exactly code, redirect_uri and code_verifier, redirect_uri must equal the value stored with the code exactly (the loopback dynamic-port allowance applies only when the authorization request is accepted), and the code is consumed at most once. grant_type=refresh_token takes exactly refresh_token and refresh_request_id, a fresh 256-bit unpadded base64url value per refresh operation that the Plugin saves before sending and reuses only to retry that operation. A refresh consumes the presented credential and returns its one successor within the same Plugin session, Account, Linked device and scope; it creates no session and moves the session's idle deadline to the earlier of 30 days from now and 90 days after Browser approval. A consumed refresh credential presented with a different refresh_request_id revokes its whole session. Repeating a consumed refresh credential with its ORIGINAL refresh_request_id recovers the same access_token and refresh_token, without minting anything or moving any deadline, while that refresh_token is still unused, the session, Linked device and Account are still eligible and the original refresh is less than 24 hours old; any other repeat of the original request revokes the whole session and returns invalid_grant. Both grants return access_token, its remaining lifetime in expires_in (never beyond the session), scope and refresh_token, except that a recovery whose access_token has under one second left omits access_token and expires_in: the client saves the refresh_token and rotates it again before calling GET /api/me. A parameter of the other grant or a repeated parameter is rejected and an unrecognized one is ignored. This endpoint accepts no browser cookie, no bearer header, no query parameter, no JSON body, no client secret or other client authentication, no scope, no device id and no owner id. An attempted Basic or Bearer client authentication receives a matching WWW-Authenticate challenge. Every failure of either grant (replay or reuse, unknown or malformed values, a wrong verifier or redirect, an expired code or session, a revoked session or device and an ineligible Account) returns the same sanitized invalid_grant and issues nothing. A refresh the server cannot encrypt or decrypt right now (an unavailable recovery key) returns 503 temporarily_unavailable with Retry-After and changes nothing; retry with the same values. Responses use the OAuth error schema and are Cache-Control: no-store.
// @Tags         auth
// @Accept       x-www-form-urlencoded
// @Produce      json
// @Param        grant_type          formData  string  true   "authorization_code or refresh_token"
// @Param        client_id           formData  string  true   "flip-runelite or flip-runelite-persistent"
// @Param        code                formData  string  false  "authorization_code only: the code delivered to the loopback callback"
// @Param        redirect_uri        formData  string  false  "authorization_code only: the exact redirect_uri the authorization request used"
// @Param        code_verifier       formData  string  false  "authorization_code only: the PKCE verifier, 43-128 unreserved characters"
// @Param        refresh_token       formData  string  false  "refresh_token only: the current refresh credential"
// @Param        refresh_request_id  formData  string  false  "refresh_token only: 256 random bits as 43 unpadded base64url characters, one per refresh operation"
// @Success      200  {object}  tokenResponse
// @Failure      400  {object}  oauthErrorBody
// @Failure      401  {object}  oauthErrorBody
// @Failure      409  {object}  oauthErrorBody
// @Failure      413  {object}  oauthErrorBody
// @Failure      415  {object}  oauthErrorBody
// @Failure      429  {object}  oauthErrorBody
// @Failure      500  {object}  oauthErrorBody
// @Failure      503  {object}  oauthErrorBody
// @Router       /api/auth/token [post]
func (s *Server) handleTokenExchange(w http.ResponseWriter, r *http.Request) {
	// RFC 6749 §5.1/§5.2: every token-endpoint response, success or failure,
	// is uncacheable. Set here rather than relying on the policy layer so the
	// guarantee holds on the raw, policy-free Handler() this package's own
	// tests drive too.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	// Credentials first, before anything is parsed: a request that presents
	// the wrong KIND of credential is refused whatever its body says.
	if r.Header.Get("Cookie") != "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request",
			"This endpoint accepts no browser cookie.")
		return
	}
	if r.Header.Get("Authorization") != "" {
		// RFC 6749 §5.2: "If the client attempted to authenticate via the
		// 'Authorization' request header field, the authorization server MUST
		// respond with an HTTP 401 (Unauthorized) status code" and a challenge
		// matching the authentication scheme it attempted.
		if challenge := tokenAuthenticationChallenge(r.Header.Get("Authorization")); challenge != "" {
			w.Header().Set("WWW-Authenticate", challenge)
		}
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client",
			"This endpoint accepts no client authentication.")
		return
	}
	if r.URL.RawQuery != "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request",
			"This endpoint accepts no query parameters.")
		return
	}
	if !hasFormContentType(r) {
		writeOAuthError(w, http.StatusUnsupportedMediaType, "invalid_request",
			"Content-Type must be "+pluginTokenFormContentType+".")
		return
	}

	form, ok := parseTokenForm(w, r)
	if !ok {
		return
	}
	grantType := form.Get("grant_type")
	if grantType == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", tokenMalformedDetail)
		return
	}
	own, supported := pluginTokenGrantParams[grantType]
	if !supported {
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type",
			"Only the authorization_code and refresh_token grants are supported.")
		return
	}
	if !journal.ValidPluginClientID(form.Get("client_id")) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client", "client_id is not recognized.")
		return
	}
	for other, params := range pluginTokenGrantParams {
		if other == grantType {
			continue
		}
		for _, key := range params {
			if form.Has(key) {
				writeOAuthError(w, http.StatusBadRequest, "invalid_request",
					"The "+grantType+" grant does not accept the "+key+" parameter.")
				return
			}
		}
	}
	for _, key := range own {
		if form.Get(key) == "" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", tokenMalformedDetail)
			return
		}
	}

	// The budget goes after every pure check and before the only call that
	// writes, the same ordering and for the same reason as authorize_api.go's:
	// a malformed request costs the caller nothing because it costs the
	// journal nothing. Here the thing to bound is attempts against a live
	// credential -- its 256 bits are what put guessing out of reach, but a
	// budget is what keeps a caller from spending the server's write lock
	// trying. Each grant has its own budget, so Plugins refreshing behind one
	// address cannot exhaust Connect for another installation there.
	clientAddr, ok := s.security.resolveClientAddr(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !ok {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request",
			"Request forwarding information is malformed.")
		return
	}
	limiter := s.limits.tokenExchange
	if grantType == pluginRefreshGrantType {
		limiter = s.limits.tokenRefresh
	}
	if res := limiter.Take(clientAddr.String(), time.Now()); !res.Allowed {
		writeOAuthRetryAfter(w, res.RetryAfter)
		return
	}

	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for plugin token exchange: %v", err)
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Could not complete the exchange.")
		return
	}
	now := nowMS()
	var issued journal.IssuedPluginSession
	if grantType == pluginRefreshGrantType {
		issued, err = j.PluginCredentials().Refresh(r.Context(), journal.RefreshPluginSession{
			RefreshToken: form.Get("refresh_token"),
			RequestID:    form.Get("refresh_request_id"),
			ClientID:     form.Get("client_id"),
			NowMs:        now,
			Keys:         s.security.RecoveryKeys,
		})
	} else {
		// Scope is deliberately left empty: the granted scope is the code's own
		// stored value, and a submitted one was already refused above. See
		// journal.RedeemPluginCode.
		issued, err = j.PluginCredentials().ExchangeCode(r.Context(), journal.RedeemPluginCode{
			Code:         form.Get("code"),
			ClientID:     form.Get("client_id"),
			RedirectURI:  form.Get("redirect_uri"),
			CodeVerifier: form.Get("code_verifier"),
			NowMs:        now,
		})
	}
	if err != nil {
		switch {
		case errors.Is(err, journal.ErrInvalidPluginCode), errors.Is(err, journal.ErrInvalidPluginRefresh):
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", tokenInvalidGrantDetail)
		case errors.Is(err, journal.ErrPluginRefreshUnavailable):
			// Nothing was written, and the Plugin keeps its credential and
			// pending request: this is a retryable outage, not a verdict.
			s.logger.Print("flip web: plugin refresh recovery key unavailable")
			w.Header().Set("Retry-After", strconv.Itoa(refreshUnavailableRetrySeconds))
			writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable",
				"The server cannot complete the refresh right now. Try again later.")
		case errors.Is(err, journal.ErrSessionLimitReached):
			writeOAuthError(w, http.StatusConflict, "access_denied",
				"Too many active sessions. Revoke a session and try again.")
		default:
			// Deliberately not the wrapped error: a future driver may include a
			// submitted field, the callback, or a digest in its error text.
			s.logger.Print("flip web: plugin token exchange failed")
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "Could not complete the exchange.")
		}
		return
	}

	// Reached only after the journal transaction committed, so nothing below
	// can describe a write that was rolled back. expires_in is the stored
	// access expiry counted from this request, rounded down, so the advertised
	// lifetime never outlasts the stored one or the session. An access
	// credential with under a whole second left is never advertised: a
	// recovery whose access credential has expired, or a rotation in the
	// session's last second, answers with the refresh credential alone.
	response := tokenResponse{
		TokenType:    "Bearer",
		Scope:        issued.Session.Scope,
		RefreshToken: string(issued.RefreshToken),
	}
	if expiresIn := (issued.AccessExpiresAtMs - now) / 1000; issued.AccessToken != "" && expiresIn >= 1 {
		response.AccessToken = string(issued.AccessToken)
		response.ExpiresIn = expiresIn
	}
	writeJSON(w, http.StatusOK, response)
}

// refreshUnavailableRetrySeconds is the Retry-After of a refresh the
// recovery key could not serve: long enough not to hammer a misconfigured
// deployment, short against the 24-hour recovery window.
const refreshUnavailableRetrySeconds = 60

// hasFormContentType reports whether r's media type is exactly the form
// encoding, ignoring parameters (a charset is permitted). A missing or any
// other Content-Type -- including application/json -- is not this route's.
func hasFormContentType(r *http.Request) bool {
	raw := r.Header.Get("Content-Type")
	if raw == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	return err == nil && mediaType == pluginTokenFormContentType
}

// parseTokenForm reads the capped body as one form-encoded parameter set,
// answering the request and reporting false on any failure.
//
// It parses the BODY only -- never r.URL's query, which the caller already
// refused outright -- so http.Request.ParseForm, which merges the two into
// one map, is deliberately not used: a parameter's meaning here must not
// depend on which side of the request it arrived on.
//
// A parameter present more than once is rejected rather than resolved.
// RFC 6749 §3.2 states request parameters "MUST NOT be included more than
// once", and the reason to enforce it on a credential exchange is the same
// one decodeClosedObject gives for JSON: encoding/json and url.ParseQuery
// disagree about which duplicate wins, so a proxy or audit log that recorded
// the other one would describe a different exchange than the one that
// happened. The check covers EVERY key, not just the recognized ones,
// because that is what the standard says.
func parseTokenForm(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxTokenRequestBodyBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		if bodyTooLarge(err) {
			writeOAuthError(w, http.StatusRequestEntityTooLarge, "invalid_request",
				"Request body exceeds the maximum allowed size.")
			return nil, false
		}
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", tokenMalformedDetail)
		return nil, false
	}
	form, err := url.ParseQuery(string(raw))
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", tokenMalformedDetail)
		return nil, false
	}
	for key, values := range form {
		if len(values) > 1 {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request",
				"Each parameter must be present at most once.")
			return nil, false
		}
		if slices.Contains(pluginTokenRefusedParams, key) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request",
				"This endpoint does not accept the "+key+" parameter.")
			return nil, false
		}
	}
	return form, true
}

func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	// Token middleware can deny a request before handleTokenExchange reaches
	// its own cache directives. Keep those responses just as uncacheable as
	// a handler-produced OAuth error, while leaving successful responses to
	// the handler that has the credential to protect.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, status, oauthErrorBody{Error: code, ErrorDescription: description})
}

// tokenAuthenticationChallenge returns the challenge that RFC 6749 §5.2
// requires for the supported authentication schemes a public client must not
// use. It deliberately does not reflect an unrecognized scheme: echoing an
// arbitrary request value into WWW-Authenticate would turn an invalid client
// credential into a response-header injection surface.
func tokenAuthenticationChallenge(authorization string) string {
	fields := strings.Fields(authorization)
	if len(fields) == 0 {
		return ""
	}
	switch strings.ToLower(fields[0]) {
	case "basic":
		return `Basic realm="flip"`
	case "bearer":
		return "Bearer"
	default:
		return ""
	}
}

// isTokenExchangeRequest identifies the registered OAuth endpoints -- the
// token exchange and refresh-credential revocation (token_revoke_api.go) --
// rather than merely matching a URL path. Middleware uses it for denials that
// run before the handler, so a wrong method keeps the ordinary package error
// contract instead of being mistaken for one of them.
func (s *Server) isTokenExchangeRequest(r *http.Request) bool {
	_, pattern := s.mux.Handler(r)
	return pattern == "POST /api/auth/token" || pattern == "POST /api/auth/revoke"
}

// writeTokenMiddlewareError preserves the OAuth error contract when outer
// middleware rejects the registered token endpoint before its handler can
// write. It reports whether it handled the response, so callers retain their
// established package-wide error body for all other routes.
func (s *Server) writeTokenMiddlewareError(w http.ResponseWriter, r *http.Request, description string) bool {
	if !s.isTokenExchangeRequest(r) {
		return false
	}
	writeOAuthError(w, http.StatusBadRequest, "invalid_request", description)
	return true
}

// writeOAuthRetryAfter is writeRetryAfter in this route's own error schema:
// api.md's "abuse limits may return 429 with Retry-After" applies to the
// token endpoints too, but an OAuth client parses `error`, not `code`.
func writeOAuthRetryAfter(w http.ResponseWriter, d time.Duration) {
	seconds := int((d + time.Second - 1) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeOAuthError(w, http.StatusTooManyRequests, "slow_down", "Too many attempts. Try again later.")
}
