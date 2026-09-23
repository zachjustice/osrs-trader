package auth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestNewActionTokenIsHighEntropyAndUnique(t *testing.T) {
	seen := make(map[ActionToken]bool, 64)
	for i := 0; i < 64; i++ {
		token, err := NewActionToken()
		if err != nil {
			t.Fatalf("NewActionToken: %v", err)
		}
		raw, err := base64.RawURLEncoding.DecodeString(string(token))
		if err != nil {
			t.Fatalf("token %q is not raw base64url: %v", string(token), err)
		}
		if len(raw) != ActionTokenBytes {
			t.Fatalf("token decoded to %d bytes, want %d", len(raw), ActionTokenBytes)
		}
		if seen[token] {
			t.Fatalf("NewActionToken repeated a token after %d draws", i)
		}
		seen[token] = true
	}
}

func TestNewActionTokenHidesEntropySourceError(t *testing.T) {
	orig := readRandom
	readRandom = func([]byte) (int, error) { return 0, errors.New("entropy device unavailable") }
	t.Cleanup(func() { readRandom = orig })

	token, err := NewActionToken()
	if token != "" {
		t.Errorf("token = %q after entropy failure, want empty", string(token))
	}
	var generationErr *ActionTokenGenerationError
	if !errors.As(err, &generationErr) {
		t.Fatalf("expected *ActionTokenGenerationError, got %T: %v", err, err)
	}
	if strings.Contains(err.Error(), "entropy device unavailable") {
		t.Errorf("action token error leaked entropy-source text: %q", err)
	}
}

func TestParseActionTokenAcceptsOnlyThisPackagesSpelling(t *testing.T) {
	minted, err := NewActionToken()
	if err != nil {
		t.Fatalf("NewActionToken: %v", err)
	}
	if got, err := ParseActionToken(string(minted)); err != nil || got != minted {
		t.Fatalf("ParseActionToken(minted) = %q, %v; want the same token and no error", string(got), err)
	}

	valid := string(minted)
	for name, raw := range map[string]string{
		"empty":               "",
		"too short":           valid[:len(valid)-1],
		"too long":            valid + "A",
		"standard base64 pad": valid[:len(valid)-1] + "=",
		"plus from standard":  valid[:len(valid)-1] + "+",
		"slash from standard": valid[:len(valid)-1] + "/",
		"leading space":       " " + valid[1:],
		"trailing newline":    valid[1:] + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseActionToken(raw)
			if !errors.Is(err, ErrMalformedActionToken) {
				t.Fatalf("ParseActionToken(%q) error = %v, want ErrMalformedActionToken", raw, err)
			}
			if got != "" {
				t.Errorf("ParseActionToken returned %q on failure, want empty", string(got))
			}
			if raw != "" && strings.Contains(err.Error(), raw) {
				t.Errorf("error text %q echoed the rejected token", err)
			}
		})
	}
}

func TestActionTokenHashIsStableOneWayAndDistinct(t *testing.T) {
	a, err := NewActionToken()
	if err != nil {
		t.Fatalf("NewActionToken: %v", err)
	}
	b, err := NewActionToken()
	if err != nil {
		t.Fatalf("NewActionToken: %v", err)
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
	if len(digest) != 64 {
		t.Errorf("digest length = %d, want 64 hex characters", len(digest))
	}
	if strings.Trim(digest, "0123456789abcdef") != "" {
		t.Errorf("digest %q is not lowercase hex", digest)
	}
}

// TestActionTokenRefusesToRenderOrSerializeItsPlaintext is the last line of
// defence behind "no plaintext action token in logs, errors, or metadata":
// the ordinary ways a value reaches a log line or a JSON body must not be
// able to carry one by accident.
func TestActionTokenRefusesToRenderOrSerializeItsPlaintext(t *testing.T) {
	token := ActionToken("s3cret-plaintext-token-value-aaaaaaaaaaaaa")

	for name, rendered := range map[string]string{
		"String":  token.String(),
		"%v":      fmt.Sprintf("%v", token),
		"%s":      fmt.Sprintf("%s", token),
		"%q":      fmt.Sprintf("%q", token),
		"%#v":     fmt.Sprintf("%#v", token),
		"in cpst": fmt.Sprintf("%v", struct{ Token ActionToken }{token}),
	} {
		t.Run(name, func(t *testing.T) {
			if strings.Contains(rendered, string(token)) {
				t.Errorf("%s rendered the plaintext token: %q", name, rendered)
			}
			if !strings.Contains(rendered, "redacted") {
				t.Errorf("%s = %q, want a redaction marker", name, rendered)
			}
		})
	}

	if _, err := json.Marshal(token); err == nil {
		t.Error("json.Marshal(ActionToken) succeeded; serializing a plaintext token must fail loudly")
	}
	if _, err := json.Marshal(struct {
		Token ActionToken `json:"token"`
	}{token}); err == nil {
		t.Error("json.Marshal of a struct carrying an ActionToken succeeded; it must fail loudly")
	}
}

func TestActionPurposePolicy(t *testing.T) {
	cases := []struct {
		purpose        ActionPurpose
		valid          bool
		issuable       bool
		requiresTarget bool
		lifetime       time.Duration
	}{
		{ActionVerifyEmail, true, true, true, 24 * time.Hour},
		{ActionResetPassword, true, true, false, 30 * time.Minute},
		{ActionChangeEmail, true, true, true, 30 * time.Minute},
		{ActionReactivate, true, false, false, 0},
		{ActionPurpose("delete_account"), false, false, false, 0},
		{ActionPurpose(""), false, false, false, 0},
	}
	for _, tc := range cases {
		t.Run(string(tc.purpose), func(t *testing.T) {
			if got := tc.purpose.Valid(); got != tc.valid {
				t.Errorf("Valid() = %v, want %v", got, tc.valid)
			}
			if got := tc.purpose.Issuable(); got != tc.issuable {
				t.Errorf("Issuable() = %v, want %v", got, tc.issuable)
			}
			if got := tc.purpose.RequiresTarget(); got != tc.requiresTarget {
				t.Errorf("RequiresTarget() = %v, want %v", got, tc.requiresTarget)
			}
			if got := tc.purpose.Lifetime(); got != tc.lifetime {
				t.Errorf("Lifetime() = %v, want %v", got, tc.lifetime)
			}
		})
	}
}

// TestActionPurposesCoverTheSchemaConstraint keeps the Go vocabulary and the
// database CHECK from drifting apart: internal/journal's account_actions
// purpose constraint is written from this list.
func TestActionPurposesCoverTheSchemaConstraint(t *testing.T) {
	want := []ActionPurpose{ActionVerifyEmail, ActionResetPassword, ActionChangeEmail, ActionReactivate}
	got := ActionPurposes()
	if len(got) != len(want) {
		t.Fatalf("ActionPurposes() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ActionPurposes() = %v, want %v", got, want)
		}
	}
	got[0] = ActionPurpose("tampered")
	if ActionPurposes()[0] != ActionVerifyEmail {
		t.Error("ActionPurposes() handed out its backing array; a caller mutated the vocabulary")
	}
}
