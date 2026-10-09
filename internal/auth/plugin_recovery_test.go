package auth

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testRecoveryKey(t *testing.T, version uint32, fill byte) RecoveryKey {
	t.Helper()
	key, err := NewRecoveryKey(version, bytes.Repeat([]byte{fill}, RecoveryKeyBytes))
	if err != nil {
		t.Fatalf("NewRecoveryKey: %v", err)
	}
	return key
}

func testRecoveryBinding(t *testing.T) (RecoveryBinding, PluginAccessToken, PluginRefreshToken) {
	t.Helper()
	consumed, err := NewPluginRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	successor, err := NewPluginRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	access, err := NewPluginAccessToken()
	if err != nil {
		t.Fatal(err)
	}
	id, err := NewPluginRefreshToken() // the same spelling as a request ID
	if err != nil {
		t.Fatal(err)
	}
	requestID, err := ParseRefreshRequestID(string(id))
	if err != nil {
		t.Fatal(err)
	}
	return RecoveryBinding{
		UserID: "alice", SessionID: "session-1", Consumed: consumed, RequestID: requestID, Successor: successor.Hash(),
	}, access, successor
}

func TestSealedRecoveryOpensOnlyForItsOwnFamilyAndOperation(t *testing.T) {
	key := testRecoveryKey(t, 3, 0x41)
	binding, access, successor := testRecoveryBinding(t)
	sealed, err := SealPluginRecovery(key, binding, access, successor)
	if err != nil {
		t.Fatalf("SealPluginRecovery: %v", err)
	}
	if sealed.KeyVersion != 3 || sealed.KeyCheck != key.Check() {
		t.Fatalf("sealed key = %d/%q, want version 3 and its check", sealed.KeyVersion, sealed.KeyCheck)
	}
	for _, secret := range []string{string(access), string(successor), string(binding.Consumed), string(binding.RequestID)} {
		if bytes.Contains(sealed.Ciphertext, []byte(secret)) || strings.Contains(hex.EncodeToString(sealed.Ciphertext), secret) {
			t.Fatal("ciphertext carries a plaintext secret")
		}
	}

	gotAccess, gotRefresh, err := OpenPluginRecovery(key, binding, sealed)
	if err != nil || gotAccess != access || gotRefresh != successor {
		t.Fatalf("OpenPluginRecovery = %v; want the sealed pair", err)
	}

	other, _, _ := testRecoveryBinding(t)
	for name, mutate := range map[string]func(b *RecoveryBinding){
		"other account":    func(b *RecoveryBinding) { b.UserID = "mallory" },
		"other family":     func(b *RecoveryBinding) { b.SessionID = "session-2" },
		"other credential": func(b *RecoveryBinding) { b.Consumed = other.Consumed },
		"other request":    func(b *RecoveryBinding) { b.RequestID = other.RequestID },
		"other successor":  func(b *RecoveryBinding) { b.Successor = other.Successor },
	} {
		t.Run(name, func(t *testing.T) {
			b := binding
			mutate(&b)
			if _, _, err := OpenPluginRecovery(key, b, sealed); !errors.Is(err, ErrRecoveryResultInvalid) {
				t.Fatalf("open under %s = %v, want ErrRecoveryResultInvalid", name, err)
			}
		})
	}
	t.Run("tampered ciphertext", func(t *testing.T) {
		for i := range sealed.Ciphertext {
			tampered := sealed
			tampered.Ciphertext = append([]byte(nil), sealed.Ciphertext...)
			tampered.Ciphertext[i] ^= 0x01
			if _, _, err := OpenPluginRecovery(key, binding, tampered); !errors.Is(err, ErrRecoveryResultInvalid) {
				t.Fatalf("open with byte %d flipped = %v, want ErrRecoveryResultInvalid", i, err)
			}
		}
		truncated := sealed
		truncated.Ciphertext = sealed.Ciphertext[:5]
		if _, _, err := OpenPluginRecovery(key, binding, truncated); !errors.Is(err, ErrRecoveryResultInvalid) {
			t.Fatalf("open truncated = %v, want ErrRecoveryResultInvalid", err)
		}
	})
	t.Run("another key under the same version is unavailable, not tampering", func(t *testing.T) {
		if _, _, err := OpenPluginRecovery(testRecoveryKey(t, 3, 0x42), binding, sealed); !errors.Is(err, ErrRecoveryKeyUnavailable) {
			t.Fatalf("open with a replaced key = %v, want ErrRecoveryKeyUnavailable", err)
		}
	})
}

func TestSealingTwiceNeverRepeatsCiphertext(t *testing.T) {
	key := testRecoveryKey(t, 1, 0x41)
	binding, access, successor := testRecoveryBinding(t)
	a, err := SealPluginRecovery(key, binding, access, successor)
	if err != nil {
		t.Fatal(err)
	}
	b, err := SealPluginRecovery(key, binding, access, successor)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(a.Ciphertext, b.Ciphertext) {
		t.Fatal("two seals of one result are identical: the nonce is not fresh")
	}
}

