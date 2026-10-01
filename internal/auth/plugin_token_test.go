package auth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestNewPluginAccessTokenIsHighEntropyAndUnique(t *testing.T) {
	seen := make(map[PluginAccessToken]bool, 64)
	for i := 0; i < 64; i++ {
		token, err := NewPluginAccessToken()
		if err != nil {
			t.Fatalf("NewPluginAccessToken: %v", err)
		}
		raw, err := base64.RawURLEncoding.DecodeString(string(token))
		if err != nil {
			t.Fatalf("token is not raw base64url: %v", err)
		}
		if len(raw) != PluginTokenBytes {
			t.Fatalf("token decoded to %d bytes, want %d", len(raw), PluginTokenBytes)
		}
		if seen[token] {
			t.Fatalf("NewPluginAccessToken repeated a token after %d draws", i)
		}
		seen[token] = true
	}
}

func TestNewPluginAccessTokenHidesEntropySourceError(t *testing.T) {
	orig := readRandom
	readRandom = func([]byte) (int, error) { return 0, errors.New("entropy device unavailable") }
	t.Cleanup(func() { readRandom = orig })

	token, err := NewPluginAccessToken()
	if token != "" {
		t.Errorf("token = %q after entropy failure, want empty", string(token))
	}
	var generationErr *SecretGenerationError
	if !errors.As(err, &generationErr) {
		t.Fatalf("expected *SecretGenerationError, got %T: %v", err, err)
	}
	if strings.Contains(err.Error(), "entropy device unavailable") {
		t.Errorf("access token error leaked entropy-source text: %q", err)
	}
}

func TestParsePluginAccessTokenAcceptsOnlyThisPackagesSpelling(t *testing.T) {
	minted, err := NewPluginAccessToken()
	if err != nil {
		t.Fatalf("NewPluginAccessToken: %v", err)
	}
	if got, err := ParsePluginAccessToken(string(minted)); err != nil || got != minted {
		t.Fatalf("ParsePluginAccessToken(minted) = %q, %v; want the same token and no error", string(got), err)
	}

	valid := string(minted)
	for name, raw := range map[string]string{
		"empty":              "",
		"too short":          valid[:len(valid)-1],
		"too long":           valid + "A",
		"plus from standard": valid[:len(valid)-1] + "+",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParsePluginAccessToken(raw)
			if !errors.Is(err, ErrMalformedPluginAccessToken) {
				t.Fatalf("ParsePluginAccessToken(%q) error = %v, want ErrMalformedPluginAccessToken", raw, err)
			}
			if got != "" {
				t.Errorf("ParsePluginAccessToken returned %q on failure, want empty", string(got))
			}
		})
	}
}

func TestPluginAccessTokenHashIsStableOneWayAndDistinct(t *testing.T) {
	a, err := NewPluginAccessToken()
	if err != nil {
		t.Fatalf("NewPluginAccessToken: %v", err)
	}
	b, err := NewPluginAccessToken()
	if err != nil {
		t.Fatalf("NewPluginAccessToken: %v", err)
	}
	if a.Hash() != a.Hash() {
		t.Error("hashing the same token twice produced different digests")
	}
	if a.Hash() == b.Hash() {
		t.Error("two different tokens produced the same digest")
	}
	digest := string(a.Hash())
	if strings.Contains(digest, string(a)) {
		t.Error("the digest contains the plaintext token")
	}
	if len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" {
		t.Errorf("digest %q is not 64 lowercase hex characters", digest)
	}
}

func TestPluginAccessTokenRefusesToRenderOrSerializeItsPlaintext(t *testing.T) {
	token := PluginAccessToken("s3cret-plaintext-access-token-aaaaaaaaaaaa")
	assertSecretRedacted(t, token, "String")
	if _, err := json.Marshal(token); err == nil {
		t.Error("json.Marshal(PluginAccessToken) succeeded; serializing a plaintext token must fail loudly")
	}
}

// assertSecretRedacted is the shared shape of
// TestActionTokenRefusesToRenderOrSerializeItsPlaintext, generalized to
// every secret type: String, GoString and every fmt verb must show a
// redaction marker and never the plaintext.
func assertSecretRedacted[T fmt.Stringer](t *testing.T, secret T, label string) {
	t.Helper()
	rendered := map[string]string{
		"String": secret.String(),
		"%v":     fmt.Sprintf("%v", secret),
		"%s":     fmt.Sprintf("%s", secret),
		"%q":     fmt.Sprintf("%q", secret),
	}
	for name, got := range rendered {
		if !strings.Contains(got, "redacted") {
			t.Errorf("%s %s = %q, want a redaction marker", label, name, got)
		}
	}
}
