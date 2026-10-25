package e2e

// The operator Account deletion journey against the compiled `flip` binary:
// two Accounts with paid Subscriptions in the fake Stripe, live Browser and
// Plugin credentials and a full trading record, served by `flip web`, then
// erased with `flip accounts delete` while the server is stopped. A
// pre-deletion copy of the journal stands in for a backup, and
// `flip accounts deletion-ledger apply` prepares it for serving.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	delUserA  = "d3750000-0000-4000-8000-00000000000a"
	delUserB  = "d3750000-0000-4000-8000-00000000000b"
	delEmailA = "deleted-a@example.com"
	delEmailB = "kept-b@example.com"
)

// fakeStripe is a running cmd/fakestripe process and its control API.
type fakeStripe struct {
	t   *testing.T
	url string
}

func startFakeStripe(t *testing.T, webhook, certFile string) *fakeStripe {
	t.Helper()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "fakestripe")
	build := exec.Command("go", "build", "-o", bin, "./cmd/fakestripe")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fakestripe: %v\n%s", err, out)
	}
	addr := harness.FreeLoopbackAddr(t)
	cmd := exec.Command(bin, "-addr", addr, "-webhook", webhook, "-cert", certFile)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	f := &fakeStripe{t: t, url: "http://" + addr}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if resp, err := http.Get(f.url + "/_fake/state"); err == nil {
			resp.Body.Close()
			return f
		}
		if time.Now().After(deadline) {
			t.Fatal("fake Stripe never answered")
		}
	}
}