func TestRecoveryKeyIsRedacted(t *testing.T) {
	key := testRecoveryKey(t, 7, 0x41)
	secretHex := hex.EncodeToString(bytes.Repeat([]byte{0x41}, RecoveryKeyBytes))
	for _, rendered := range []string{fmt.Sprint(key), fmt.Sprintf("%#v", key), fmt.Sprintf("%+v", key), key.Check()} {
		if strings.Contains(rendered, secretHex) || strings.Contains(rendered, strings.Repeat("A", RecoveryKeyBytes)) {
			t.Fatalf("rendering exposed the key: %q", rendered)
		}
	}
	if _, err := NewRecoveryKey(0, bytes.Repeat([]byte{1}, RecoveryKeyBytes)); err == nil {
		t.Error("version 0 accepted")
	}
	if _, err := NewRecoveryKey(1, []byte("short")); err == nil {
		t.Error("short key accepted")
	}
}

func writeKeyFile(t *testing.T, dir, body string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, "recovery.keys")
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func keyLine(version int, fill byte) string {
	return fmt.Sprintf("%d %s\n", version, hex.EncodeToString(bytes.Repeat([]byte{fill}, RecoveryKeyBytes)))
}

func TestRecoveryKeyFileSealsWithTheNewestVersionAndOpensRetainedOnes(t *testing.T) {
	dir := t.TempDir()
	path := writeKeyFile(t, dir, "# retained for 24 hours after rotation\n"+keyLine(1, 0x11)+"\n"+keyLine(2, 0x22), 0o600)
	keys, err := LoadRecoveryKeyFile(path)
	if err != nil {
		t.Fatalf("LoadRecoveryKeyFile: %v", err)
	}
	current, err := keys.Current()
	if err != nil || current.Version() != 2 {
		t.Fatalf("Current = %d, %v; want version 2", current.Version(), err)
	}
	old, err := keys.Version(1)
	if err != nil || old.Check() != testRecoveryKey(t, 1, 0x11).Check() {
		t.Fatalf("Version(1) = %v, want the retained key", err)
	}
	if _, err := keys.Version(9); !errors.Is(err, ErrRecoveryKeyUnavailable) {
		t.Fatalf("Version(9) = %v, want ErrRecoveryKeyUnavailable", err)
	}

	// The file is reread on use, so a rotation needs no restart and a file
	// that disappears is a temporary failure, never a different answer.
	writeKeyFile(t, dir, keyLine(2, 0x22)+keyLine(3, 0x33), 0o600)
	if current, err := keys.Current(); err != nil || current.Version() != 3 {
		t.Fatalf("Current after rotation = %d, %v; want version 3", current.Version(), err)
	}
	if _, err := keys.Version(1); !errors.Is(err, ErrRecoveryKeyUnavailable) {
		t.Fatalf("Version(1) after removal = %v, want ErrRecoveryKeyUnavailable", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := keys.Current(); !errors.Is(err, ErrRecoveryKeyUnavailable) {
		t.Fatalf("Current with the file gone = %v, want ErrRecoveryKeyUnavailable", err)
	}
}

func TestLoadRecoveryKeyFileRefusesMalformedOrExposedFiles(t *testing.T) {
	for name, body := range map[string]string{
		"empty":             "",
		"only comments":     "# nothing\n",
		"short key":         "1 abcd\n",
		"not hex":           "1 " + strings.Repeat("zz", RecoveryKeyBytes) + "\n",
		"zero version":      keyLine(0, 0x11),
		"negative version":  "-1 " + hex.EncodeToString(bytes.Repeat([]byte{1}, RecoveryKeyBytes)) + "\n",
		"duplicate version": keyLine(1, 0x11) + keyLine(1, 0x22),
		"extra field":       strings.TrimSuffix(keyLine(1, 0x11), "\n") + " extra\n",
		"missing key":       "1\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeKeyFile(t, t.TempDir(), body, 0o600)
			_, err := LoadRecoveryKeyFile(path)
			if err == nil {
				t.Fatal("malformed key file accepted")
			}
			if strings.Contains(err.Error(), "1111") || strings.Contains(err.Error(), "2222") {
				t.Fatalf("error echoes key material: %v", err)
			}
		})
	}
	t.Run("missing file", func(t *testing.T) {
		if _, err := LoadRecoveryKeyFile(filepath.Join(t.TempDir(), "absent")); err == nil {
			t.Fatal("missing key file accepted")
		}
	})
	t.Run("relative path", func(t *testing.T) {
		if _, err := LoadRecoveryKeyFile("recovery.keys"); err == nil {
			t.Fatal("relative key file path accepted")
		}
	})
	if runtime.GOOS != "windows" {
		t.Run("readable by others", func(t *testing.T) {
			path := writeKeyFile(t, t.TempDir(), keyLine(1, 0x11), 0o644)
			if _, err := LoadRecoveryKeyFile(path); err == nil {
				t.Fatal("group/world-readable key file accepted")
			}
		})
	}
}
