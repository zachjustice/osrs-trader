package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
)

// PluginRefreshToken is the PLAINTEXT refresh credential a Plugin persists
// privately and presents to the refresh_token grant (ADR 0012). It rotates on
// every use; only its digest reaches journal.db, and that digest is kept
// after consumption so a later presentation is recognized as reuse.
type PluginRefreshToken string

func (PluginRefreshToken) String() string               { return secretRedaction("PluginRefreshToken") }
func (PluginRefreshToken) GoString() string             { return secretRedaction("PluginRefreshToken") }
func (PluginRefreshToken) MarshalText() ([]byte, error) { return nil, ErrSecretNotSerializable }

// ErrMalformedPluginRefreshToken is ParsePluginRefreshToken's single refusal.
var ErrMalformedPluginRefreshToken = errors.New("auth: malformed plugin refresh token")

// NewPluginRefreshToken mints one refresh credential: 256 bits from the
// operating system's cryptographic source, like every other bearer here.
func NewPluginRefreshToken() (PluginRefreshToken, error) {
	raw := make([]byte, PluginTokenBytes)
	if _, err := readRandom(raw); err != nil {
		return "", &SecretGenerationError{Kind: "plugin refresh token"}
	}
	return PluginRefreshToken(base64.RawURLEncoding.EncodeToString(raw)), nil
}

// ParsePluginRefreshToken validates a presented refresh credential and
// returns it in the one spelling NewPluginRefreshToken mints.
func ParsePluginRefreshToken(raw string) (PluginRefreshToken, error) {
	if !isRawBase64URLOfLength(raw, pluginTokenLength) {
		return "", ErrMalformedPluginRefreshToken
	}
	return PluginRefreshToken(raw), nil
}

// Hash is the digest plugin_refresh_tokens stores. It is domain-separated
// from the access digest, so the same bytes presented as the other kind of
// credential can never match a row.
func (t PluginRefreshToken) Hash() PluginRefreshHash {
	return PluginRefreshHash(hashInDomain("flip plugin refresh token", string(t)))
}

// PluginRefreshHash is the stored, non-redeemable form of a refresh credential.
type PluginRefreshHash string

// RefreshRequestIDBytes is the entropy the Plugin draws for one refresh
// operation's ID. The server only checks the spelling: 256 bits of unpadded
// base64url.
const RefreshRequestIDBytes = 32

// RefreshRequestID names one refresh operation so an interrupted retry of the
// SAME operation can be told apart from reuse of a consumed credential. It is
// not authentication, but ADR 0012 treats it as secret: together with the
// consumed credential it identifies a recoverable operation, so it is never
// rendered, serialized or stored as plaintext.
type RefreshRequestID string

func (RefreshRequestID) String() string               { return secretRedaction("RefreshRequestID") }
func (RefreshRequestID) GoString() string             { return secretRedaction("RefreshRequestID") }
func (RefreshRequestID) MarshalText() ([]byte, error) { return nil, ErrSecretNotSerializable }

// ErrMalformedRefreshRequestID is ParseRefreshRequestID's single refusal.
var ErrMalformedRefreshRequestID = errors.New("auth: malformed refresh request id")

// ParseRefreshRequestID accepts exactly 256 bits of unpadded base64url.
func ParseRefreshRequestID(raw string) (RefreshRequestID, error) {
	if !isRawBase64URLOfLength(raw, pluginTokenLength) {
		return "", ErrMalformedRefreshRequestID
	}
	return RefreshRequestID(raw), nil
}

// Hash is the digest stored beside the consumed credential it was sent with.
func (id RefreshRequestID) Hash() string {
	return hashInDomain("flip plugin refresh request", string(id))
}

// hashInDomain is hashHighEntropySecret with a fixed label prefixed, for the
// newer credential kinds that share a byte format with older ones.
func hashInDomain(domain, s string) string {
	sum := sha256.Sum256([]byte(domain + "\x00" + s))
	return hex.EncodeToString(sum[:])
}
