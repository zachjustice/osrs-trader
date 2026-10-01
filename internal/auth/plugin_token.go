package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// This file is the credential vocabulary behind
// plans/userlogin/contracts/schema.md step 05: the device-authorization
// grant a Plugin polls with, and the Plugin session it exchanges an approved
// grant for. Like action.go's ActionToken, every type here is
// database-independent -- internal/journal stores only what Hash returns,
// never the value itself, and every type refuses to render or serialize its
// plaintext by the same three methods (String, GoString, MarshalText) so the
// ordinary accidents that leak a secret into a log line or a response body
// cannot happen quietly.
//
// Three kinds of secret live here, and they are deliberately not the same
// shape:
//
//   - DeviceCode, PluginRefreshToken and PluginAccessToken are all 256 bits
//     from the operating system's cryptographic source -- the same budget
//     ActionToken uses, for the same reason (see ActionTokenBytes' doc
//     comment): the attack that matters is an offline preimage search
//     against a stolen journal.db, not an online guess, so a plain,
//     unsalted SHA-256 digest is both correct and the only thing lookup by
//     digest can use.
//   - UserCode is the one secret in this file a human types, so it is
//     deliberately short (RFC 8628's example shape, "WDJB-MJHT") and
//     therefore deliberately low-entropy. Hash reflects that: it is keyed
//     (HMAC-SHA256), not plain, so a stolen journal.db is missing the key an
//     offline reader would need to even begin enumerating the ~35-bit space
//     a plain hash would expose outright.

// hashHighEntropySecret is the shared one-way digest for every 256-bit
// bearer secret below: SHA-256, lowercase hex, no salt or work factor. See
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
// the same reasoning, restated here because it applies to three types.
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

// secretRedaction is what String/GoString show for every type in this file
// instead of the plaintext, named after the concrete type so a redacted log
// line still says which kind of secret it withheld.
func secretRedaction(typeName string) string {
	return fmt.Sprintf("auth.%s(redacted)", typeName)
}

// ErrSecretNotSerializable is the shared MarshalText refusal for every
// secret type in this file -- DeviceCode, PluginRefreshToken,
// PluginAccessToken and UserCode all fail an encoding/json (or any other
// encoding.TextMarshaler-aware) encode rather than silently redacting and
// leaving a caller believing it serialized something useful.
var ErrSecretNotSerializable = errors.New("auth: a plaintext credential must not be serialized")

// SecretGenerationError reports that the system could not obtain random
// bytes for a new credential of the named Kind. Like PasswordSaltError it
// intentionally exposes nothing from the entropy source.
type SecretGenerationError struct{ Kind string }

func (e *SecretGenerationError) Error() string {
	return fmt.Sprintf("auth: cannot generate %s", e.Kind)
}

// -- device code (Plugin-held, polled at the token endpoint) ----------------

// DeviceCodeBytes is the entropy behind one device code: 256 bits, matching
// ActionTokenBytes for the same reason -- see this file's package doc
// comment.
const DeviceCodeBytes = 32

// deviceCodeLength is how many characters DeviceCodeBytes becomes under raw
// (unpadded) base64url: ceil(32 * 4 / 3).
const deviceCodeLength = 43

// DeviceCode is the PLAINTEXT credential a Plugin receives once, from
// POST /api/auth/device, and presents at every POST /api/auth/token poll
// until the grant resolves. Only device_code_hash reaches journal.db.
type DeviceCode string

func (DeviceCode) String() string               { return secretRedaction("DeviceCode") }
func (DeviceCode) GoString() string             { return secretRedaction("DeviceCode") }
func (DeviceCode) MarshalText() ([]byte, error) { return nil, ErrSecretNotSerializable }

// NewDeviceCode mints one device code from the operating system's
// cryptographic random source.
func NewDeviceCode() (DeviceCode, error) {
	raw := make([]byte, DeviceCodeBytes)
	if _, err := readRandom(raw); err != nil {
		return "", &SecretGenerationError{Kind: "device code"}
	}
	return DeviceCode(base64.RawURLEncoding.EncodeToString(raw)), nil
}

