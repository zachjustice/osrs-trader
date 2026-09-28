package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestAuthorizationCodeIsOpaqueAndNotSerializable(t *testing.T) {
	code, err := NewAuthorizationCode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseAuthorizationCode(string(code)); err != nil {
		t.Fatalf("generated code rejected: %v", err)
	}
	if fmt.Sprint(code) == string(code) || fmt.Sprintf("%#v", code) == string(code) {
		t.Fatal("formatting exposed authorization code")
	}
	if _, err := json.Marshal(code); !errors.Is(err, ErrSecretNotSerializable) {
		t.Fatalf("JSON marshaling = %v", err)
	}
	if string(code.Hash()) == string(code) {
		t.Fatal("hash equals plaintext")
	}
}
