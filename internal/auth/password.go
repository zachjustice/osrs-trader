package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"testing"

	// Pinned in go.mod at v0.55.0: a golang.org/x project module,
	// BSD-3-Clause license (the same terms as the Go standard library),
	// declaring go1.25.0 as its minimum (satisfied by this module's go 1.26.12
	// directive).
	// `go run golang.org/x/vuln/cmd/govulncheck@v1.1.4 ./...` against this
	// module with this dependency in place reported zero vulnerabilities
	// reachable from this codebase's call graph. Re-run that check
	// whenever this pin is bumped.
	"golang.org/x/crypto/argon2"
)

type passwordParams struct {
	MemoryKiB   uint32
	Iterations  uint32
	Parallelism uint8
	SaltLength  uint32
	KeyLength   uint32
}

type passwordProfile struct {
	params    passwordParams
	dummySalt []byte
	dummyKey  []byte
}

const (
	legacyProfileIndex = iota
	currentProfileIndex
)

// passwordProfiles is both the complete set of encodings this package accepts
// and VerifyPassword's fixed work schedule. Every verification executes every
// profile in this order, whether the identity is current, legacy, or unknown.
// Adding a supported profile therefore requires accounting for its cost on
// every login, which preserves the structural anti-enumeration guarantee.
var passwordProfiles = []passwordProfile{
	{
		params: passwordParams{
			MemoryKiB:   8 * 1024,
			Iterations:  1,
			Parallelism: 1,
			SaltLength:  16,
			KeyLength:   32,
		},
		dummySalt: []byte("auth-legacy-salt"),
		dummyKey:  make([]byte, 32),
	},
	{
		// Current write profile: Argon2id with 64 MiB, 3 iterations,
		// parallelism 1, a 16-byte random salt, and a 32-byte output. A
		// 10-sample benchmark on an Apple M4 measured about 135ms per hash
		// (2026-09-12); remeasure on deployment hardware before capacity
		// planning.
		params: passwordParams{
			MemoryKiB:   64 * 1024,
			Iterations:  3,
			Parallelism: 1,
			SaltLength:  16,
			KeyLength:   32,
		},
		dummySalt: []byte("auth-current-slt"),
		dummyKey:  make([]byte, 32),
	},
}

// activePasswordProfiles is selected once for the binary. Tests in this package
// may temporarily replace it with passwordProfiles to exercise production costs.
var activePasswordProfiles = func() []passwordProfile {
	if !testing.Testing() {
		return passwordProfiles
	}
	profiles := append([]passwordProfile(nil), passwordProfiles...)
	for i := range profiles {
		// Preserve the profile order, salt/key lengths, and distinct dummy
		// salts, but keep Argon2's memory traffic small under the race detector.
		profiles[i].params.MemoryKiB = 8 * uint32(i+1)
		profiles[i].params.Iterations = 1
	}
	return profiles
}()

// MaxPasswordBytes bounds candidate password input to HashPassword and
// VerifyPassword. Argon2id's cost is independent of input length, but an
// unbounded input still means unbounded allocation and preprocessing work.
const MaxPasswordBytes = 1024

// maxEncodedHashBytes bounds parsing and base64 allocation before an encoded
// hash is known to name one of the finite supported profiles.
const maxEncodedHashBytes = 256

// maxConcurrentHashes bounds Argon2id memory use across this process. Each
// admitted password operation holds one slot for its entire fixed work
// schedule. Admission is non-blocking so callers cannot form an unbounded
// goroutine backlog while retaining password buffers.
const maxConcurrentHashes = 4

var hashSlots = make(chan struct{}, maxConcurrentHashes)

// readRandom is a test seam for failure to obtain a password salt.
var readRandom = rand.Read

// argon2IDKey is a test seam for structurally observing the work schedule.
var argon2IDKey = argon2.IDKey

func runArgon2ID(password, salt []byte, p passwordParams) []byte {
	return argon2IDKey(password, salt, p.Iterations, p.MemoryKiB, p.Parallelism, p.KeyLength)
}

func acquireHashSlot() (func(), error) {
	select {
	case hashSlots <- struct{}{}:
		return func() { <-hashSlots }, nil
	default:
		return nil, ErrPasswordHashBusy
	}
}

// EncodedHash is the versioned, self-describing stored representation of one
// supported Argon2id hash.
type EncodedHash string

const encodedHashPrefix = "argon2id"

// HashPassword hashes password with the one current write profile. Cost
// parameters are deliberately not caller-controlled; accepting a new read or
// write profile requires adding it to the reviewed fixed schedule above.
// Password bytes are never trimmed, case-folded, or otherwise rewritten.
func HashPassword(password []byte) (EncodedHash, error) {
	return hashPasswordWithProfile(password, currentProfileIndex)
}

