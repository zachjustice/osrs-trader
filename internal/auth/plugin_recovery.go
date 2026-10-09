package auth

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// This file is ADR 0012's encrypted recovery result. A refresh that commits
// on the server but never reaches the Plugin is recovered by returning the
// SAME credential pair to a retry of the same operation, so that pair has to
// be recoverable for a while -- and the journal must not hold it in a form a
// copy of journal.db could redeem. The pair is sealed with AES-256-GCM under a
// key derived from:
//
//   - a versioned deployment key kept outside the journal and its backups
//     (RecoveryKeys; in production a file named by FLIP_WEB_REFRESH_RECOVERY_KEY_FILE), and
//   - the consumed refresh credential and the refresh request ID, neither of
//     which the journal stores in plaintext.
//
// The additional data binds the result to its Account, Plugin session,
// consumed credential digest and successor digest, so a sealed result moved
// to another family or operation does not open. A journal copy alone, or a
// journal copy with the deployment key but without the retrying Plugin's
// pending state, reveals nothing usable.

// RecoveryKeyBytes is the length of one deployment recovery key: AES-256.
const RecoveryKeyBytes = 32

// recoveryLabel versions the derivation, the additional data and the key
// check together; changing any of them needs a new label.
const recoveryLabel = "flip plugin refresh recovery v1"

var (
	// ErrRecoveryKeyUnavailable means the key a result needs (or the current
	// sealing key) cannot be used right now: the key file is unreadable, the
	// version was removed too early, or a different key now holds that
	// version. It is a service failure the caller may retry, never a verdict
	// on the presented credential.
	ErrRecoveryKeyUnavailable = errors.New("auth: refresh recovery key unavailable")
	// ErrRecoveryResultInvalid means the right key did not authenticate the
	// sealed result for this binding: it was tampered with or belongs to
	// another family or operation.
	ErrRecoveryResultInvalid = errors.New("auth: refresh recovery result failed authentication")
)

// RecoveryKey is one version of the deployment recovery key. It is a secret:
// it renders redacted and never serializes.
type RecoveryKey struct {
	version uint32
	secret  []byte
}

// NewRecoveryKey validates one key version: a positive version and exactly
// RecoveryKeyBytes of key material.
func NewRecoveryKey(version uint32, secret []byte) (RecoveryKey, error) {
	if version == 0 || version > maxRecoveryKeyVersion {
		return RecoveryKey{}, errors.New("auth: recovery key version must be between 1 and 2147483647")
	}
	if len(secret) != RecoveryKeyBytes {
		return RecoveryKey{}, fmt.Errorf("auth: recovery key must be exactly %d bytes", RecoveryKeyBytes)
	}
	return RecoveryKey{version: version, secret: slices.Clone(secret)}, nil
}

const maxRecoveryKeyVersion = 1<<31 - 1

// Version is the number a sealed result records so the matching key can be
// found again after rotation.
func (k RecoveryKey) Version() uint32 { return k.version }

// Check is a short public fingerprint of the key, stored beside each sealed
// result. A mismatch tells "this version now holds a different key" (a
// deployment fault, retryable) apart from a result that fails authentication
// under the right key (tampering). It reveals nothing usable about the key.
func (k RecoveryKey) Check() string {
	mac := hmac.New(sha256.New, k.secret)
	mac.Write([]byte(recoveryLabel + " key check"))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

func (k RecoveryKey) String() string {
	return fmt.Sprintf("auth.RecoveryKey(v%d, redacted)", k.version)
}
func (k RecoveryKey) GoString() string           { return k.String() }
func (RecoveryKey) MarshalText() ([]byte, error) { return nil, ErrSecretNotSerializable }
func (k RecoveryKey) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, k.String()) }
func (k RecoveryKey) usable() bool               { return k.version != 0 && len(k.secret) == RecoveryKeyBytes }
func (k RecoveryKey) sameAs(check string) bool {
	return subtle.ConstantTimeCompare([]byte(k.Check()), []byte(check)) == 1
}

