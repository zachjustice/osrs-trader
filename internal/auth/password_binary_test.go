package auth_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise go build rather than the test binary: even when this test runs under
// -race, a shipped binary must never write a cheap test-mode password credential.
func TestBuiltBinaryUsesProductionPasswordProfile(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "password-profile")
	build := exec.Command("go", "build", "-o", binary, "./testdata/password-profile")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build password-profile: %v\n%s", err, output)
	}

	hash, err := exec.Command(binary).CombinedOutput()
	if err != nil {
		t.Fatalf("run password-profile: %v\n%s", err, hash)
	}
	if !strings.HasPrefix(string(hash), "$argon2id$v=19$m=65536,t=3,p=1$") {
		t.Fatalf("built binary did not use the production current profile: %s", hash)
	}
}
