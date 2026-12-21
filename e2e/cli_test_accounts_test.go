package e2e

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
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

var testAccountAddress = regexp.MustCompile(`^flip-test-[a-z2-7]{6}@example\.com$`)

// TestAccountsCreateTestProvisionsPaidAccountsAndRotatesThem: a Test Account
// signs in with the printed password, its first Character is paid with no
// Free allowance, and a rerun beside the running server rotates every active
// Test Account, whatever --count asks for, closing every credential the
// earlier password produced.
func TestAccountsCreateTestProvisionsPaidAccountsAndRotatesThem(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	first, summary := createTestAccounts(t, w, "2")
	if len(first.Accounts) != 2 || !testAccountAddress.MatchString(first.Accounts[0].Email) ||
		!testAccountAddress.MatchString(first.Accounts[1].Email) || first.Accounts[0].Email == first.Accounts[1].Email ||
		!strings.Contains(summary, "2 Test Accounts created, 0 rotated") {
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
	if len(rotated.Accounts) != 2 || rotated.Accounts[0].UserID != account.UserID ||
		rotated.Accounts[1].UserID != first.Accounts[1].UserID || rotated.Accounts[0].Password == account.Password ||
		!strings.Contains(summary, "0 Test Accounts created, 2 rotated") {
		t.Fatalf("rerun = %+v, stderr %q, want both Accounts rotated in their first order", rotated, summary)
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

// TestAccountsCreateTestLeavesAPersonsAccountAlone: the command selects Test
// Accounts by live_mode, so a person's Account, even at an address shaped like
// a Test Account's, keeps its credential across runs and never reaches stdout.
func TestAccountsCreateTestLeavesAPersonsAccountAlone(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	const owner = "e2000000-0000-4000-8000-0000000090f1"
	const ownerEmail = "flip-test-01@example.com"
	seedLoginFixture(t, w, owner, ownerEmail, "active", true)

	for _, count := range []string{"2", "3"} {
		got, _ := createTestAccounts(t, w, count)
		for _, a := range got.Accounts {
			if a.UserID == owner || a.Email == ownerEmail {
				t.Fatalf("create-test --count %s printed the person's Account: %+v", count, got)
			}
		}
	}
	modes := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(w.MustRun(t, "", 0, "accounts", "list").Stdout), "\n") {
		fields := strings.Fields(line)
		modes[fields[0]] = fields[len(fields)-1]
	}
	if len(modes) != 4 || modes[owner] != "live" {
		t.Errorf("accounts list modes = %v, want the person's Account live beside three Test Accounts", modes)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var hash string
	if err := db.QueryRow(`SELECT password_hash FROM password_credentials WHERE user_id = ?`, owner).Scan(&hash); err != nil || hash != loginFixtureHash {
		t.Errorf("person's credential = %q, %v, want it unchanged", hash, err)
	}
}

// TestAccountsDeletePreviewShowsATestAccountsGrantedSlot: the preview names
// the granted slot and promises no Subscription cancellation it will not make.
func TestAccountsDeletePreviewShowsATestAccountsGrantedSlot(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	created, _ := createTestAccounts(t, w, "1")
	got := w.MustRun(t, "", 0, "accounts", "delete", "--user", created.Accounts[0].UserID).Stdout
	if !strings.Contains(got, "Paid access:   1 granted Character slot(s), no Subscription; deletion ends it.") ||
		strings.Contains(got, "period ends") || strings.Contains(got, "cancels the Subscription") {
		t.Errorf("preview = %s, want the granted slot and no Subscription to cancel", got)
	}
}