// RecoveryKeys is the deployment keyring. Current seals new results; Version
// opens results sealed earlier. Both answer ErrRecoveryKeyUnavailable when the
// key cannot be used right now.
type RecoveryKeys interface {
	Current() (RecoveryKey, error)
	Version(version uint32) (RecoveryKey, error)
}

// StaticRecoveryKeys is a fixed keyring; the newest version seals.
type StaticRecoveryKeys []RecoveryKey

func (s StaticRecoveryKeys) Current() (RecoveryKey, error) {
	var newest RecoveryKey
	for _, k := range s {
		if k.usable() && k.version > newest.version {
			newest = k
		}
	}
	if !newest.usable() {
		return RecoveryKey{}, ErrRecoveryKeyUnavailable
	}
	return newest, nil
}

func (s StaticRecoveryKeys) Version(version uint32) (RecoveryKey, error) {
	for _, k := range s {
		if k.usable() && k.version == version {
			return k, nil
		}
	}
	return RecoveryKey{}, ErrRecoveryKeyUnavailable
}

// RecoveryBinding names the one family and operation a result belongs to.
// Consumed and RequestID are the plaintext values the retry presents; they
// feed the key derivation and are never stored.
type RecoveryBinding struct {
	UserID    UserID
	SessionID string
	Consumed  PluginRefreshToken
	RequestID RefreshRequestID
	Successor PluginRefreshHash
}

// SealedRecovery is what the journal stores: no plaintext, only the
// ciphertext (nonce first) and which key version sealed it.
type SealedRecovery struct {
	KeyVersion uint32
	KeyCheck   string
	Ciphertext []byte
}

// SealPluginRecovery encrypts the issued pair for later recovery by the same
// operation.
func SealPluginRecovery(key RecoveryKey, b RecoveryBinding, access PluginAccessToken, successor PluginRefreshToken) (SealedRecovery, error) {
	if !key.usable() {
		return SealedRecovery{}, ErrRecoveryKeyUnavailable
	}
	if successor.Hash() != b.Successor {
		return SealedRecovery{}, errors.New("auth: recovery result does not match its successor")
	}
	aead, err := recoveryAEAD(key, b)
	if err != nil {
		return SealedRecovery{}, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := readRandom(nonce); err != nil {
		return SealedRecovery{}, &SecretGenerationError{Kind: "refresh recovery nonce"}
	}
	plaintext := []byte(string(access) + string(successor))
	return SealedRecovery{
		KeyVersion: key.version,
		KeyCheck:   key.Check(),
		Ciphertext: aead.Seal(nonce, nonce, plaintext, recoveryAdditionalData(key.version, b)),
	}, nil
}

// OpenPluginRecovery decrypts a sealed result for the same binding. A key
// whose check does not match the stored one is ErrRecoveryKeyUnavailable; a
// result the matching key cannot authenticate is ErrRecoveryResultInvalid.
func OpenPluginRecovery(key RecoveryKey, b RecoveryBinding, sealed SealedRecovery) (PluginAccessToken, PluginRefreshToken, error) {
	if !key.usable() || key.version != sealed.KeyVersion || !key.sameAs(sealed.KeyCheck) {
		return "", "", ErrRecoveryKeyUnavailable
	}
	aead, err := recoveryAEAD(key, b)
	if err != nil {
		return "", "", err
	}
	if len(sealed.Ciphertext) < aead.NonceSize() {
		return "", "", ErrRecoveryResultInvalid
	}
	nonce, body := sealed.Ciphertext[:aead.NonceSize()], sealed.Ciphertext[aead.NonceSize():]
	plaintext, err := aead.Open(nil, nonce, body, recoveryAdditionalData(sealed.KeyVersion, b))
	if err != nil || len(plaintext) != 2*pluginTokenLength {
		return "", "", ErrRecoveryResultInvalid
	}
	access, err := ParsePluginAccessToken(string(plaintext[:pluginTokenLength]))
	if err != nil {
		return "", "", ErrRecoveryResultInvalid
	}
	successor, err := ParsePluginRefreshToken(string(plaintext[pluginTokenLength:]))
	if err != nil || successor.Hash() != b.Successor {
		return "", "", ErrRecoveryResultInvalid
	}
	return access, successor, nil
}

func recoveryAEAD(key RecoveryKey, b RecoveryBinding) (cipher.AEAD, error) {
	info := recoveryLabel + "\x00" + string(b.Consumed) + "\x00" + string(b.RequestID)
	derived, err := hkdf.Key(sha256.New, key.secret, nil, info, RecoveryKeyBytes)
	if err != nil {
		return nil, ErrRecoveryKeyUnavailable
	}
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, ErrRecoveryKeyUnavailable
	}
	return cipher.NewGCM(block)
}

