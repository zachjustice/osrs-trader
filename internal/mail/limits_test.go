package mail

import (
	"bytes"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func testHashKey() []byte {
	return bytes.Repeat([]byte{0x42}, 32)
}

func TestLimitersAllowThreePerRollingHourByAddress(t *testing.T) {
	l := NewLimiters(testHashKey())
	addr := netip.MustParseAddr("203.0.113.7")
	now := time.Unix(0, 0)

	for i := 0; i < 3; i++ {
		if res := l.ByAddr.Take(addr.String(), now); !res.Allowed {
			t.Fatalf("attempt %d denied, want allowed (burst=3)", i)
		}
	}
	res := l.ByAddr.Take(addr.String(), now)
	if res.Allowed {
		t.Fatal("4th immediate attempt allowed, want denied")
	}
	if res.RetryAfter <= 0 {
		t.Errorf("RetryAfter = %v, want > 0", res.RetryAfter)
	}
}

func TestLimitersRefillOverAnHour(t *testing.T) {
	l := NewLimiters(testHashKey())
	addr := netip.MustParseAddr("203.0.113.7")
	now := time.Unix(0, 0)
	for i := 0; i < 3; i++ {
		l.ByAddr.Take(addr.String(), now)
	}
	if l.ByAddr.Take(addr.String(), now).Allowed {
		t.Fatal("burst exhausted, expected denial")
	}
	later := now.Add(time.Hour / 3)
	if !l.ByAddr.Take(addr.String(), later).Allowed {
		t.Error("attempt after one refill interval denied, want allowed")
	}
}

// TestLimitersGateIndependentlyByAddressAndEmail proves the two gates are
// independent registries: exhausting one must not affect the other, and
// both dimensions must independently admit an attempt.
func TestLimitersGateIndependentlyByAddressAndEmail(t *testing.T) {
	l := NewLimiters(testHashKey())
	now := time.Unix(0, 0)
	addr := netip.MustParseAddr("203.0.113.7")
	emailKey := l.EmailKey("user@example.com")

	for i := 0; i < 3; i++ {
		l.ByAddr.Take(addr.String(), now)
	}
	if l.ByAddr.Take(addr.String(), now).Allowed {
		t.Fatal("address gate should be exhausted")
	}
	// A different address is unaffected.
	otherAddr := netip.MustParseAddr("198.51.100.9")
	if !l.ByAddr.Take(otherAddr.String(), now).Allowed {
		t.Error("a different address was denied by an unrelated address's exhaustion")
	}
	// The email gate is a wholly separate registry: exhausting the address
	// gate must not have consumed any of its budget.
	for i := 0; i < 3; i++ {
		if !l.ByEmail.Take(emailKey, now).Allowed {
			t.Fatalf("email attempt %d denied, want allowed (independent registry)", i)
		}
	}
}

// TestEmailKeyNeverRetainsTheRawAddress proves EmailKey derives an
// unlinkable identity: the same input always maps to the same key (so the
// registry can still rate-limit consistently), the key never contains the
// raw address, and a different HMAC key or a different address produces a
// different key.
func TestEmailKeyNeverRetainsTheRawAddress(t *testing.T) {
	l1 := NewLimiters(testHashKey())
	l2 := NewLimiters(bytes.Repeat([]byte{0x99}, 32))

	const raw = "someone@example.com"
	k1a := l1.EmailKey(raw)
	k1b := l1.EmailKey(raw)
	if k1a != k1b {
		t.Errorf("EmailKey not deterministic: %q != %q", k1a, k1b)
	}
	if k1a == raw {
		t.Error("EmailKey returned the raw address unchanged")
	}
	if strings.Contains(k1a, "example.com") || strings.Contains(k1a, "someone") {
		t.Errorf("EmailKey %q leaks a recognizable substring of the raw address", k1a)
	}

	k2 := l2.EmailKey(raw)
	if k1a == k2 {
		t.Error("two different hash keys produced the same EmailKey")
	}

	if l1.EmailKey("different@example.com") == k1a {
		t.Error("two different addresses produced the same EmailKey")
	}
}

func TestLimitersRegistriesAreBounded(t *testing.T) {
	l := NewLimiters(testHashKey())
	now := time.Unix(0, 0)
	for i := 0; i < 5; i++ {
		addr := netip.AddrFrom4([4]byte{10, 0, 0, byte(i)})
		l.ByAddr.Take(addr.String(), now)
		l.ByEmail.Take(l.EmailKey(addr.String()), now)
	}
	if l.ByAddr.Len() != 5 {
		t.Errorf("ByAddr.Len() = %d, want 5", l.ByAddr.Len())
	}
	if l.ByEmail.Len() != 5 {
		t.Errorf("ByEmail.Len() = %d, want 5", l.ByEmail.Len())
	}
}