func (f *fakeStripe) post(path, body string) {
	f.t.Helper()
	resp, err := http.Post(f.url+path, "application/json", strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	if raw := readAndClose(f.t, resp); resp.StatusCode != http.StatusOK {
		f.t.Fatalf("fake %s: %d %s", path, resp.StatusCode, raw)
	}
}

type fakeStripeState struct {
	Sessions []struct {
		ID       string `json:"id"`
		Customer string `json:"customer"`
	} `json:"sessions"`
	Subscriptions []struct {
		ID       string `json:"id"`
		Customer string `json:"customer"`
		Status   string `json:"status"`
	} `json:"subscriptions"`
}

func (f *fakeStripe) state() fakeStripeState {
	f.t.Helper()
	resp, err := http.Get(f.url + "/_fake/state")
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	var s fakeStripeState
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *fakeStripe) subscriptionStatus(customer string) string {
	f.t.Helper()
	for _, s := range f.state().Subscriptions {
		if s.Customer == customer {
			return s.Status
		}
	}
	f.t.Fatalf("no Subscription for %s", customer)
	return ""
}

func (f *fakeStripe) deliveries() []struct {
	EventID string `json:"event_id"`
	Status  int    `json:"status"`
} {
	f.t.Helper()
	resp, err := http.Get(f.url + "/_fake/deliveries")
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	var got []struct {
		EventID string `json:"event_id"`
		Status  int    `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		f.t.Fatal(err)
	}
	return got
}

// seedDeletionAccount gives userID a verified login, one Character with a
// Primary and a free slot, Personal preferences, and a Portfolio record:
// a Recommendation with its Suggestion and Decision, an Offer with its raw
// Observation, an override and a notified fill.
func seedDeletionAccount(t *testing.T, w *harness.Workdir, userID, email, role string) string {
	t.Helper()
	w.SeedUsers(t, []harness.User{{UserID: userID, Email: email, DisplayName: "Fixture " + email, Status: "active", Role: role, CreatedAtMs: 1_700_000_000_000, UpdatedAtMs: 1_700_000_000_000}})
	w.SeedPasswordCredential(t, userID, loginFixtureHash, 1_700_000_000_000)
	character := userID[:len(userID)-4] + "c1" + userID[len(userID)-2:]
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	for _, stmt := range []string{
		`UPDATE users SET email_verified_at_ms=1700000000000 WHERE user_id=?1`,
		`INSERT INTO characters(character_id,user_id,account_hash,display_name,membership,linked_at_ms) VALUES(?2,?1,abs(random()) % 1000000 + 1,'Char '||substr(?1,-1),'unknown',1)`,
		`INSERT INTO primary_characters(user_id,character_id) VALUES(?1,?2)`,
		`INSERT INTO character_slots(slot_id,user_id,kind,created_at_ms) VALUES(?1||'-free',?1,'free',1)`,
		`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms) VALUES(?1||'-assign',?1,?1||'-free',?2,1)`,
		`INSERT INTO user_preferences(user_id,version,default_horizon_minutes,members,blacklist_ids_json,min_profit_per_slot,min_net_margin,display_json,notifications_json,updated_at_ms)
			VALUES(?1,1,480,1,'[]',0,0,'{}','{}',1)`,
		`INSERT INTO recommendations(user_id,character_id,created_at_ms,source,git_sha,semantics,config_json) VALUES(?1,?2,10,'cli','sha',1,'{}')`,
		`INSERT INTO suggestions(user_id,character_id,recommendation_id,item_id,name,buy_price,sell_price,qty,net_unit,e_profit,p_buy,p_sell,q,horizon_hours)
			SELECT ?1,?2,recommendation_id,560,'Death rune',100,110,10,5,50,0.5,0.5,1,8 FROM recommendations WHERE user_id=?1`,
		`INSERT INTO ge_offers(user_id,character_id,uuid,item_id,item_name,is_buy,price,qty_filled,qty_total,state,imported_at_ms)
			VALUES(?1,?2,'offer',560,'Death rune',1,100,10,10,'BOUGHT',20)`,
		`INSERT INTO ge_offer_observations(user_id,character_id,event_id,offer_uuid,offer_seq,observed_at_ms,qty_filled,state,kind,received_at_ms)
			VALUES(?1,?2,'event','offer',0,20,10,'BOUGHT','snapshot',21)`,
		`INSERT INTO decisions(user_id,character_id,decided_at_ms,recommendation_id,item_id,action,buy,sell,qty,net_unit,offer_uuid,decision_id)
			SELECT ?1,?2,15,recommendation_id,560,'accept',100,110,10,5,'offer','decision' FROM recommendations WHERE user_id=?1`,
		`INSERT INTO flip_overrides(user_id,character_id,uuid,override,updated_at_ms) VALUES(?1,?2,'offer','not_flip',30)`,
		`INSERT INTO notified_fills(user_id,character_id,uuid,notified_at_ms) VALUES(?1,?2,'offer',30)`,
	} {
		if _, err := db.Exec(stmt, userID, character); err != nil {
			t.Fatalf("seed %s: %s: %v", userID, stmt, err)
		}
	}
	return character
}

// journalDump renders every row of every journal table, or only the rows
// naming owner in tables with a user_id column.
func journalDump(t *testing.T, path, owner string) string {
	t.Helper()
	db := harness.OpenJournalDBAsIs(t, path)
	defer db.Close()
	var tables []string
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	var b strings.Builder
	for _, table := range tables {
		query := `SELECT * FROM ` + table
		if owner != "" {
			var n int
			if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name='user_id'`, table).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				continue
			}
			query += ` WHERE user_id='` + owner + `'`
		}
		fmt.Fprintf(&b, "%s:%s\n", table, dumpQuery(t, db, query+` ORDER BY 1`))
	}
	return b.String()
}

func dumpQuery(t *testing.T, db *sql.DB, query string) string {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out []string
	for rows.Next() {
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimSpace(fmt.Sprintln(values...)))
	}
	return strings.Join(out, "|")
}

func journalQuery(t *testing.T, path, query string) string {
	t.Helper()
	db := harness.OpenJournalDBAsIs(t, path)
	defer db.Close()
	return dumpQuery(t, db, query)
}

