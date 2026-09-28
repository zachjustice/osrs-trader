package auth

import (
	"encoding/base64"
	"errors"
)

// AuthorizationCode is a one-use, 256-bit secret issued after Browser
// approval. Only its SHA-256 digest is durable. It refuses accidental
// formatting or text serialization like the other Plugin credentials.
type AuthorizationCode string

func (AuthorizationCode) String() string               { return secretRedaction("AuthorizationCode") }
func (AuthorizationCode) GoString() string             { return secretRedaction("AuthorizationCode") }
func (AuthorizationCode) MarshalText() ([]byte, error) { return nil, ErrSecretNotSerializable }

var ErrMalformedAuthorizationCode = errors.New("auth: malformed authorization code")

func NewAuthorizationCode() (AuthorizationCode, error) {
	raw := make([]byte, 32)
	if _, err := readRandom(raw); err != nil {
		return "", &SecretGenerationError{Kind: "authorization code"}
	}
	return AuthorizationCode(base64.RawURLEncoding.EncodeToString(raw)), nil
}

func ParseAuthorizationCode(raw string) (AuthorizationCode, error) {
	if !isRawBase64URLOfLength(raw, 43) {
		return "", ErrMalformedAuthorizationCode
	}
	return AuthorizationCode(raw), nil
}

func (c AuthorizationCode) Hash() string { return hashHighEntropySecret(string(c)) }
