package auth

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestNewUserIDReturnsUUIDv4(t *testing.T) {
	got, err := NewUserID()
	if err != nil {
		t.Fatalf("NewUserID: %v", err)
	}
	id, err := uuid.Parse(string(got))
	if err != nil {
		t.Fatalf("parse UserID %q: %v", got, err)
	}
	if id.Version() != 4 {
		t.Errorf("UserID version = %d, want 4", id.Version())
	}
}

func TestNewUserIDHidesEntropySourceError(t *testing.T) {
	orig := newRandomUUID
	newRandomUUID = func() (uuid.UUID, error) {
		return uuid.Nil, errors.New("entropy device unavailable")
	}
	t.Cleanup(func() { newRandomUUID = orig })

	got, err := NewUserID()
	if got != "" {
		t.Errorf("UserID = %q after entropy failure, want empty", got)
	}
	var generationErr *UserIDGenerationError
	if !errors.As(err, &generationErr) {
		t.Fatalf("expected *UserIDGenerationError, got %T: %v", err, err)
	}
	if strings.Contains(err.Error(), "entropy device unavailable") {
		t.Errorf("user ID error leaked entropy-source text: %q", err)
	}
}
