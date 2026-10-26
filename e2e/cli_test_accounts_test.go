package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// testAccountsJSON mirrors cmd/flip/test_accounts.go's stdout contract.
type testAccountsJSON struct {
	Accounts []struct {
		UserID   string `json:"user_id"`
		Email    string `json:"email"`
		Password string `json:"password"`
	} `json:"accounts"`
}

func createTestAccounts(t *testing.T, w *harness.Workdir, count string) (testAccountsJSON, string) {
	t.Helper()
	res := w.MustRun(t, "", 0, "accounts", "create-test", "--count", count)
	dec := json.NewDecoder(strings.NewReader(res.Stdout))
	dec.DisallowUnknownFields()
	var got testAccountsJSON
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("decode create-test stdout: %v\nstdout: %s", err, res.Stdout)
	}
	return got, res.Stderr
}

// TestAccountsCreateTestProvisionsPaidAccountsAndRotatesThem: a test Account
// signs in with the printed password, its first Character is paid with no
// Free allowance, and a rerun beside the running server closes every
// credential the earlier password produced.
func TestAccountsCreateTestProvisionsPaidAccountsAndRotatesThem(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	first, summary := createTestAccounts(t, w, "2")
	if len(first.Accounts) != 2 || first.Accounts[0].Email != "flip-test-01@example.com" ||
		first.Accounts[1].Email != "flip-test-02@example.com" || !strings.Contains(summary, "2 test Accounts created, 0 rotated") {
		t.Fatalf("create-test = %+v, stderr %q", first, summary)
	}
	if strings.Contains(summary, first.Accounts[0].Password) {
		t.Errorf("stderr carries a password: %q", summary)
	}

	var listed map[string][]map[string]any
	if err := json.Unmarshal([]byte(w.MustRun(t, "", 0, "accounts", "list", "--json").Stdout), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed["users"]) != 2 {
		t.Fatalf("listed = %+v, want the two test Accounts", listed)
	}
	for _, u := range listed["users"] {
		if u["live_mode"] != false || u["status"] != "active" {
			t.Errorf("listed test Account = %+v, want active and live_mode false", u)
		}
	}

	proc := w.StartWeb(t, nil)
	account := first.Accounts[0]
	browser := followingWebClient(t)
	if resp := e2eLoginClient(t, browser, proc.BaseURL, account.Email, account.Password); resp.StatusCode != http.StatusOK {
		t.Fatalf("login with the printed password = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	token := issuePluginBearerFrom(t, proc, browser, pluginBearerRequest{email: account.Email, password: account.Password})
	status, body := detectAsPlugin(t, proc, token, e2eDetectionBody("387000000", "", "member"))
	if status != http.StatusOK {
		t.Fatalf("detect = %d: %s", status, body)
	}
	var detected struct {
		Outcome   string `json:"outcome"`
		Character struct {
			AccessDecision struct {
				State string `json:"state"`
			} `json:"access_decision"`
			Allowance *json.RawMessage `json:"allowance"`
			SlotKind  string           `json:"slot_kind"`
		} `json:"character"`
	}
	if err := json.Unmarshal([]byte(body), &detected); err != nil {
		t.Fatal(err)
	}
	if detected.Outcome != "assigned" || detected.Character.AccessDecision.State != "paid" ||
		detected.Character.Allowance != nil || detected.Character.SlotKind != "purchased" {
		t.Fatalf("detection = %s, want assigned, paid, purchased, no allowance", body)
	}

	rotated, summary := createTestAccounts(t, w, "1")
	if len(rotated.Accounts) != 1 || rotated.Accounts[0].UserID != account.UserID ||
		rotated.Accounts[0].Password == account.Password || !strings.Contains(summary, "0 test Accounts created, 1 rotated") {
		t.Fatalf("rerun = %+v, stderr %q, want %s rotated", rotated, summary, account.UserID)
	}
	if resp := e2eLoginClient(t, independentWebClient(t), proc.BaseURL, account.Email, account.Password); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("login with the rotated-out password = %d, want 401", resp.StatusCode)
	} else {
		readAndClose(t, resp)
	}
	if resp, err := browser.Get(proc.BaseURL + "/api/me"); err != nil {
		t.Fatal(err)
	} else if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("earlier Browser session /api/me = %d: %s, want 401", resp.StatusCode, body)
	}
	if status, body := detectAsPlugin(t, proc, token, e2eDetectionBody("387000000", "", "member")); status != http.StatusUnauthorized {
		t.Errorf("earlier Plugin token detect = %d: %s, want 401", status, body)
	}
	if resp := e2eLoginClient(t, independentWebClient(t), proc.BaseURL, account.Email, rotated.Accounts[0].Password); resp.StatusCode != http.StatusOK {
		t.Errorf("login with the new password = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
}

// TestAccountsCreateTestRefusesALiveAccountsAddress: the command never
// replaces the credential of an Account a person registered, and prints no
// credentials when it stops, even for the Accounts it provisioned first.
func TestAccountsCreateTestRefusesALiveAccountsAddress(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	const owner = "e2000000-0000-4000-8000-0000000090f1"
	seedLoginFixture(t, w, owner, "flip-test-02@example.com", "active", true)

	res := w.RunRaw(t, "", 0, "accounts", "create-test", "--count", "2")
	if res.ExitCode == 0 || res.Stdout != "" || !strings.Contains(res.Stderr, "flip-test-02@example.com") ||
		!strings.Contains(res.Stderr, "not a test Account") {
		t.Fatalf("create-test over a live Account: exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}
	modes := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(w.MustRun(t, "", 0, "accounts", "list").Stdout), "\n") {
		fields := strings.Fields(line)
		modes[fields[1]] = fields[len(fields)-1]
	}
	if modes["flip-test-01@example.com"] != "test" || modes["flip-test-02@example.com"] != "live" {
		t.Errorf("accounts list modes = %v, want 01 test and 02 live", modes)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var hash string
	if err := db.QueryRow(`SELECT password_hash FROM password_credentials WHERE user_id = ?`, owner).Scan(&hash); err != nil || hash != loginFixtureHash {
		t.Errorf("live Account credential = %q, %v, want it unchanged", hash, err)
	}
}
