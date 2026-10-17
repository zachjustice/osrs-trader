package auth

import (
	"encoding/base64"
	"errors"
)

// ConnectionHandle names one pending Character connection: 256 random bits the
// Plugin carries to the website. Only its digest is durable. It proves neither
// ownership nor payment -- confirming it still needs the owning Account's
// Browser session -- so, unlike the credentials beside it, the handle is
// deliberately handed to clients (string(h)). Formatting still redacts it, so
// an accidental log line cannot replay someone's pending choice.
type ConnectionHandle string

func (ConnectionHandle) String() string   { return secretRedaction("ConnectionHandle") }
func (ConnectionHandle) GoString() string { return secretRedaction("ConnectionHandle") }

var ErrMalformedConnectionHandle = errors.New("auth: malformed connection handle")

func NewConnectionHandle() (ConnectionHandle, error) {
	raw := make([]byte, 32)
	if _, err := readRandom(raw); err != nil {
		return "", &SecretGenerationError{Kind: "connection handle"}
	}
	return ConnectionHandle(base64.RawURLEncoding.EncodeToString(raw)), nil
}

// ParseConnectionHandle accepts only the exact spelling NewConnectionHandle
// mints.
func ParseConnectionHandle(raw string) (ConnectionHandle, error) {
	if !isRawBase64URLOfLength(raw, 43) {
		return "", ErrMalformedConnectionHandle
	}
	return ConnectionHandle(raw), nil
}

func (h ConnectionHandle) Hash() string { return hashHighEntropySecret(string(h)) }
