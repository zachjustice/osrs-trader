package auth

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func useProductionPasswordProfiles(t *testing.T) {
	t.Helper()
	orig := activePasswordProfiles
	activePasswordProfiles = passwordProfiles
	t.Cleanup(func() { activePasswordProfiles = orig })
}

func TestProductionPasswordProfiles(t *testing.T) {
	want := []passwordParams{
		{MemoryKiB: 8192, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32},
		{MemoryKiB: 65536, Iterations: 3, Parallelism: 1, SaltLength: 16, KeyLength: 32},
	}
	if len(passwordProfiles) != len(want) {
		t.Fatalf("production profiles = %d, want %d", len(passwordProfiles), len(want))
	}
	for i, profile := range passwordProfiles {
		if profile.params != want[i] {
			t.Errorf("production profile %d = %+v, want %+v", i, profile.params, want[i])
		}
	}

	useProductionPasswordProfiles(t)
	hash, err := HashPassword([]byte("correct horse battery staple"))
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !strings.HasPrefix(string(hash), "$argon2id$v=19$m=65536,t=3,p=1$") {
		t.Fatalf("production override did not use the production current profile: %s", hash)
	}
}

func TestTestPasswordProfilesPreserveStructure(t *testing.T) {
	if len(activePasswordProfiles) != len(passwordProfiles) {
		t.Fatalf("test profiles = %d, want %d", len(activePasswordProfiles), len(passwordProfiles))
	}
	for i, profile := range activePasswordProfiles {
		production := passwordProfiles[i]
		if profile.params.SaltLength != production.params.SaltLength ||
			profile.params.KeyLength != production.params.KeyLength ||
			len(profile.dummySalt) != len(production.dummySalt) ||
			len(profile.dummyKey) != len(production.dummyKey) {
			t.Errorf("test profile %d changed the production salt/key lengths", i)
		}
		if profile.params.MemoryKiB > 16 || profile.params.Iterations != 1 {
			t.Errorf("test profile %d is not cheap: %+v", i, profile.params)
		}
		for j := 0; j < i; j++ {
			other := activePasswordProfiles[j]
			if profile.params == other.params {
				t.Errorf("test profiles %d and %d have identical parameters", i, j)
			}
			if bytes.Equal(profile.dummySalt, other.dummySalt) {
				t.Errorf("test profiles %d and %d have identical dummy salts", i, j)
			}
		}
	}
}

func TestHashPasswordUsesCheapProfileInTestBinary(t *testing.T) {
	hash, err := HashPassword([]byte("correct horse battery staple"))
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !strings.HasPrefix(string(hash), "$argon2id$v=19$m=16,t=1,p=1$") {
		t.Fatalf("test binary did not use the cheap current profile: %s", hash)
	}
}

func TestHashPasswordUsesIndependentSalts(t *testing.T) {
	pw := []byte("correct horse battery staple")
	h1, err := HashPassword(pw)
	if err != nil {
		t.Fatalf("HashPassword (1st): %v", err)
	}
	h2, err := HashPassword(pw)
	if err != nil {
		t.Fatalf("HashPassword (2nd): %v", err)
	}
	if h1 == h2 {
		t.Fatal("two hashes of the same password under the same params were identical -- salts are not independent")
	}
	if _, err := VerifyPassword(pw, &h1); err != nil {
		t.Errorf("verify against 1st hash: %v", err)
	}
	if _, err := VerifyPassword(pw, &h2); err != nil {
		t.Errorf("verify against 2nd hash: %v", err)
	}
}

func TestVerifyPasswordCorrectAndIncorrect(t *testing.T) {
	hash, err := HashPassword([]byte("hunter2"))
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if res, err := VerifyPassword([]byte("hunter2"), &hash); err != nil {
		t.Errorf("correct password: unexpected error %v", err)
	} else if res.NeedsRehash {
		t.Errorf("a freshly written hash should not need a rehash")
	}
	if _, err := VerifyPassword([]byte("wrong-password"), &hash); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("incorrect password: err = %v, want ErrInvalidCredentials", err)
	}
}