func journalInt(t *testing.T, path, query string, args ...any) int {
	t.Helper()
	db := harness.OpenJournalDBAsIs(t, path)
	defer db.Close()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func journalExec(t *testing.T, path, stmt string) {
	t.Helper()
	db := harness.OpenJournalDBAsIs(t, path)
	defer db.Close()
	if _, err := db.Exec(stmt); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func meStatus(t *testing.T, client *http.Client, baseURL string) int {
	t.Helper()
	resp, err := client.Get(baseURL + "/api/me")
	if err != nil {
		t.Fatal(err)
	}
	readAndClose(t, resp)
	return resp.StatusCode
}

func TestCompiledAccountDeletionPreviewRequiresCurrentExistingJournal(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	run := func() harness.Result {
		t.Helper()
		return w.RunRawEnv(t, nil, "", 0, "accounts", "delete", "--user", delUserA)
	}
	if got := run(); got.ExitCode == 0 {
		t.Fatalf("preview created a missing journal: %s", got.Stdout)
	}
	if _, err := os.Stat(w.JournalPath()); !os.IsNotExist(err) {
		t.Fatalf("preview changed a missing journal: %v", err)
	}
	seedDeletionAccount(t, w, delUserA, delEmailA, "user")
	journalExec(t, w.JournalPath(), `PRAGMA user_version=34`)
	mode := journalQuery(t, w.JournalPath(), `PRAGMA journal_mode`)
	if got := run(); got.ExitCode == 0 || !strings.Contains(got.Stdout+got.Stderr, "has version 34") {
		t.Fatalf("preview of older journal: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}
	if got := journalQuery(t, w.JournalPath(), `PRAGMA user_version`); got != "34" {
		t.Fatalf("preview upgraded journal to version %s", got)
	}
	if got := journalQuery(t, w.JournalPath(), `PRAGMA journal_mode`); got != mode {
		t.Fatalf("preview changed journal mode from %s to %s", mode, got)
	}
	if backups, err := filepath.Glob(w.JournalPath() + ".v*-pre-v*"); err != nil || len(backups) != 0 {
		t.Fatalf("preview wrote upgrade backups: %v %v", backups, err)
	}
}

func TestCompiledAccountDeletionPreviewLeavesCheckpointedJournalAlone(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedDeletionAccount(t, w, delUserA, delEmailA, "user")
	path := w.JournalPath()
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); !os.IsNotExist(err) {
			t.Fatalf("fixture has %s sidecar: %v", suffix, err)
		}
	}
	got := w.RunRawEnv(t, nil, "", 0, "accounts", "delete", "--user", delUserA)
	if got.ExitCode != 0 || !strings.Contains(got.Stdout, delEmailA) {
		t.Fatalf("preview: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); !os.IsNotExist(err) {
			t.Errorf("preview created %s sidecar: %v", suffix, err)
		}
	}
}

func TestCompiledAccountDeletionPreviewReadsPendingWAL(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedDeletionAccount(t, w, delUserA, delEmailA, "user")
	path := w.JournalPath()
	db := harness.OpenJournalDBAsIs(t, path)
	defer db.Close()
	if _, err := db.Exec(`UPDATE users SET display_name='Pending WAL name' WHERE user_id=?`, delUserA); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("fixture has no pending WAL: %v", err)
	}
	got := w.RunRawEnv(t, nil, "", 0, "accounts", "delete", "--user", delUserA)
	if got.ExitCode != 0 || !strings.Contains(got.Stdout, "Pending WAL name") {
		t.Fatalf("preview missed pending WAL: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}
}

func TestCompiledAccountDeletionPreviewEscapesHashInJournalPath(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedDeletionAccount(t, w, delUserA, delEmailA, "user")
	path := filepath.Join(filepath.Dir(w.JournalPath()), "journal#archive.db")
	if err := os.Rename(w.JournalPath(), path); err != nil {
		t.Fatal(err)
	}
	w.WriteConfig(t, harness.Config{JournalPath: &path})
	got := w.RunRawEnv(t, nil, "", 0, "accounts", "delete", "--user", delUserA)
	if got.ExitCode != 0 || !strings.Contains(got.Stdout, delEmailA) {
		t.Fatalf("preview of hash path: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}
	if _, err := os.Stat(w.JournalPath()); !os.IsNotExist(err) {
		t.Fatalf("preview created another journal: %v", err)
	}
}

func TestCompiledAccountDeletionErasesOneAccountAndSurvivesRestore(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	certDir := t.TempDir()
	certFile, keyFile := harness.WriteSelfSignedCert(t, certDir, "127.0.0.1")
	addr := harness.FreeLoopbackAddr(t)
	stripe := startFakeStripe(t, "https://"+addr+"/api/billing/stripe-webhook", certFile)
	start := time.Now().Unix()
	clock := harness.NewMutableClock(t, w, float64(start))
	env := map[string]string{
		"FLIP_WEB_TLS_CERT_FILE":     certFile,
		"FLIP_WEB_TLS_KEY_FILE":      keyFile,
		"FLIP_WEB_ORIGIN":            "https://" + addr,
		"FLIP_STRIPE_SECRET_KEY":     "sk_test_flip",
		"FLIP_STRIPE_WEBHOOK_SECRET": "whsec_test_flip",
		"FLIP_STRIPE_PRODUCT_ID":     "prod_test_flip",
		"FLIP_STRIPE_PRICE_MONTHLY":  "price_test_monthly",
		"FLIP_STRIPE_PRICE_ANNUAL":   "price_test_annual",
		"FLIP_STRIPE_API_BASE":       stripe.url,
		"FLIP_NOW":                   clock.EnvValue(),
	}
	run := func(args ...string) harness.Result {
		t.Helper()
		return w.RunRawEnv(t, env, "", 0, args...)
	}

	seedDeletionAccount(t, w, delUserA, delEmailA, "user")
	seedDeletionAccount(t, w, delUserB, delEmailB, "admin")
	w.SeedMarket(t, []harness.FiveMinuteRow{{TS: 1_700_000_000, ItemID: 560, HighPriceVolume: 5, LowPriceVolume: 5}})
	now := start * 1000
	resetA := seedResetAction(t, w, delUserA, now, now+3_600_000)
	resetB := seedResetAction(t, w, delUserB, now, now+3_600_000)
	preCheckout := harness.NewWorkdir(t)
	if err := os.MkdirAll(filepath.Dir(preCheckout.JournalPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	journalExec(t, w.JournalPath(), `VACUUM INTO '`+preCheckout.JournalPath()+`'`)

	proc := w.StartWebAt(t, addr, env)
	type caller struct {
		browser *http.Client
		plugin  tokenSuccessBody
		device  string
	}
	callers := map[string]*caller{}
	for _, email := range []string{delEmailA, delEmailB} {
		c := &caller{browser: signedInBrowser(t, proc, email)}
		c.plugin = connectPluginFrom(t, proc, c.browser, pluginBearerRequest{email: email})
		post := func(path, body string) (int, string) {
			resp := e2ePostJSON(t, c.browser, proc.BaseURL, path, []byte(body))
			return resp.StatusCode, readAndClose(t, resp)
		}
		before := len(stripe.state().Sessions)
		status, raw := post("/api/billing/checkout", `{"characters":1,"interval":"monthly","mutation_key":"deletion-journey"}`)
		var checkout struct {
			PurchaseID string `json:"purchase_id"`
		}
		if status != http.StatusOK || json.Unmarshal([]byte(raw), &checkout) != nil {
			t.Fatalf("checkout %s: %d %s", email, status, raw)
		}
		stripe.post("/_fake/checkout/"+stripe.state().Sessions[before].ID+"/pay", `{"outcome":"paid"}`)
		if status, raw := post("/api/billing/purchases/"+checkout.PurchaseID+"/reconcile", ""); status != http.StatusOK {
			t.Fatalf("reconcile %s: %d %s", email, status, raw)
		}
		callers[email] = c
	}
	a, b := callers[delEmailA], callers[delEmailB]
	customerOf := func(userID string) string {
		db := harness.OpenJournalDBAsIs(t, w.JournalPath())
		defer db.Close()
		var customer string
		if err := db.QueryRow(`SELECT customer_id FROM billing_accounts WHERE user_id=? AND capacity=1`, userID).Scan(&customer); err != nil {
			t.Fatalf("%s is not paid: %v", userID, err)
		}
		return customer
	}
	customerA, customerB := customerOf(delUserA), customerOf(delUserB)
	a.device = journalQuery(t, w.JournalPath(), `SELECT device_id FROM plugin_devices WHERE user_id='`+delUserA+`'`)
	if a.device == "" || stripe.subscriptionStatus(customerA) != "active" {
		t.Fatal("fixture: Account A has no Linked device or active Subscription")
	}
	proc.Stop()

	// A backup taken before the deletion.
	restored := harness.NewWorkdir(t)
	if err := os.MkdirAll(filepath.Dir(restored.JournalPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	journalExec(t, w.JournalPath(), `VACUUM INTO '`+restored.JournalPath()+`'`)
	ledger := filepath.Join(t.TempDir(), "deletion-ledger.json")
	keptB := journalDump(t, w.JournalPath(), delUserB)
	marketRows := func() int {
		db := harness.OpenMarketDB(t, w.DBPath())
		defer db.Close()
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM five_minute`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	market := marketRows()

	// The preview names the Account, its record and its paid access, and
	// changes nothing.
	untouched := journalDump(t, w.JournalPath(), "")
	preview := run("accounts", "delete", "--user", delUserA)
	if preview.ExitCode != 0 || !strings.Contains(preview.Stdout, delEmailA) || !strings.Contains(preview.Stdout, "Char a") ||
		!strings.Contains(preview.Stdout, "1 Offers, 1 Offer Observations, 1 Recommendations, 1 Decisions") ||
		!strings.Contains(preview.Stdout, "no refund or proration") || !strings.Contains(preview.Stdout, "Nothing has changed") {
		t.Fatalf("preview: exit=%d\n%s%s", preview.ExitCode, preview.Stdout, preview.Stderr)
	}
	for _, args := range [][]string{
		{"accounts", "delete", "--user", delUserA, "--confirm", delUserB, "--ledger", ledger},
		{"accounts", "delete", "--user", delUserA, "--confirm", delUserA},
		{"accounts", "delete", "--user", delUserA, "--confirm", delUserA, "--ledger", filepath.Join(filepath.Dir(w.JournalPath()), "ledger.json")},
		{"accounts", "delete", "--confirm", delUserA, "--ledger", ledger},
	} {
		if got := run(args...); got.ExitCode == 0 {
			t.Errorf("%v succeeded:\n%s", args, got.Stdout)
		}
	}
	// The only active administrator is refused before any receipt.
	if got := run("accounts", "delete", "--user", delUserB, "--confirm", delUserB, "--ledger", ledger); got.ExitCode == 0 || !strings.Contains(got.Stderr, "last active administrator") {
		t.Fatalf("last admin: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}
	if _, err := os.Stat(ledger); !os.IsNotExist(err) {
		t.Fatalf("a refused deletion wrote the ledger: %v", err)
	}
	if journalDump(t, w.JournalPath(), "") != untouched {
		t.Fatal("preview or a refused deletion changed the journal")
	}

	// A failure inside the transaction rolls every statement back; the
	// receipt written first survives for the retry.
	journalExec(t, w.JournalPath(), `CREATE TRIGGER e2e_fail_erasure BEFORE DELETE ON users BEGIN SELECT RAISE(ABORT,'injected failure'); END`)
	withTrigger := journalDump(t, w.JournalPath(), "")
	if got := run("accounts", "delete", "--user", delUserA, "--confirm", delUserA, "--ledger", ledger); got.ExitCode == 0 || !strings.Contains(got.Stderr, "injected failure") || !strings.Contains(got.Stderr, "not erased") {
		t.Fatalf("injected failure: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}
	if journalDump(t, w.JournalPath(), "") != withTrigger {
		t.Fatal("a failed erasure changed the journal")
	}
	journalExec(t, w.JournalPath(), `DROP TRIGGER e2e_fail_erasure`)

	// Stripe is down for the attempt after the commit, and holds its
	// events: the deletion still completes and says billing is pending.
	stripe.post("/_fake/fail", `{"operation":"DELETE /v1/subscriptions/{id}","count":1}`)
	stripe.post("/_fake/hold", `{}`)
	deleted := run("accounts", "delete", "--user", delUserA, "--confirm", delUserA, "--ledger", ledger)
	if deleted.ExitCode != 0 || !strings.Contains(deleted.Stdout, "already recorded") || !strings.Contains(deleted.Stdout, "Erased Account "+delUserA) ||
		!strings.Contains(deleted.Stdout, "attempt 1 failed") || !strings.Contains(deleted.Stdout, "1 Stripe cancellation(s) pending") {
		t.Fatalf("delete: exit=%d\n%s%s", deleted.ExitCode, deleted.Stdout, deleted.Stderr)
	}
	if got := stripe.subscriptionStatus(customerA); got != "active" {
		t.Fatalf("failed cancellation left %s", got)
	}
	// The backup predates Customer creation. Stripe lookup must recreate the
	// obligation before this copy can be promoted.
	if n := journalInt(t, preCheckout.JournalPath(), `SELECT count(*) FROM billing_accounts WHERE user_id=?`, delUserA); n != 0 {
		t.Fatalf("pre-Checkout backup has %d billing rows", n)
	}
	preCheckoutBefore := journalDump(t, preCheckout.JournalPath(), "")
	stripe.post("/_fake/fail", `{"operation":"GET /v1/customers","count":1}`)
	if got := run("accounts", "deletion-ledger", "apply", "--ledger", ledger, "--journal", preCheckout.JournalPath()); got.ExitCode == 0 || !strings.Contains(got.Stderr, "cannot verify Stripe Customers") {
		t.Fatalf("apply with failed Stripe lookup: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}
	if journalDump(t, preCheckout.JournalPath(), "") != preCheckoutBefore {
		t.Fatal("failed Stripe lookup changed the restored copy")
	}
	if got := run("accounts", "deletion-ledger", "apply", "--ledger", ledger, "--journal", preCheckout.JournalPath()); got.ExitCode != 0 || !strings.Contains(got.Stdout, "may be promoted") || !strings.Contains(got.Stdout, "1 Stripe cancellation(s) pending") {
		t.Fatalf("apply pre-Checkout backup: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}
	if n := journalInt(t, preCheckout.JournalPath(), `SELECT count(*) FROM billing_cancellations WHERE customer_id=? AND keep_until_ms>?`, customerA, now); n != 1 {
		t.Fatal("pre-Checkout restore lost the pending Stripe cancellation")
	}
	if got := stripe.subscriptionStatus(customerA); got != "active" {
		t.Fatalf("restore unexpectedly canceled Stripe Subscription: %s", got)
	}

	path := w.JournalPath()
	for _, table := range strings.Split(journalQuery(t, path, `SELECT m.name FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type='table' AND c.name='user_id'`), "|") {
		if n := journalInt(t, path, `SELECT count(*) FROM `+table+` WHERE user_id=?`, delUserA); n != 0 {
			t.Errorf("%s keeps %d rows of the erased Account", table, n)
		}
	}
	for query, want := range map[string]int{
		`SELECT count(*) FROM pragma_foreign_key_check`:                                                                       0,
		`SELECT count(*) FROM security_events WHERE actor_user_id='` + delUserA + `' OR subject_user_id='` + delUserA + `'`:   0,
		`SELECT count(*) FROM security_events WHERE metadata_json LIKE '%` + a.device + `%'`:                                  0,
		`SELECT count(*) FROM security_events WHERE actor_user_id IS NULL AND subject_user_id IS NULL AND metadata_json='{}'`: journalInt(t, restored.JournalPath(), `SELECT count(*) FROM security_events WHERE actor_user_id='`+delUserA+`' OR subject_user_id='`+delUserA+`'`),
		`SELECT count(*) FROM billing_cancellations WHERE customer_id='` + customerA + `'`:                                    1,
		`SELECT count(*) FROM billing_accounts WHERE customer_id='` + customerB + `'`:                                         1,
	} {
		if n := journalInt(t, path, query); n != want {
			t.Errorf("%s = %d, want %d", query, n, want)
		}
	}
	if got := journalDump(t, path, delUserB); got != keptB {
		t.Errorf("the other Account changed:\nbefore %s\nafter  %s", keptB, got)
	}
	if marketRows() != market {
		t.Error("deletion changed the market cache")
	}

	// After restart the server's billing sweep retries once the backoff has
	// passed. Every credential the erased Account held fails; the other
	// Account's still work. Late signed events grant nothing.
	clock.Set(t, float64(start+120))
	proc = w.StartWebAt(t, addr, env)
	for deadline := time.Now().Add(10 * time.Second); stripe.subscriptionStatus(customerA) != "canceled"; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("restarted server never retried the cancellation")
		}
	}
	stripe.post("/_fake/release", `{}`)
	for _, d := range stripe.deliveries() {
		if d.Status != http.StatusOK {
			t.Errorf("delivery %s = %d", d.EventID, d.Status)
		}
	}
	if got := stripe.subscriptionStatus(customerB); got != "active" {
		t.Errorf("the other Account's Subscription is %s", got)
	}
	if n := journalInt(t, path, `SELECT count(*) FROM users WHERE user_id=?`, delUserA); n != 0 {
		t.Fatal("a late event recreated the erased Account")
	}
	assertErased := func(proc *harness.WebProcess) {
		t.Helper()
		if got := meStatus(t, a.browser, proc.BaseURL); got != http.StatusUnauthorized {
			t.Errorf("erased Browser session = %d", got)
		}
		if got, body := pluginCall(t, proc.BaseURL, a.plugin.AccessToken, http.MethodGet, "/api/me", ""); got != http.StatusUnauthorized {
			t.Errorf("erased Plugin access = %d %s", got, body)
		}
		if got, body := refreshPlugin(t, proc, a.plugin.RefreshToken); got != http.StatusBadRequest || !strings.Contains(body, "invalid_grant") {
			t.Errorf("erased Plugin refresh = %d %s", got, body)
		}
		resp := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset", resetBody(resetA, "a brand new password for nobody"))
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("erased reset action = %d %s", resp.StatusCode, body)
		}
		if resp := e2eLoginClient(t, independentWebClient(t), proc.BaseURL, delEmailA, loginFixturePassword); resp.StatusCode == http.StatusOK {
			t.Error("erased Account signed in")
		} else {
			readAndClose(t, resp)
		}
	}
	assertErased(proc)
	if got := meStatus(t, b.browser, proc.BaseURL); got != http.StatusOK {
		t.Errorf("other Account's Browser session = %d", got)
	}
	if got, body := pluginCall(t, proc.BaseURL, b.plugin.AccessToken, http.MethodGet, "/api/me", ""); got != http.StatusOK {
		t.Errorf("other Account's Plugin access = %d %s", got, body)
	}
	proc.Stop()

	// Repeating the deletion is safe and reports billing settled.
	again := run("accounts", "delete", "--user", delUserA, "--confirm", delUserA, "--ledger", ledger)
	if again.ExitCode != 0 || !strings.Contains(again.Stdout, "already erased") || !strings.Contains(again.Stdout, "nothing left to cancel") {
		t.Fatalf("repeat: exit=%d\n%s%s", again.ExitCode, again.Stdout, again.Stderr)
	}
	if shown := run("accounts", "deletion-ledger", "show", "--ledger", ledger); shown.ExitCode != 0 || !strings.Contains(shown.Stdout, delUserA) || !strings.Contains(shown.Stdout, "1 receipt(s)") {
		t.Fatalf("show: %s%s", shown.Stdout, shown.Stderr)
	}
	if pruned := run("accounts", "deletion-ledger", "prune", "--ledger", ledger, "--retain-days", "34"); pruned.ExitCode == 0 || !strings.Contains(pruned.Stderr, "at least 35") {
		t.Fatalf("prune below minimum: exit=%d\n%s%s", pruned.ExitCode, pruned.Stdout, pruned.Stderr)
	}
	if pruned := run("accounts", "deletion-ledger", "prune", "--ledger", ledger, "--retain-days", "35"); pruned.ExitCode != 0 || !strings.Contains(pruned.Stdout, "Removed 0 receipt(s)") {
		t.Fatalf("prune: exit=%d\n%s%s", pruned.ExitCode, pruned.Stdout, pruned.Stderr)
	}
	if shown := run("accounts", "deletion-ledger", "show", "--ledger", ledger); shown.ExitCode != 0 || !strings.Contains(shown.Stdout, delUserA) || !strings.Contains(shown.Stdout, "1 receipt(s)") {
		t.Fatalf("show after prune: %s%s", shown.Stdout, shown.Stderr)
	}
	if pruned := run("accounts", "deletion-ledger", "prune", "--ledger", ledger, "--retain-days", "9223372036854775807"); pruned.ExitCode == 0 || !strings.Contains(pruned.Stderr, "too large") {
		t.Fatalf("prune with overflowing retention: exit=%d\n%s%s", pruned.ExitCode, pruned.Stdout, pruned.Stderr)
	}
	if shown := run("accounts", "deletion-ledger", "show", "--ledger", ledger); shown.ExitCode != 0 || !strings.Contains(shown.Stdout, delUserA) || !strings.Contains(shown.Stdout, "1 receipt(s)") {
		t.Fatalf("show after overflowing prune: %s%s", shown.Stdout, shown.Stderr)
	}

	// Restoring the pre-deletion backup: applying the ledger erases the
	// Account again and ends every restored credential, including the other
	// Account's; that Account signs in afresh.
	if got := run("accounts", "deletion-ledger", "apply", "--ledger", filepath.Join(t.TempDir(), "missing.json"), "--journal", restored.JournalPath()); got.ExitCode == 0 {
		t.Fatal("apply without a ledger succeeded")
	}
	liveBefore := journalDump(t, w.JournalPath(), "")
	aliases := []string{w.JournalPath()}
	aliasDir := t.TempDir()
	symlink := filepath.Join(aliasDir, "symlink.db")
	if err := os.Symlink(w.JournalPath(), symlink); err != nil {
		t.Fatal(err)
	}
	aliases = append(aliases, symlink)
	hardlink := filepath.Join(aliasDir, "hardlink.db")
	if err := os.Link(w.JournalPath(), hardlink); err != nil {
		t.Fatal(err)
	}
	aliases = append(aliases, hardlink)
	for _, alias := range aliases {
		if got := run("accounts", "deletion-ledger", "apply", "--ledger", ledger, "--journal", alias); got.ExitCode == 0 || !strings.Contains(got.Stderr, "serving journal") {
			t.Fatalf("apply to serving journal via %s: exit=%d %s%s", alias, got.ExitCode, got.Stdout, got.Stderr)
		}
	}
	if journalDump(t, w.JournalPath(), "") != liveBefore {
		t.Fatal("refused apply changed the serving journal")
	}
	applied := run("accounts", "deletion-ledger", "apply", "--ledger", ledger, "--journal", restored.JournalPath())
	if applied.ExitCode != 0 || !strings.Contains(applied.Stdout, "1 Account(s) erased again") || !strings.Contains(applied.Stdout, "may be promoted") {
		t.Fatalf("apply: exit=%d\n%s%s", applied.ExitCode, applied.Stdout, applied.Stderr)
	}
	if n := journalInt(t, restored.JournalPath(), `SELECT count(*) FROM users WHERE user_id=?`, delUserA); n != 0 {
		t.Fatal("the restored copy kept the erased Account")
	}
	restoredProc := restored.StartWebAt(t, addr, env)
	assertErased(restoredProc)
	if got := meStatus(t, b.browser, restoredProc.BaseURL); got != http.StatusUnauthorized {
		t.Errorf("restored Browser session of the other Account = %d", got)
	}
	if got, _ := pluginCall(t, restoredProc.BaseURL, b.plugin.AccessToken, http.MethodGet, "/api/me", ""); got != http.StatusUnauthorized {
		t.Errorf("restored Plugin access of the other Account = %d", got)
	}
	resp := e2ePostJSON(t, independentWebClient(t), restoredProc.BaseURL, "/api/auth/password/reset", resetBody(resetB, "a brand new password for b"))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("restored reset action of the other Account = %d %s", resp.StatusCode, body)
	}
	if fresh := signedInBrowser(t, restoredProc, delEmailB); meStatus(t, fresh, restoredProc.BaseURL) != http.StatusOK {
		t.Error("the other Account cannot sign in to the restored copy")
	}
	restoredProc.Stop()
	if again := run("accounts", "deletion-ledger", "apply", "--ledger", ledger, "--journal", restored.JournalPath()); again.ExitCode != 0 || !strings.Contains(again.Stdout, "1 already absent") {
		t.Fatalf("second apply: exit=%d\n%s%s", again.ExitCode, again.Stdout, again.Stderr)
	}
}
