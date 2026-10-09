package main

import (
	"crypto/sha256"
	"encoding/base64"
	"net/url"
	"strings"
	"testing"
)

// TestPluginRequestIsAVerifiableS256Pair pins the one relationship a QA
// operator cannot check by eye: the printed code_verifier really is the
// preimage of the challenge in the printed URL, so the request stays
// exchangeable once issue #6's token endpoint lands.
func TestPluginRequestIsAVerifiableS256Pair(t *testing.T) {
	req, err := newPluginRequest()
	if err != nil {
		t.Fatalf("newPluginRequest: %v", err)
	}

	sum := sha256.Sum256([]byte(req.Verifier))
	if want := base64.RawURLEncoding.EncodeToString(sum[:]); req.Challenge != want {
		t.Errorf("challenge = %q, want base64url(SHA-256(verifier)) = %q", req.Challenge, want)
	}
	// RFC 7636 sizes the verifier at 43-128 characters of unreserved
	// alphabet; 32 random bytes base64url-encoded is exactly the minimum.
	if len(req.Verifier) != 43 {
		t.Errorf("verifier is %d characters, want the 43 of 32 base64url-encoded bytes", len(req.Verifier))
	}
	if strings.ContainsAny(req.Verifier+req.Challenge, "+/=") {
		t.Errorf("verifier/challenge use standard base64 rather than unpadded base64url: %q %q",
			req.Verifier, req.Challenge)
	}

	second, err := newPluginRequest()
	if err != nil {
		t.Fatalf("newPluginRequest: %v", err)
	}
	if second.Verifier == req.Verifier || second.State == req.State {
		t.Error("two requests reused a verifier or state; each launch must be its own authorization")
	}
}

// TestPluginEntryURLIsTheLoopbackPKCEEntryPoint pins the shape the compiled
// server's own validation demands (internal/tradelog/web/authorize_api.go):
// the fixed client, a numeric loopback redirect at the fixed /callback path,
// and S256. The compiled server answering it is proven by the session test.
func TestPluginEntryURLIsTheLoopbackPKCEEntryPoint(t *testing.T) {
	req, err := newPluginRequest()
	if err != nil {
		t.Fatalf("newPluginRequest: %v", err)
	}

	entry, err := url.Parse(req.EntryURL("https://127.0.0.1:8443"))
	if err != nil {
		t.Fatalf("parse the entry URL: %v", err)
	}
	if entry.Scheme != "https" || entry.Host != "127.0.0.1:8443" || entry.Path != "/api/auth/authorize" {
		t.Fatalf("entry URL points at %q, want the deployment's own authorize route", entry)
	}

	query := entry.Query()
	for key, want := range map[string]string{
		"response_type":         "code",
		"client_id":             "flip-runelite-persistent",
		"code_challenge_method": "S256",
		"code_challenge":        req.Challenge,
		"state":                 req.State,
		"device_name":           req.DeviceName,
	} {
		if got := query.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if query.Get("code_verifier") != "" {
		t.Error("the entry URL carries the verifier; only the challenge may leave the client")
	}

	redirect, err := url.Parse(query.Get("redirect_uri"))
	if err != nil {
		t.Fatalf("parse redirect_uri: %v", err)
	}
	if redirect.Scheme != "http" || redirect.Hostname() != "127.0.0.1" ||
		redirect.Port() == "" || redirect.Port() == "0" || redirect.Path != "/callback" {
		t.Errorf("redirect_uri = %q, want a numeric loopback callback on a nonzero port", redirect)
	}
}
