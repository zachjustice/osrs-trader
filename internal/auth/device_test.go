package auth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// -- device code --------------------------------------------------------------

func TestNewDeviceCodeIsHighEntropyAndUnique(t *testing.T) {
	seen := make(map[DeviceCode]bool, 64)
	for i := 0; i < 64; i++ {
		code, err := NewDeviceCode()
		if err != nil {
			t.Fatalf("NewDeviceCode: %v", err)
		}
		raw, err := base64.RawURLEncoding.DecodeString(string(code))
		if err != nil {
			t.Fatalf("code %q is not raw base64url: %v", string(code), err)
		}
		if len(raw) != DeviceCodeBytes {
			t.Fatalf("code decoded to %d bytes, want %d", len(raw), DeviceCodeBytes)
		}
		if seen[code] {
			t.Fatalf("NewDeviceCode repeated a code after %d draws", i)
		}
		seen[code] = true
	}
}

func TestNewDeviceCodeHidesEntropySourceError(t *testing.T) {
	orig := readRandom
	readRandom = func([]byte) (int, error) { return 0, errors.New("entropy device unavailable") }
	t.Cleanup(func() { readRandom = orig })

	code, err := NewDeviceCode()
	if code != "" {
		t.Errorf("code = %q after entropy failure, want empty", string(code))
	}
	var generationErr *SecretGenerationError
	if !errors.As(err, &generationErr) {
		t.Fatalf("expected *SecretGenerationError, got %T: %v", err, err)
	}
	if strings.Contains(err.Error(), "entropy device unavailable") {
		t.Errorf("device code error leaked entropy-source text: %q", err)
	}
}

func TestParseDeviceCodeAcceptsOnlyThisPackagesSpelling(t *testing.T) {
	minted, err := NewDeviceCode()
	if err != nil {
		t.Fatalf("NewDeviceCode: %v", err)
	}
	if got, err := ParseDeviceCode(string(minted)); err != nil || got != minted {
		t.Fatalf("ParseDeviceCode(minted) = %q, %v; want the same code and no error", string(got), err)
	}

	valid := string(minted)
	for name, raw := range map[string]string{
		"empty":              "",
		"too short":          valid[:len(valid)-1],
		"too long":           valid + "A",
		"plus from standard": valid[:len(valid)-1] + "+",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseDeviceCode(raw)
			if !errors.Is(err, ErrMalformedDeviceCode) {
				t.Fatalf("ParseDeviceCode(%q) error = %v, want ErrMalformedDeviceCode", raw, err)
			}
			if got != "" {
				t.Errorf("ParseDeviceCode returned %q on failure, want empty", string(got))
			}
		})
	}
}

func TestDeviceCodeHashIsStableOneWayAndDistinct(t *testing.T) {
	a, err := NewDeviceCode()
	if err != nil {
		t.Fatalf("NewDeviceCode: %v", err)
	}
	b, err := NewDeviceCode()
	if err != nil {
		t.Fatalf("NewDeviceCode: %v", err)
	}
	if a.Hash() != a.Hash() {
		t.Error("hashing the same code twice produced different digests")
	}
	if a.Hash() == b.Hash() {
		t.Error("two different codes produced the same digest")
	}
	digest := string(a.Hash())
	if strings.Contains(digest, string(a)) {
		t.Error("the digest contains the plaintext code")
	}
	if len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" {
		t.Errorf("digest %q is not 64 lowercase hex characters", digest)
	}
}

func TestDeviceCodeRefusesToRenderOrSerializeItsPlaintext(t *testing.T) {
	code := DeviceCode("s3cret-plaintext-device-code-aaaaaaaaaaaaaa")
	assertSecretRedacted(t, code, "String")
	if _, err := json.Marshal(code); err == nil {
		t.Error("json.Marshal(DeviceCode) succeeded; serializing a plaintext code must fail loudly")
	}
}

// -- plugin refresh token -----------------------------------------------------

func TestNewPluginRefreshTokenIsHighEntropyAndUnique(t *testing.T) {
	seen := make(map[PluginRefreshToken]bool, 64)
	for i := 0; i < 64; i++ {
		token, err := NewPluginRefreshToken()
		if err != nil {
			t.Fatalf("NewPluginRefreshToken: %v", err)
		}
		if seen[token] {
			t.Fatalf("NewPluginRefreshToken repeated a token after %d draws", i)
		}
		seen[token] = true
	}
}

func TestParsePluginRefreshTokenAcceptsOnlyThisPackagesSpelling(t *testing.T) {
	minted, err := NewPluginRefreshToken()
	if err != nil {
		t.Fatalf("NewPluginRefreshToken: %v", err)
	}
	if got, err := ParsePluginRefreshToken(string(minted)); err != nil || got != minted {
		t.Fatalf("ParsePluginRefreshToken(minted) = %q, %v; want the same token and no error", string(got), err)
	}
	if _, err := ParsePluginRefreshToken("too-short"); !errors.Is(err, ErrMalformedPluginRefreshToken) {
		t.Errorf("ParsePluginRefreshToken(short) error = %v, want ErrMalformedPluginRefreshToken", err)
	}
}

