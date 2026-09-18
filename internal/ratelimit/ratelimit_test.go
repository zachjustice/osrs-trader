package ratelimit

import (
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func testConfig() Config {
	return Config{
		Rate:    rate.Every(12 * time.Second), // 5/minute
		Burst:   5,
		IdleTTL: time.Minute,
		MaxKeys: 3,
	}
}

func TestTakeAllowsUpToBurstThenDenies(t *testing.T) {
	reg := NewRegistry(testConfig())
	now := time.Unix(0, 0)

	for i := 0; i < 5; i++ {
		res := reg.Take("k1", now)
		if !res.Allowed {
			t.Fatalf("event %d denied, want allowed (burst=5)", i)
		}
	}
	res := reg.Take("k1", now)
	if res.Allowed {
		t.Fatal("6th immediate event allowed, want denied (burst exhausted)")
	}
	if res.RetryAfter <= 0 {
		t.Errorf("RetryAfter = %v, want > 0", res.RetryAfter)
	}
}

func TestTakeRefillsOverTime(t *testing.T) {
	reg := NewRegistry(testConfig())
	now := time.Unix(0, 0)
	for i := 0; i < 5; i++ {
		if !reg.Take("k1", now).Allowed {
			t.Fatalf("event %d denied", i)
		}
	}
	if reg.Take("k1", now).Allowed {
		t.Fatal("burst exhausted, expected denial")
	}
	later := now.Add(12 * time.Second)
	if !reg.Take("k1", later).Allowed {
		t.Error("event 12s later denied, want allowed (one token refilled)")
	}
}

func TestTakeKeysAreIndependent(t *testing.T) {
	reg := NewRegistry(testConfig())
	now := time.Unix(0, 0)
	for i := 0; i < 5; i++ {
		if !reg.Take("k1", now).Allowed {
			t.Fatalf("k1 event %d denied", i)
		}
	}
	if reg.Take("k1", now).Allowed {
		t.Fatal("k1 burst exhausted, expected denial")
	}
	if !reg.Take("k2", now).Allowed {
		t.Error("k2's first event denied, want allowed (independent bucket)")
	}
}

func TestTakeEvictsIdleEntries(t *testing.T) {
	reg := NewRegistry(testConfig())
	now := time.Unix(0, 0)
	reg.Take("k1", now)
	if reg.Len() != 1 {
		t.Fatalf("Len = %d, want 1", reg.Len())
	}
	later := now.Add(2 * time.Minute) // > IdleTTL
	reg.Take("k2", later)
	if reg.Len() != 1 {
		t.Errorf("Len after idle eviction = %d, want 1 (k1 evicted, only k2 remains)", reg.Len())
	}
}

func TestTakeBoundsRegistrySize(t *testing.T) {
	reg := NewRegistry(testConfig()) // MaxKeys: 3
	now := time.Unix(0, 0)
	for _, k := range []string{"k1", "k2", "k3"} {
		if !reg.Take(k, now).Allowed {
			t.Fatalf("first event for %s denied", k)
		}
	}
	if reg.Len() != 3 {
		t.Fatalf("Len = %d, want 3", reg.Len())
	}
	res := reg.Take("k4", now)
	if res.Allowed {
		t.Error("a 4th distinct key was admitted a limiter past MaxKeys, want denied (fail closed)")
	}
	if reg.Len() != 3 {
		t.Errorf("Len after refused 4th key = %d, want still 3", reg.Len())
	}
	// The three existing keys are unaffected by the refused fourth.
	if !reg.Take("k1", now.Add(12*time.Second)).Allowed {
		t.Error("k1's refilled event denied after an unrelated key was refused")
	}
}

func TestTakeDeniedDoesNotConsumeFutureCapacity(t *testing.T) {
	reg := NewRegistry(testConfig())
	now := time.Unix(0, 0)
	for i := 0; i < 5; i++ {
		reg.Take("k1", now)
	}
	// Deny several times in a row at the same instant.
	for i := 0; i < 3; i++ {
		if reg.Take("k1", now).Allowed {
			t.Fatalf("event unexpectedly allowed while bucket is empty (i=%d)", i)
		}
	}
	// A denied Take must not have permanently reserved a token that would
	// otherwise have refilled at 12s.
	later := now.Add(12 * time.Second)
	if !reg.Take("k1", later).Allowed {
		t.Error("refill at 12s denied; a prior refusal must not have consumed the reservation")
	}
}
