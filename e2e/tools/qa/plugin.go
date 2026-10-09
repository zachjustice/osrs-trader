package main

// plugin.go builds the one input manual QA cannot produce by hand: a valid
// loopback PKCE authorization request for the fixed public client
// `flip-runelite`, the entry point issue #89 added and issue #90's Browser
// preview consumes.
//
// The values here are exactly what the RuneLite Plugin would generate before
// opening the system browser, and the compiled server validates them as
// strictly for this launcher as for the Plugin
// (internal/tradelog/web/authorize_api.go). The verifier is printed alongside
// the URL rather than embedded in it: it is the half that must never leave
// the client, and it is what a QA operator needs to finish the exchange by
// hand against issue #92's token endpoint.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net"
	"net/url"

	"github.com/zachjustice/osrs-trader/e2e/harness/hermetic"
)

const (
	// pluginClientID is the fixed public client id the server accepts; it is
	// not configurable, per issue #89's "the fixed public client".
	pluginClientID = "flip-runelite-persistent"
	// pluginCallbackPath is the one local path a loopback redirect_uri may
	// use, fixed for every Plugin build.
	pluginCallbackPath = "/callback"
	// pluginDeviceName is the untrusted installation label the preview and
	// approval pages display. Naming the launcher here is deliberate: a QA
	// operator looking at a preview page should be able to tell a launcher
	// request apart from one a real Plugin made.
	pluginDeviceName = "RuneLite (flip QA launcher)"
)

// pluginRequest is one authorization request's client-side state.
type pluginRequest struct {
	// RedirectURI is the numeric loopback callback the Plugin would listen
	// on. Nothing listens there during a QA run -- the Plugin side of the
	// flow (issue #99) is unbuilt -- so approving leaves the code in the
	// browser's URL bar for the operator to exchange by hand. The port is
	// reserved so the URI is one the server accepts, and so the failed
	// navigation is a connection refusal rather than a foreign service.
	RedirectURI string
	// Verifier is the PKCE secret. It stays in this process and in the
	// launcher's own output; only Challenge travels.
	Verifier  string
	Challenge string
	// State is the opaque value the server echoes back at approval, which is
	// what lets a QA operator confirm the round trip was their own request.
	State      string
	DeviceName string
}

// newPluginRequest generates a fresh request: a 32-byte verifier, its S256
// challenge, a random state, and a free loopback port for the callback.
func newPluginRequest() (pluginRequest, error) {
	verifier, err := randomURLSafe(32)
	if err != nil {
		return pluginRequest{}, fmt.Errorf("generate a PKCE verifier: %w", err)
	}
	state, err := randomURLSafe(16)
	if err != nil {
		return pluginRequest{}, fmt.Errorf("generate an authorization state: %w", err)
	}
	port, err := freeLoopbackPort()
	if err != nil {
		return pluginRequest{}, err
	}
	sum := sha256.Sum256([]byte(verifier))
	return pluginRequest{
		RedirectURI: fmt.Sprintf("http://127.0.0.1:%s%s", port, pluginCallbackPath),
		Verifier:    verifier,
		Challenge:   base64.RawURLEncoding.EncodeToString(sum[:]),
		State:       state,
		DeviceName:  pluginDeviceName,
	}, nil
}

// EntryURL is the absolute URL the Plugin would open in the system browser.
// Navigating to it with a browser's Accept header lands on the /authorize
// page carrying only the server's opaque handle; an API client receives the
// handle as JSON instead.
func (p pluginRequest) EntryURL(baseURL string) string {
	v := url.Values{
		"response_type":         {"code"},
		"client_id":             {pluginClientID},
		"redirect_uri":          {p.RedirectURI},
		"code_challenge":        {p.Challenge},
		"code_challenge_method": {"S256"},
		"state":                 {p.State},
		"device_name":           {p.DeviceName},
	}
	return baseURL + "/api/auth/authorize?" + v.Encode()
}

// freeLoopbackPort reserves and immediately releases an ephemeral loopback
// port, so the printed redirect_uri names a port nothing else is using.
func freeLoopbackPort() (string, error) {
	addr, err := hermetic.FreeLoopbackAddr()
	if err != nil {
		return "", err
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("split the reserved loopback address %q: %w", addr, err)
	}
	return port, nil
}

// randomURLSafe returns n cryptographically random bytes as unpadded
// base64url, the alphabet RFC 7636 requires of a code verifier.
func randomURLSafe(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