func TestPluginRefreshTokenHashIsStableOneWayAndDistinctFromAccessToken(t *testing.T) {
	refresh, err := NewPluginRefreshToken()
	if err != nil {
		t.Fatalf("NewPluginRefreshToken: %v", err)
	}
	access, err := NewPluginAccessToken()
	if err != nil {
		t.Fatalf("NewPluginAccessToken: %v", err)
	}
	if refresh.Hash() != refresh.Hash() {
		t.Error("hashing the same refresh token twice produced different digests")
	}
	if string(refresh.Hash()) == string(access.Hash()) {
		t.Error("an independently drawn refresh and access token collided -- entropy source is broken")
	}
}

// -- plugin access token ------------------------------------------------------

func TestNewPluginAccessTokenIsHighEntropyAndUnique(t *testing.T) {
	seen := make(map[PluginAccessToken]bool, 64)
	for i := 0; i < 64; i++ {
		token, err := NewPluginAccessToken()
		if err != nil {
			t.Fatalf("NewPluginAccessToken: %v", err)
		}
		if seen[token] {
			t.Fatalf("NewPluginAccessToken repeated a token after %d draws", i)
		}
		seen[token] = true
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
	if _, err := ParsePluginAccessToken(""); !errors.Is(err, ErrMalformedPluginAccessToken) {
		t.Errorf("ParsePluginAccessToken(empty) error = %v, want ErrMalformedPluginAccessToken", err)
	}
}

// -- user code -----------------------------------------------------------------

func TestNewUserCodeIsShapedAndDrawsFromTheRestrictedAlphabet(t *testing.T) {
	seen := make(map[UserCode]bool, 64)
	for i := 0; i < 64; i++ {
		code, err := NewUserCode()
		if err != nil {
			t.Fatalf("NewUserCode: %v", err)
		}
		s := string(code)
		if len(s) != 9 || s[4] != '-' {
			t.Fatalf("user code %q is not shaped XXXX-XXXX", s)
		}
		for _, c := range strings.ReplaceAll(s, "-", "") {
			if !strings.ContainsRune(userCodeAlphabet, c) {
				t.Fatalf("user code %q contains %q outside the restricted alphabet %q", s, c, userCodeAlphabet)
			}
		}
		if seen[code] {
			t.Fatalf("NewUserCode repeated a code after %d draws", i)
		}
		seen[code] = true
	}
}

func TestNewUserCodeHidesEntropySourceError(t *testing.T) {
	orig := readRandom
	readRandom = func([]byte) (int, error) { return 0, errors.New("entropy device unavailable") }
	t.Cleanup(func() { readRandom = orig })

	code, err := NewUserCode()
	if code != "" {
		t.Errorf("code = %q after entropy failure, want empty", string(code))
	}
	var generationErr *SecretGenerationError
	if !errors.As(err, &generationErr) {
		t.Fatalf("expected *SecretGenerationError, got %T: %v", err, err)
	}
}

// TestParseUserCodeCanonicalizesEveryEquivalentSpelling pins the property
// Hash's callers depend on: however a person typed the code, the same
// canonical value -- and therefore the same digest -- is what gets looked
// up.
func TestParseUserCodeCanonicalizesEveryEquivalentSpelling(t *testing.T) {
	minted, err := NewUserCode()
	if err != nil {
		t.Fatalf("NewUserCode: %v", err)
	}
	compact := strings.ReplaceAll(string(minted), "-", "")
	for name, raw := range map[string]string{
		"canonical":       string(minted),
		"lowercase":       strings.ToLower(string(minted)),
		"no dash":         compact,
		"lowercase space": strings.ToLower(compact[:4] + " " + compact[4:]),
		"padded":          "  " + string(minted) + "  ",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseUserCode(raw)
			if err != nil {
				t.Fatalf("ParseUserCode(%q): %v", raw, err)
			}
			if got != minted {
				t.Errorf("ParseUserCode(%q) = %q, want %q", raw, string(got), string(minted))
			}
		})
	}
}

func TestParseUserCodeRejectsWrongShapeOrAlphabet(t *testing.T) {
	for name, raw := range map[string]string{
		"empty":              "",
		"too short":          "BCDF-GHJ",
		"too long":           "BCDFGHJK-LMNP",
		"outside alphabet":   "AAAA-AAAA", // A and the vowels are excluded
		"contains ambiguous": "0000-0000",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseUserCode(raw); !errors.Is(err, ErrMalformedUserCode) {
				t.Errorf("ParseUserCode(%q) error = %v, want ErrMalformedUserCode", raw, err)
			}
		})
	}
}