// ParseDeviceCode validates a device code somebody PRESENTED and returns it
// in the one spelling this package mints.
func ParseDeviceCode(raw string) (DeviceCode, error) {
	if !isRawBase64URLOfLength(raw, deviceCodeLength) {
		return "", ErrMalformedDeviceCode
	}
	return DeviceCode(raw), nil
}

// Hash is the one-way digest journal.db stores and looks up device codes by.
func (c DeviceCode) Hash() DeviceCodeHash {
	return DeviceCodeHash(hashHighEntropySecret(string(c)))
}

// DeviceCodeHash is the stored, non-redeemable form of a device code:
// lowercase hex of its SHA-256 digest.
type DeviceCodeHash string

// ErrMalformedDeviceCode is ParseDeviceCode's single refusal.
var ErrMalformedDeviceCode = errors.New("auth: malformed device code")

// -- Plugin refresh and access tokens ----------------------------------------

// PluginTokenBytes is the entropy behind one Plugin refresh or access token:
// 256 bits, matching ActionTokenBytes for the same reason.
const PluginTokenBytes = 32

// pluginTokenLength is how many characters PluginTokenBytes becomes under
// raw (unpadded) base64url.
const pluginTokenLength = 43

// PluginRefreshToken is the PLAINTEXT bearer credential a Plugin exchanges
// for a fresh access token and its own successor, rotating the family
// forward one link at a time. Only its digest (Hash) reaches journal.db, in
// plugin_refresh_tokens.token_hash.
type PluginRefreshToken string

func (PluginRefreshToken) String() string               { return secretRedaction("PluginRefreshToken") }
func (PluginRefreshToken) GoString() string             { return secretRedaction("PluginRefreshToken") }
func (PluginRefreshToken) MarshalText() ([]byte, error) { return nil, ErrSecretNotSerializable }

// NewPluginRefreshToken mints one refresh token from the operating system's
// cryptographic random source.
func NewPluginRefreshToken() (PluginRefreshToken, error) {
	raw := make([]byte, PluginTokenBytes)
	if _, err := readRandom(raw); err != nil {
		return "", &SecretGenerationError{Kind: "plugin refresh token"}
	}
	return PluginRefreshToken(base64.RawURLEncoding.EncodeToString(raw)), nil
}

// ParsePluginRefreshToken validates a refresh token somebody PRESENTED and
// returns it in the one spelling this package mints.
func ParsePluginRefreshToken(raw string) (PluginRefreshToken, error) {
	if !isRawBase64URLOfLength(raw, pluginTokenLength) {
		return "", ErrMalformedPluginRefreshToken
	}
	return PluginRefreshToken(raw), nil
}

// Hash is the one-way digest journal.db stores and looks up refresh tokens
// by.
func (t PluginRefreshToken) Hash() PluginTokenHash {
	return PluginTokenHash(hashHighEntropySecret(string(t)))
}

// ErrMalformedPluginRefreshToken is ParsePluginRefreshToken's single
// refusal.
var ErrMalformedPluginRefreshToken = errors.New("auth: malformed plugin refresh token")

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

// PluginTokenHash is the stored, non-redeemable form of a Plugin refresh or
// access token: lowercase hex of its SHA-256 digest. One type serves both --
// plugin_refresh_tokens.token_hash and plugin_access_tokens.token_hash are
// digests of two different Go types (PluginRefreshToken and
// PluginAccessToken cannot be confused for one another at the call site that
// mints them), but once hashed neither carries any meaning a shared stored
// form would blur.
type PluginTokenHash string

// -- user code (the human half of the device flow) --------------------------

// userCodeAlphabet is RFC 8628's suggested base-20 alphabet: uppercase
// letters and digits with every vowel and every visually ambiguous
// character (0, O, 1, I) removed, so a person reading it off a screen or
// typing it on a phone cannot confuse two symbols or accidentally spell a
// word.
const userCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"

// userCodeSymbols is how many alphabet characters make up one code, shown to
// a user split into two dash-separated groups of four (RFC 8628's example
// shape, "WDJB-MJHT"). log2(20^8) is about 34.6 bits -- deliberately not
// enough to resist OFFLINE enumeration on its own. That is what Hash's key
// argument is for: a person types this from a screen, so it must stay short,
// and Hash is what keeps a stolen journal.db from being a dictionary against
// it anyway.
const userCodeSymbols = 8

