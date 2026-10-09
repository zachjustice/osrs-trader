package auth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestNewPluginRefreshTokenIsHighEntropyUniqueAndRedacted(t *testing.T) {
	seen := make(map[PluginRefreshToken]bool, 64)
	for i := 0; i < 64; i++ {
		token, err := NewPluginRefreshToken()
		if err != nil {
			t.Fatalf("NewPluginRefreshToken: %v", err)
		}
		raw, err := base64.RawURLEncoding.DecodeString(string(token))
		if err != nil || len(raw) != PluginTokenBytes {
			t.Fatalf("refresh token = %d bytes (%v), want %d bytes of raw base64url", len(raw), err, PluginTokenBytes)
		}
		if seen[token] {
			t.Fatalf("NewPluginRefreshToken repeated after %d draws", i)
		}
		seen[token] = true
		for _, rendered := range []string{fmt.Sprint(token), fmt.Sprintf("%#v", token), fmt.Sprintf("%v", token)} {
			if strings.Contains(rendered, string(token)) {
				t.Fatalf("formatting rendered the plaintext refresh token: %q", rendered)
			}
		}
		if _, err := json.Marshal(struct{ T PluginRefreshToken }{token}); !errors.Is(err, ErrSecretNotSerializable) {
			t.Fatalf("json.Marshal(refresh token) error = %v, want ErrSecretNotSerializable", err)
		}
	}
}

func TestNewPluginRefreshTokenHidesEntropySourceError(t *testing.T) {
	orig := readRandom
	readRandom = func([]byte) (int, error) { return 0, errors.New("entropy device unavailable") }
	t.Cleanup(func() { readRandom = orig })

	token, err := NewPluginRefreshToken()
	var generationErr *SecretGenerationError
	if token != "" || !errors.As(err, &generationErr) || strings.Contains(err.Error(), "entropy") {
		t.Fatalf("NewPluginRefreshToken = %q, %v; want empty and a sanitized SecretGenerationError", string(token), err)
	}
}

func TestParsePluginRefreshTokenAndRequestIDAcceptOnlyTheMintedSpelling(t *testing.T) {
	token, err := NewPluginRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ParsePluginRefreshToken(string(token)); err != nil || got != token {
		t.Fatalf("ParsePluginRefreshToken(minted) = %v, %v", got, err)
	}
	// A request ID is minted by the Plugin, so the server sees only its
	// spelling: exactly 256 bits of raw base64url.
	id := base64.RawURLEncoding.EncodeToString(make([]byte, RefreshRequestIDBytes))
	if got, err := ParseRefreshRequestID(id); err != nil || string(got) != id {
		t.Fatalf("ParseRefreshRequestID(256-bit) = %v, %v", got, err)
	}
	for name, raw := range map[string]string{
		"empty":            "",
		"too short":        id[:len(id)-1],
		"too long":         id + "A",
		"standard base64":  id[:len(id)-1] + "+",
		"padded":           base64.URLEncoding.EncodeToString(make([]byte, RefreshRequestIDBytes)),
		"embedded newline": id[:20] + "\n" + id[21:],
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := ParseRefreshRequestID(raw); !errors.Is(err, ErrMalformedRefreshRequestID) || got != "" {
				t.Errorf("ParseRefreshRequestID(%q) = %v, %v; want ErrMalformedRefreshRequestID", raw, got, err)
			}
			if got, err := ParsePluginRefreshToken(raw); !errors.Is(err, ErrMalformedPluginRefreshToken) || got != "" {
				t.Errorf("ParsePluginRefreshToken(%q) = %v, %v; want ErrMalformedPluginRefreshToken", raw, got, err)
			}
		})
	}
}

func TestRefreshDigestsAreOneWayAndDistinctFromAccessDigests(t *testing.T) {
	token, err := NewPluginRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	hash := token.Hash()
	if len(hash) != 64 || strings.Contains(string(hash), string(token)) || hash != token.Hash() {
		t.Fatalf("refresh hash = %q, want a stable 64-character digest without the plaintext", hash)
	}
	// The same bytes presented as an access token must not look up a refresh
	// row: the two credential kinds have separate digest domains.
	if string(PluginAccessToken(token).Hash()) == string(hash) {
		t.Fatal("refresh and access digests of identical bytes are equal")
	}
	id, err := ParseRefreshRequestID(string(token))
	if err != nil {
		t.Fatal(err)
	}
	if id.Hash() == string(hash) || id.Hash() == string(PluginAccessToken(token).Hash()) {
		t.Fatal("request ID digest shares a domain with a credential digest")
	}
	if strings.Contains(fmt.Sprintf("%v %#v", id, id), string(token)) {
		t.Fatal("formatting rendered a plaintext request ID")
	}
}