func TestVerifyPasswordSignalsRehashForOlderParams(t *testing.T) {
	hash, err := hashPasswordWithProfile([]byte("hunter2"), legacyProfileIndex)
	if err != nil {
		t.Fatalf("HashPassword under older params: %v", err)
	}
	res, err := VerifyPassword([]byte("hunter2"), &hash)
	if err != nil {
		t.Fatalf("VerifyPassword: %v", err)
	}
	if !res.NeedsRehash {
		t.Error("expected NeedsRehash=true for a credential encoded under the legacy profile")
	}
}

func TestHashPasswordNeverRewritesPasswordContent(t *testing.T) {
	withSpaces := []byte("  secret  ")
	hash, err := HashPassword(withSpaces)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if _, err := VerifyPassword([]byte("secret"), &hash); !errors.Is(err, ErrInvalidCredentials) {
		t.Error("a trimmed password matched a hash of its untrimmed original -- HashPassword must not rewrite password bytes")
	}
	if _, err := VerifyPassword(withSpaces, &hash); err != nil {
		t.Errorf("the original untrimmed password failed to verify against its own hash: %v", err)
	}
}

func TestVerifyPasswordRejectsUnsupportedEncoding(t *testing.T) {
	bogus := EncodedHash("$argon2id$v=19$m=999,t=1,p=1$c2Vuc2l0aXZlLXNhbHQ$c2Vuc2l0aXZlLXZlcmlmaWVy")
	_, err := VerifyPassword([]byte("whatever"), &bogus)
	var unsupported *UnsupportedEncodingError
	if !errors.As(err, &unsupported) {
		t.Fatalf("expected *UnsupportedEncodingError, got %T: %v", err, err)
	}
	message := err.Error()
	for _, sensitive := range []string{string(bogus), "c2Vuc2l0aXZlLXNhbHQ", "c2Vuc2l0aXZlLXZlcmlmaWVy"} {
		if strings.Contains(message, sensitive) {
			t.Errorf("error %q contains stored hash material %q", message, sensitive)
		}
	}
}

func TestVerifyPasswordRejectsUnsafeEncodingsBeforeArgon2(t *testing.T) {
	useProductionPasswordProfiles(t)
	current := passwordProfiles[currentProfileIndex].params
	salt := make([]byte, current.SaltLength)
	key := make([]byte, current.KeyLength)
	canonical := string(encode(current, salt, key))

	cases := map[string]EncodedHash{
		"empty":               "",
		"oversized":           EncodedHash(strings.Repeat("x", maxEncodedHashBytes+1)),
		"trailing version":    EncodedHash(strings.Replace(canonical, "v=19", "v=19junk", 1)),
		"trailing params":     EncodedHash(strings.Replace(canonical, "p=1", "p=1junk", 1)),
		"noncanonical number": EncodedHash(strings.Replace(canonical, "m=65536", "m=065536", 1)),
		"zero memory":         encode(passwordParams{0, 3, 1, 16, 32}, salt, key),
		"zero iterations":     encode(passwordParams{64 * 1024, 0, 1, 16, 32}, salt, key),
		"zero parallelism":    encode(passwordParams{64 * 1024, 3, 0, 16, 32}, salt, key),
		"excessive memory":    encode(passwordParams{1 << 30, 3, 1, 16, 32}, salt, key),
		"wrong salt length":   encode(passwordParams{64 * 1024, 3, 1, 15, 32}, salt[:15], key),
		"wrong key length":    encode(passwordParams{64 * 1024, 3, 1, 16, 31}, salt, key[:31]),
		"padded base64":       EncodedHash(canonical + "="),
	}

	orig := argon2IDKey
	var calls int
	argon2IDKey = func(password, salt []byte, iterations, memory uint32, threads uint8, keyLen uint32) []byte {
		calls++
		return orig(password, salt, iterations, memory, threads, keyLen)
	}
	t.Cleanup(func() { argon2IDKey = orig })

	for name, encoded := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := VerifyPassword([]byte("whatever"), &encoded)
			var unsupported *UnsupportedEncodingError
			if !errors.As(err, &unsupported) {
				t.Fatalf("expected *UnsupportedEncodingError, got %T: %v", err, err)
			}
		})
	}
	if calls != 0 {
		t.Fatalf("unsafe encodings reached Argon2 %d times, want 0", calls)
	}
}