// recoveryAdditionalData length-prefixes every field so no two bindings
// encode alike.
func recoveryAdditionalData(version uint32, b RecoveryBinding) []byte {
	var out bytes.Buffer
	for _, field := range []string{recoveryLabel, string(b.UserID), b.SessionID, string(b.Consumed.Hash()), string(b.Successor)} {
		_ = binary.Write(&out, binary.BigEndian, uint32(len(field)))
		out.WriteString(field)
	}
	_ = binary.Write(&out, binary.BigEndian, version)
	return out.Bytes()
}

// maxRecoveryKeyFileBytes bounds the key file: a few hundred versions at most.
const maxRecoveryKeyFileBytes = 64 << 10

// RecoveryKeyFile is the production keyring: a private file outside the
// journal directory, one "<version> <64 hex characters>" line per key, with
// blank lines and "#" comments allowed. The highest version seals; every
// listed version opens. The file is reread on every use, so rotation needs no
// restart, and a file that cannot be read is ErrRecoveryKeyUnavailable rather
// than a different answer.
type RecoveryKeyFile struct{ path string }

// LoadRecoveryKeyFile validates the key file once, at startup, so a
// deployment fails closed on a missing, malformed or exposed file. Its errors
// name the problem and never the key material.
func LoadRecoveryKeyFile(path string) (*RecoveryKeyFile, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("must be an absolute file path")
	}
	f := &RecoveryKeyFile{path: filepath.Clean(path)}
	if _, err := f.read(); err != nil {
		return nil, err
	}
	return f, nil
}

// Path is where the keys are read from; it is not secret.
func (f *RecoveryKeyFile) Path() string { return f.path }

func (f *RecoveryKeyFile) Current() (RecoveryKey, error) {
	keys, err := f.read()
	if err != nil {
		return RecoveryKey{}, ErrRecoveryKeyUnavailable
	}
	return keys.Current()
}

func (f *RecoveryKeyFile) Version(version uint32) (RecoveryKey, error) {
	keys, err := f.read()
	if err != nil {
		return RecoveryKey{}, ErrRecoveryKeyUnavailable
	}
	return keys.Version(version)
}

func (f *RecoveryKeyFile) read() (StaticRecoveryKeys, error) {
	info, err := os.Stat(f.path)
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("must be a regular file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("must not be readable or writable by group or others (chmod 600)")
	}
	if info.Size() > maxRecoveryKeyFileBytes {
		return nil, errors.New("is too large")
	}
	raw, err := os.ReadFile(f.path)
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	return parseRecoveryKeys(raw)
}

func parseRecoveryKeys(raw []byte) (StaticRecoveryKeys, error) {
	var keys StaticRecoveryKeys
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	line := 0
	for scanner.Scan() {
		line++
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		fields := strings.Fields(text)
		if len(fields) != 2 {
			return nil, fmt.Errorf("line %d must be \"<version> <%d hex characters>\"", line, 2*RecoveryKeyBytes)
		}
		version, err := strconv.ParseUint(fields[0], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("line %d has an invalid version", line)
		}
		secret, err := hex.DecodeString(fields[1])
		if err != nil {
			return nil, fmt.Errorf("line %d must hold exactly %d bytes hex-encoded", line, RecoveryKeyBytes)
		}
		key, err := NewRecoveryKey(uint32(version), secret)
		if err != nil {
			return nil, fmt.Errorf("line %d: %s", line, strings.TrimPrefix(err.Error(), "auth: "))
		}
		if _, err := keys.Version(key.version); err == nil {
			return nil, fmt.Errorf("line %d repeats version %d", line, key.version)
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil, errors.New("holds no key")
	}
	return keys, nil
}