func TestUserCodeHashIsKeyedStableAndDistinctFromAnUnkeyedDigest(t *testing.T) {
	code, err := NewUserCode()
	if err != nil {
		t.Fatalf("NewUserCode: %v", err)
	}
	keyA := []byte("server-key-a-32-bytes-long-aaaaa")
	keyB := []byte("server-key-b-32-bytes-long-bbbbb")

	if code.Hash(keyA) != code.Hash(keyA) {
		t.Error("hashing the same code under the same key twice produced different digests")
	}
	if code.Hash(keyA) == code.Hash(keyB) {
		t.Error("two different keys produced the same digest -- the hash is not actually keyed")
	}
	if string(code.Hash(keyA)) == hashHighEntropySecret(string(code)) {
		t.Error("the keyed digest matches the plain SHA-256 digest -- the key has no effect")
	}
	digest := string(code.Hash(keyA))
	if strings.Contains(digest, string(code)) {
		t.Error("the digest contains the plaintext code")
	}
}

func TestUserCodeRefusesToRenderOrSerializeItsPlaintext(t *testing.T) {
	code := UserCode("WDJB-MJHT")
	assertSecretRedacted(t, code, "String")
	if _, err := json.Marshal(code); err == nil {
		t.Error("json.Marshal(UserCode) succeeded; serializing a plaintext code must fail loudly")
	}
}

// assertSecretRedacted is the shared shape of
// TestActionTokenRefusesToRenderOrSerializeItsPlaintext, generalized to
// every secret type this file declares: String, GoString and every fmt verb
// must show a redaction marker and never the plaintext, whether the value is
// bare or nested inside a struct.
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

// -- a deterministic token source --------------------------------------------

// fixedEntropy is a readRandom replacement that fills every buffer from one
// continuous counting keystream, so a sequence of credential mints is exactly
// reproducible while no two credentials in it share bytes.
func fixedEntropy(start byte) func([]byte) (int, error) {
	next := start
	return func(b []byte) (int, error) {
		for i := range b {
			b[i] = next
			next++
		}
		return len(b), nil
	}
}

// TestDeviceCredentialsAndDigestsAreReproducibleFromAFixedEntropySource is
// the deterministic token source issue #88's integration evidence needs: an
// end-to-end protocol drive can only assert on exact stored digests if the
// mint is reproducible, and the digests below were derived OUTSIDE this
// package (base64url of the keystream bytes, then sha256 / hmac-sha256 of
// that spelling) rather than by recording what the code produced. They are
// frozen contracts in the e2e-fixture sense: a change that moves one is a
// change to what a stolen journal.db reveals, and regenerating them silently
// would hide exactly that.
func TestDeviceCredentialsAndDigestsAreReproducibleFromAFixedEntropySource(t *testing.T) {
	orig := readRandom
	readRandom = fixedEntropy(0)
	t.Cleanup(func() { readRandom = orig })

	userCodeKey := []byte("device-grant-user-code-hmac-key")

	deviceCode, err := NewDeviceCode()
	if err != nil {
		t.Fatalf("NewDeviceCode: %v", err)
	}
	userCode, err := NewUserCode()
	if err != nil {
		t.Fatalf("NewUserCode: %v", err)
	}
	refresh, err := NewPluginRefreshToken()
	if err != nil {
		t.Fatalf("NewPluginRefreshToken: %v", err)
	}
	access, err := NewPluginAccessToken()
	if err != nil {
		t.Fatalf("NewPluginAccessToken: %v", err)
	}

	for _, c := range []struct {
		label     string
		plaintext string
		digest    string
		want      string
		wantHash  string
	}{
		{"device code", string(deviceCode), string(deviceCode.Hash()),
			"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8",
			"ea866a757e4c38babfa8127cbe9a409d3e1f93a00ff1488ff735fcf917afffd0"},
		{"user code", string(userCode), string(userCode.Hash(userCodeKey)),
			"QRST-VWXZ",
			"32712fca80f3dcec9aa84844f8506ce167e4dd0a5ca96056d667c9913501d800"},
		{"refresh token", string(refresh), string(refresh.Hash()),
			"KCkqKywtLi8wMTIzNDU2Nzg5Ojs8PT4_QEFCQ0RFRkc",
			"a3a676898243866dae0c7a64a1cdfdf9b7c5d8dbd8323499b3896748da83478d"},
		{"access token", string(access), string(access.Hash()),
			"SElKS0xNTk9QUVJTVFVWV1hZWltcXV5fYGFiY2RlZmc",
			"8fc5e55f36ecd2f7d4e33aace09a58f00ebc24069963a2897a4e28a8e21ca99a"},
	} {
		if c.plaintext != c.want {
			t.Errorf("%s = %q, want %q", c.label, c.plaintext, c.want)
		}
		if c.digest != c.wantHash {
			t.Errorf("%s digest = %q, want %q", c.label, c.digest, c.wantHash)
		}
	}
}
