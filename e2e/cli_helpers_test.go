package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// contains, readFile and decodeJSON are tiny local conveniences shared by the
// cli_*_test.go files in this package -- kept here rather than in harness/
// since they're one-liners specific to how these tests read CLI output, not
// reusable harness API surface.
func contains(s, substr string) bool {
	return strings.Contains(s, substr)
}

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

// decodeJSON is a decode-or-fail helper for the commands that emit JSON.
func decodeJSON[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decode JSON: %v\nbody: %s", err, body)
	}
	return v
}

// callerOwners maps every Browser client a login signed in, and every Plugin
// bearer token a Connect issued, to the Account it acts for.
var callerOwners sync.Map

// noteLoginOwner records the Account a successful login response names for
// client, leaving the response body readable by the caller.
func noteLoginOwner(client *http.Client, resp *http.Response) {
	if resp.StatusCode != http.StatusOK {
		return
	}
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	var body struct {
		User struct {
			UserID string `json:"user_id"`
		} `json:"user"`
	}
	if err == nil && json.Unmarshal(raw, &body) == nil && body.User.UserID != "" {
		callerOwners.Store(client, body.User.UserID)
	}
}

// ownCharacterPath is a Portfolio route under the seeded Character
// (harness.SeedCharacter) of the Account caller -- a signed-in Browser client
// or a Plugin bearer token -- acts for.
func ownCharacterPath(t *testing.T, caller any, suffix string) string {
	t.Helper()
	owner, ok := callerOwners.Load(caller)
	if !ok {
		t.Fatalf("ownCharacterPath: %T was never signed in or connected", caller)
	}
	return harness.CharacterPath(owner.(string), suffix)
}