func TestHashPasswordRejectsOversizedInput(t *testing.T) {
	oversized := make([]byte, MaxPasswordBytes+1)
	_, err := HashPassword(oversized)
	var tooLarge *PasswordTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("expected *PasswordTooLargeError, got %T: %v", err, err)
	}
	if tooLarge.Bytes != len(oversized) {
		t.Errorf("Bytes = %d, want %d", tooLarge.Bytes, len(oversized))
	}
}

func TestHashPasswordHidesEntropySourceError(t *testing.T) {
	orig := readRandom
	readRandom = func([]byte) (int, error) {
		return 0, errors.New("entropy device unavailable")
	}
	t.Cleanup(func() { readRandom = orig })

	_, err := HashPassword([]byte("hunter2"))
	var saltErr *PasswordSaltError
	if !errors.As(err, &saltErr) {
		t.Fatalf("expected *PasswordSaltError, got %T: %v", err, err)
	}
	if strings.Contains(err.Error(), "entropy device unavailable") {
		t.Errorf("salt error leaked entropy-source text: %q", err)
	}
}

func TestVerifyPasswordRejectsOversizedInput(t *testing.T) {
	oversized := make([]byte, MaxPasswordBytes+1)
	if _, err := VerifyPassword(oversized, nil); !errorsAsPasswordTooLarge(err) {
		t.Fatalf("VerifyPassword(nil stored): expected *PasswordTooLargeError, got %T: %v", err, err)
	}
	hash, err := HashPassword([]byte("hunter2"))
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if _, err := VerifyPassword(oversized, &hash); !errorsAsPasswordTooLarge(err) {
		t.Fatalf("VerifyPassword(known stored): expected *PasswordTooLargeError, got %T: %v", err, err)
	}
}

func errorsAsPasswordTooLarge(err error) bool {
	var tooLarge *PasswordTooLargeError
	return errors.As(err, &tooLarge)
}

// argon2Call is one observed argon2IDKey invocation's cost-relevant
// arguments (never the password/salt/derived key themselves -- those
// aren't what these tests need to compare).
type argon2Call struct {
	Iterations, Memory uint32
	Threads            uint8
	KeyLen             uint32
	SaltLen            int
}

// TestVerifyPasswordIdentityCasesRunSameProfileSchedule observes the actual
// Argon2 calls rather than wall-clock timing. Unknown, current, and legacy
// identities must all execute the same profiles in the same order.
func TestVerifyPasswordIdentityCasesRunSameProfileSchedule(t *testing.T) {
	t.Run("test profiles", testVerifyPasswordIdentityCasesRunSameProfileSchedule)
	t.Run("production profiles", func(t *testing.T) {
		useProductionPasswordProfiles(t)
		testVerifyPasswordIdentityCasesRunSameProfileSchedule(t)
	})
}

