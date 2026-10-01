package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
)

// This file is the Plugin access credential behind
// plans/userlogin/contracts/schema.md step 05, plus the secret-handling
// helpers it shares with authorization_code.go. Like action.go's
// ActionToken, every type here is database-independent -- internal/journal
// stores only what Hash returns, never the value itself, and every type
// refuses to render or serialize its plaintext by the same three methods
// (String, GoString, MarshalText) so the ordinary accidents that leak a
// secret into a log line or a response body cannot happen quietly.
//
// Every secret is 256 bits from the operating system's cryptographic source
// -- the same budget ActionToken uses, for the same reason (see
// ActionTokenBytes' doc comment): the attack that matters is an offline
// preimage search against a stolen journal.db, not an online guess, so a
// plain, unsalted SHA-256 digest is both correct and the only thing lookup
// by digest can use.

// hashHighEntropySecret is the shared one-way digest for every 256-bit
// bearer secret: SHA-256, lowercase hex, no salt or work factor. See
// ActionToken.Hash's doc comment for why that is the right choice for
// uniformly random input and the wrong one for a password.
func hashHighEntropySecret(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// isRawBase64URLOfLength reports whether raw is exactly length characters of
// unpadded base64url, checked byte by byte rather than by attempting a
// decode -- encoding/base64 silently skips embedded newlines while decoding,
// so a decode-only check would accept a submitted value that is not the
// exact spelling this package mints. See ParseActionToken's doc comment for
// the same reasoning.
func isRawBase64URLOfLength(raw string, length int) bool {
	if len(raw) != length {
		return false
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	_, err := base64.RawURLEncoding.DecodeString(raw)
	return err == nil
}

// secretRedaction is what String/GoString show for every secret type
// instead of the plaintext, named after the concrete type so a redacted log
// line still says which kind of secret it withheld.
func secretRedaction(typeName string) string {
	return fmt.Sprintf("auth.%s(redacted)", typeName)
}

// ErrSecretNotSerializable is the shared MarshalText refusal for every
// secret type -- AuthorizationCode and PluginAccessToken both fail an
// encoding/json (or any other encoding.TextMarshaler-aware) encode rather
// than silently redacting and leaving a caller believing it serialized
// something useful.
var ErrSecretNotSerializable = errors.New("auth: a plaintext credential must not be serialized")

// SecretGenerationError reports that the system could not obtain random
// bytes for a new credential of the named Kind. Like PasswordSaltError it
// intentionally exposes nothing from the entropy source.
type SecretGenerationError struct{ Kind string }

func (e *SecretGenerationError) Error() string {
	return fmt.Sprintf("auth: cannot generate %s", e.Kind)
}

// PluginTokenBytes is the entropy behind one Plugin access token: 256 bits,
// matching ActionTokenBytes for the same reason.
const PluginTokenBytes = 32

// pluginTokenLength is how many characters PluginTokenBytes becomes under
// raw (unpadded) base64url.
const pluginTokenLength = 43

// PluginAccessToken is the PLAINTEXT bearer credential a Plugin presents on
// every ordinary API request. Only its digest (Hash) reaches journal.db, in
// plugin_access_tokens.token_hash.
type PluginAccessToken string

func (PluginAccessToken) String() string               { return secretRedaction("PluginAccessToken") }
func (PluginAccessToken) GoString() string             { return secretRedaction("PluginAccessToken") }
func (PluginAccessToken) MarshalText() ([]byte, error) { return nil, ErrSecretNotSerializable }

// NewPluginAccessToken mints one access token from the operating system's
// cryptographic random source.
func NewPluginAccessToken() (PluginAccessToken, error) {
	raw := make([]byte, PluginTokenBytes)
	if _, err := readRandom(raw); err != nil {
		return "", &SecretGenerationError{Kind: "plugin access token"}
	}
	return PluginAccessToken(base64.RawURLEncoding.EncodeToString(raw)), nil
}

// ParsePluginAccessToken validates an access token somebody PRESENTED and
// returns it in the one spelling this package mints.
func ParsePluginAccessToken(raw string) (PluginAccessToken, error) {
	if !isRawBase64URLOfLength(raw, pluginTokenLength) {
		return "", ErrMalformedPluginAccessToken
	}
	return PluginAccessToken(raw), nil
}

// Hash is the one-way digest journal.db stores and looks up access tokens
// by.
func (t PluginAccessToken) Hash() PluginTokenHash {
	return PluginTokenHash(hashHighEntropySecret(string(t)))
}

// ErrMalformedPluginAccessToken is ParsePluginAccessToken's single refusal.
var ErrMalformedPluginAccessToken = errors.New("auth: malformed plugin access token")

// PluginTokenHash is the stored, non-redeemable form of a Plugin access
// token: lowercase hex of its SHA-256 digest.
type PluginTokenHash string
