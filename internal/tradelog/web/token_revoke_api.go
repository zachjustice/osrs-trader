package web

// token_revoke_api.go is issue #236's POST /api/auth/revoke: Plugin logout
// with a refresh credential instead of an access credential (ADR 0012, "Startup,
// expiry and logout"). A Plugin that logs out after its access credential
// expired, or in the middle of an interrupted refresh, holds only its saved
// refresh credential -- possibly one the server already consumed for a
// successor the Plugin never received. Either one ends the family it belongs
// to, so every RuneLite process sharing that connection loses access.
//
// It is RFC 7009 token revocation for the one public client, restricted to
// refresh credentials, and shares the token endpoint's transport rules
// (token_api.go): form encoding only, no cookie, no Authorization header, no
// query, a capped body, duplicate and owner-selecting parameters refused, and
// the OAuth error schema on every failure.
//
// What this endpoint deliberately is NOT:
//
//   - It is not an oracle. RFC 7009 section 2.2 answers an invalid credential
//     exactly like a revoked one, and so does this route: a current or
//     consumed credential, an unknown or malformed one, an access credential,
//     and an already revoked family all receive the same empty 200.
//   - It cannot choose what it revokes. The credential's own row names the
//     Account and family; no parameter names an owner, device or session.
//   - It issues nothing and extends nothing, and leaves the Linked device in
//     place so the next Connect can offer it again.

import (
	"net/http"
	"time"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// pluginRevokeTokenTypeHint is the one token_type_hint this route accepts:
// it revokes refresh credentials only. Access credentials end with their
// family through POST /api/auth/logout or this route.
const pluginRevokeTokenTypeHint = "refresh_token"

// @Summary      Log out a Plugin connection with its refresh credential
// @Description  Public, form-encoded RFC 7009 revocation for public client IDs flip-runelite and flip-runelite-persistent, for a Plugin that holds no access credential. token is a refresh credential of the connection: the current one or any consumed predecessor, including one whose refresh committed on the server but whose answer the Plugin never received. It revokes only the family that credential belongs to, ending every access and refresh credential of that Plugin session for every RuneLite process sharing it; the Linked device stays. It names no owner and cannot select another family, issue a credential or extend anything, and it serializes with refresh and recovery, so a concurrent refresh cannot undo it. Every well-formed request receives the same empty 200 whether the credential was current, consumed, unknown, malformed or already revoked. token_type_hint is optional and may only be refresh_token. This endpoint accepts no browser cookie, no Authorization header, no query parameter, no JSON body, no client secret, no scope, no device id and no owner id. Responses use the OAuth error schema and are Cache-Control: no-store.
// @Tags         auth
// @Accept       x-www-form-urlencoded
// @Param        client_id        formData  string  true   "flip-runelite or flip-runelite-persistent"
// @Param        token            formData  string  true   "the refresh credential: current or a consumed predecessor"
// @Param        token_type_hint  formData  string  false  "optional; refresh_token is the only accepted value"
// @Success      200  "revoked, or nothing to revoke"
// @Failure      400  {object}  oauthErrorBody
// @Failure      401  {object}  oauthErrorBody
// @Failure      413  {object}  oauthErrorBody
// @Failure      415  {object}  oauthErrorBody
// @Failure      429  {object}  oauthErrorBody
// @Failure      500  {object}  oauthErrorBody
// @Router       /api/auth/revoke [post]
func (s *Server) handleTokenRevoke(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	if r.Header.Get("Cookie") != "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "This endpoint accepts no browser cookie.")
		return
	}
	if r.Header.Get("Authorization") != "" {
		if challenge := tokenAuthenticationChallenge(r.Header.Get("Authorization")); challenge != "" {
			w.Header().Set("WWW-Authenticate", challenge)
		}
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "This endpoint accepts no client authentication.")
		return
	}
	if r.URL.RawQuery != "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "This endpoint accepts no query parameters.")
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
	if !journal.ValidPluginClientID(form.Get("client_id")) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client", "client_id is not recognized.")
		return
	}
	if form.Get("token") == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", tokenMalformedDetail)
		return
	}
	if form.Has("token_type_hint") && form.Get("token_type_hint") != pluginRevokeTokenTypeHint {
		writeOAuthError(w, http.StatusBadRequest, "unsupported_token_type", "Only refresh credentials are revoked here.")
		return
	}

	// After every pure check and before the only call that writes, as in
	// handleTokenExchange.
	clientAddr, ok := s.security.resolveClientAddr(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !ok {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Request forwarding information is malformed.")
		return
	}
	if res := s.limits.tokenRevoke.Take(clientAddr.String(), time.Now()); !res.Allowed {
		writeOAuthRetryAfter(w, res.RetryAfter)
		return
	}

	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for plugin revocation: %v", err)
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Could not complete the revocation.")
		return
	}
	if err := j.PluginCredentials().RevokeByRefresh(r.Context(), journal.RevokePluginRefreshFamily{
		RefreshToken: form.Get("token"),
		ClientID:     form.Get("client_id"),
		NowMs:        nowMS(),
	}); err != nil {
		// Deliberately not the wrapped error, as in handleTokenExchange.
		s.logger.Print("flip web: plugin revocation failed")
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Could not complete the revocation.")
		return
	}
	w.WriteHeader(http.StatusOK)
}