func testVerifyPasswordIdentityCasesRunSameProfileSchedule(t *testing.T) {
	current, err := HashPassword([]byte("correct horse battery staple"))
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	legacy, err := hashPasswordWithProfile([]byte("correct horse battery staple"), legacyProfileIndex)
	if err != nil {
		t.Fatalf("hashPasswordWithProfile: %v", err)
	}

	orig := argon2IDKey
	var calls []argon2Call
	argon2IDKey = func(password, salt []byte, iterations, memory uint32, threads uint8, keyLen uint32) []byte {
		calls = append(calls, argon2Call{iterations, memory, threads, keyLen, len(salt)})
		return orig(password, salt, iterations, memory, threads, keyLen)
	}
	t.Cleanup(func() { argon2IDKey = orig })

	run := func(label string, stored *EncodedHash) []argon2Call {
		t.Helper()
		start := len(calls)
		if _, err := VerifyPassword([]byte("wrong password"), stored); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("%s: err = %v, want ErrInvalidCredentials", label, err)
		}
		return append([]argon2Call(nil), calls[start:]...)
	}
	currentCalls := run("current identity", &current)
	legacyCalls := run("legacy identity", &legacy)
	unknownCalls := run("unknown identity", nil)

	if len(currentCalls) != len(activePasswordProfiles) {
		t.Fatalf("current verification made %d Argon2 calls, want %d: %+v", len(currentCalls), len(activePasswordProfiles), currentCalls)
	}
	if len(legacyCalls) != len(currentCalls) || len(unknownCalls) != len(currentCalls) {
		t.Fatalf("verification schedules differ in length: current=%+v legacy=%+v unknown=%+v", currentCalls, legacyCalls, unknownCalls)
	}
	for i, got := range currentCalls {
		p := activePasswordProfiles[i].params
		want := argon2Call{p.Iterations, p.MemoryKiB, p.Parallelism, p.KeyLength, int(p.SaltLength)}
		if got != want {
			t.Errorf("profile call %d = %+v, want %+v", i, got, want)
		}
		if legacyCalls[i] != got || unknownCalls[i] != got {
			t.Errorf("profile call %d differs by identity: current=%+v legacy=%+v unknown=%+v", i, got, legacyCalls[i], unknownCalls[i])
		}
	}
}

func TestPasswordHashAdmissionRejectsWithoutQueuing(t *testing.T) {
	const capacity = 1
	origSlots := hashSlots
	hashSlots = make(chan struct{}, capacity)
	t.Cleanup(func() { hashSlots = origSlots })

	origKey := argon2IDKey
	entered := make(chan struct{}, len(passwordProfiles)+1)
	release := make(chan struct{})
	argon2IDKey = func(password, salt []byte, iterations, memory uint32, threads uint8, keyLen uint32) []byte {
		entered <- struct{}{}
		<-release
		return make([]byte, keyLen)
	}
	t.Cleanup(func() { argon2IDKey = origKey })

	verifyDone := make(chan error, 1)
	go func() {
		_, err := VerifyPassword([]byte("candidate"), nil)
		verifyDone <- err
	}()
	<-entered // the admitted Verify is inside its first Argon2 call

	if _, err := HashPassword([]byte("rejected")); !errors.Is(err, ErrPasswordHashBusy) {
		t.Fatalf("HashPassword at capacity: err = %v, want ErrPasswordHashBusy", err)
	}
	if _, err := VerifyPassword([]byte("rejected"), nil); !errors.Is(err, ErrPasswordHashBusy) {
		t.Fatalf("VerifyPassword at capacity: err = %v, want ErrPasswordHashBusy", err)
	}
	select {
	case <-entered:
		t.Fatal("a rejected operation began Argon2 work")
	default:
	}

	close(release)
	if err := <-verifyDone; !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("admitted unknown-identity verification: err = %v, want ErrInvalidCredentials", err)
	}
	for range len(passwordProfiles) - 1 {
		<-entered
	}
	select {
	case <-entered:
		t.Fatal("admitted Verify executed more than the fixed profile schedule")
	default:
	}

	if _, err := hashPasswordWithProfile([]byte("after-release"), legacyProfileIndex); err != nil {
		t.Fatalf("hash slot was not released after Verify completed: %v", err)
	}
}

func BenchmarkHashPassword(b *testing.B) {
	pw := []byte("benchmarking-password")
	for i := 0; i < b.N; i++ {
		if _, err := HashPassword(pw); err != nil {
			b.Fatal(err)
		}
	}
}