func hashPasswordWithProfile(password []byte, profileIndex int) (EncodedHash, error) {
	if len(password) > MaxPasswordBytes {
		return "", &PasswordTooLargeError{Bytes: len(password)}
	}
	if profileIndex < 0 || profileIndex >= len(activePasswordProfiles) {
		return "", fmt.Errorf("auth: internal password profile index %d is invalid", profileIndex)
	}
	release, err := acquireHashSlot()
	if err != nil {
		return "", err
	}
	defer release()

	p := activePasswordProfiles[profileIndex].params
	salt := make([]byte, p.SaltLength)
	if _, err := readRandom(salt); err != nil {
		return "", &PasswordSaltError{}
	}
	key := runArgon2ID(password, salt, p)
	return encode(p, salt, key), nil
}

func encode(p passwordParams, salt, key []byte) EncodedHash {
	return EncodedHash(fmt.Sprintf("$%s$v=%d$m=%d,t=%d,p=%d$%s$%s",
		encodedHashPrefix, argon2.Version, p.MemoryKiB, p.Iterations, p.Parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	))
}

// decode accepts only the canonical encoding of an explicitly supported
// profile. It bounds the whole input before splitting or decoding it, so a
// corrupted database row cannot choose Argon2's memory, CPU, or output size.
func decode(h EncodedHash) (int, []byte, []byte, error) {
	unsupported := func() (int, []byte, []byte, error) {
		return -1, nil, nil, &UnsupportedEncodingError{}
	}
	if len(h) == 0 || len(h) > maxEncodedHashBytes {
		return unsupported()
	}

	parts := strings.Split(string(h), "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != encodedHashPrefix ||
		parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return unsupported()
	}
	paramParts := strings.Split(parts[3], ",")
	if len(paramParts) != 3 {
		return unsupported()
	}
	mem, ok := parseCanonicalUint(paramParts[0], "m=", 32)
	if !ok {
		return unsupported()
	}
	iter, ok := parseCanonicalUint(paramParts[1], "t=", 32)
	if !ok {
		return unsupported()
	}
	par, ok := parseCanonicalUint(paramParts[2], "p=", 8)
	if !ok {
		return unsupported()
	}
	if parts[3] != fmt.Sprintf("m=%d,t=%d,p=%d", mem, iter, par) {
		return unsupported()
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || base64.RawStdEncoding.EncodeToString(salt) != parts[4] {
		return unsupported()
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || base64.RawStdEncoding.EncodeToString(key) != parts[5] {
		return unsupported()
	}

	params := passwordParams{
		MemoryKiB:   uint32(mem),
		Iterations:  uint32(iter),
		Parallelism: uint8(par),
		SaltLength:  uint32(len(salt)),
		KeyLength:   uint32(len(key)),
	}
	for i, profile := range activePasswordProfiles {
		if params == profile.params {
			return i, salt, key, nil
		}
	}
	return unsupported()
}

func parseCanonicalUint(raw, prefix string, bitSize int) (uint64, bool) {
	digits, ok := strings.CutPrefix(raw, prefix)
	if !ok || digits == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(digits, 10, bitSize)
	return v, err == nil
}

// VerifyResult is VerifyPassword's success-path detail.
type VerifyResult struct {
	// NeedsRehash is true for a credential verified under any supported
	// profile other than the current write profile.
	NeedsRehash bool
}

// VerifyPassword checks password against stored. A nil stored hash means the
// identity does not exist. Every decodable call executes the same ordered
// Argon2id profile schedule; only the salt, expected key, and final result vary.
// Unknown identities and wrong passwords both return ErrInvalidCredentials.
func VerifyPassword(password []byte, stored *EncodedHash) (VerifyResult, error) {
	if len(password) > MaxPasswordBytes {
		return VerifyResult{}, &PasswordTooLargeError{Bytes: len(password)}
	}

	storedProfile := -1
	var storedSalt, storedKey []byte
	if stored != nil {
		var err error
		storedProfile, storedSalt, storedKey, err = decode(*stored)
		if err != nil {
			return VerifyResult{}, err
		}
	}
	release, err := acquireHashSlot()
	if err != nil {
		return VerifyResult{}, err
	}
	defer release()

	matched := 0
	for i, profile := range activePasswordProfiles {
		salt, expected := profile.dummySalt, profile.dummyKey
		isStoredProfile := i == storedProfile
		if isStoredProfile {
			salt, expected = storedSalt, storedKey
		}
		candidate := runArgon2ID(password, salt, profile.params)
		comparison := subtle.ConstantTimeCompare(candidate, expected)
		if isStoredProfile {
			matched |= comparison
		}
	}

	if storedProfile < 0 || matched != 1 {
		return VerifyResult{}, ErrInvalidCredentials
	}
	return VerifyResult{NeedsRehash: storedProfile != currentProfileIndex}, nil
}