// UserCode is the PLAINTEXT code a Browser caller types to approve or deny a
// device authorization grant. Only its keyed digest (Hash) reaches
// journal.db, in device_authorizations.user_code_hash.
type UserCode string

func (UserCode) String() string               { return secretRedaction("UserCode") }
func (UserCode) GoString() string             { return secretRedaction("UserCode") }
func (UserCode) MarshalText() ([]byte, error) { return nil, ErrSecretNotSerializable }

// NewUserCode mints one user code from the operating system's cryptographic
// random source, drawing each symbol independently and uniformly from
// userCodeAlphabet.
func NewUserCode() (UserCode, error) {
	symbols := make([]byte, userCodeSymbols)
	for i := range symbols {
		c, err := randomAlphabetByte(userCodeAlphabet)
		if err != nil {
			return "", &SecretGenerationError{Kind: "user code"}
		}
		symbols[i] = c
	}
	return UserCode(formatUserCode(symbols)), nil
}

// formatUserCode renders 8 alphabet bytes as RFC 8628's dash-grouped shape.
func formatUserCode(symbols []byte) string {
	return string(symbols[:4]) + "-" + string(symbols[4:])
}

// randomAlphabetByte draws one byte of alphabet uniformly at random via
// rejection sampling against the OS entropy source, so an alphabet whose
// length does not evenly divide 256 (20 does not) never favors its first
// symbols over its last ones.
func randomAlphabetByte(alphabet string) (byte, error) {
	limit := (256 / len(alphabet)) * len(alphabet)
	for {
		var b [1]byte
		if _, err := readRandom(b[:]); err != nil {
			return 0, err
		}
		if int(b[0]) < limit {
			return alphabet[int(b[0])%len(alphabet)], nil
		}
	}
}

// ParseUserCode validates and canonicalizes a code somebody TYPED into the
// browser approval form. Surrounding whitespace, internal spaces and dashes
// are all removed and the letters are uppercased before the alphabet and
// length are checked, so "wdjb mjht", "WDJB-MJHT" and "wdjbmjht" all
// canonicalize to the one spelling Hash digests -- and therefore all find
// the row NewUserCode's caller stored.
func ParseUserCode(raw string) (UserCode, error) {
	upper := strings.ToUpper(strings.TrimSpace(raw))
	compact := strings.ReplaceAll(strings.ReplaceAll(upper, "-", ""), " ", "")
	if len(compact) != userCodeSymbols {
		return "", ErrMalformedUserCode
	}
	for i := 0; i < len(compact); i++ {
		if strings.IndexByte(userCodeAlphabet, compact[i]) < 0 {
			return "", ErrMalformedUserCode
		}
	}
	return UserCode(formatUserCode([]byte(compact))), nil
}

// ErrMalformedUserCode is ParseUserCode's single refusal.
var ErrMalformedUserCode = errors.New("auth: malformed user code")

// Hash is the user code's SERVER-KEYED digest -- HMAC-SHA256 under key,
// lowercase hex -- deliberately never a plain, unkeyed hash. userCodeSymbols
// is only ~35 bits of entropy, and a plain SHA-256 digest of that small a
// space is a dictionary an offline reader of a stolen journal.db could
// exhaust in seconds on commodity hardware. HMAC under a key that lives
// outside this table (see journal.DeviceAuthorizations, which is
// constructed with the key rather than accepting one per call) makes that
// dictionary attack require the key as well as the database file --
// precisely the defense internal/mail.Limiters.EmailKey gives the login rate
// limiter's own keyed email hash.
//
// key must be the same bytes for every code this feature ever hashes:
// changing it makes every previously issued, still-pending code
// unlookupable, which is the correct failure for a key ROTATION (nothing
// should still be pending across one) and the wrong one for a call site that
// passes a different key by accident. Constructing the repository with the
// key once, rather than threading it through every call, is what keeps that
// consistent.
func (c UserCode) Hash(key []byte) UserCodeHash {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(c))
	return UserCodeHash(hex.EncodeToString(mac.Sum(nil)))
}

// UserCodeHash is the stored, server-keyed digest of a user code.
type UserCodeHash string
