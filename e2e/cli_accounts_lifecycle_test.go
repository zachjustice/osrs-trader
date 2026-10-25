package e2e

// The shared service as a whole, against the compiled binary: two Accounts
// go from website registration through Plugin trading to a restored copy
// that has forgotten one of them. Every step goes through an existing
// production path -- registration and its emailed link, the loopback PKCE
// Connect, the Plugin's own uploads, advice and Decisions, the Browser's
// device revocation, then `flip accounts delete`, `flip journal backup` and
// `flip accounts restore-check` with the service stopped. Each slice has its
// own e2e proof; this one shows they compose.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// lifecycleAccount is one registered Account's callers and what its Plugin
// recorded.
type lifecycleAccount struct {
	email, userID, character string
	browser                  *http.Client
	plugin                   tokenSuccessBody
	rec                      e2eRecommendation
	decision                 string
}

func (a *lifecycleAccount) path(suffix string) string {
	return "/api/characters/" + a.character + suffix
}

func TestCompiledMultiAccountLifecycleThroughDeletionAndRestore(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	// Registration copies these into each Account's Personal preferences:
	// no floors, so the market fixture has advice for both.
	def, members, minProfit, margin := 480, true, int64(0), 0.0
	w.WriteConfig(t, harness.Config{TradeHorizonMinutes: []int{240, 480}, DefaultTradeHorizonMinutes: &def,
		Members: &members, MinProfitPerSlot: &minProfit, MinNetMargin: &margin})
	addr := harness.FreeLoopbackAddr(t)
	certFile, _ := harness.WriteSelfSignedCert(t, t.TempDir(), "127.0.0.1")
	stripe := startFakeStripe(t, "https://"+addr+"/api/billing/stripe-webhook", certFile)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	smtp := harness.StartMailServer(t, w.Dir)
	webEnv := smtp.MailEnv(mailOrigin)
	webEnv["FLIP_API_BASE"] = fw.BaseURL()
	webEnv["FLIP_NOW"] = strconv.FormatFloat(marketFixtureNow, 'f', -1, 64)
	proc := w.StartWebAt(t, addr, webEnv)

	// Registration, the emailed link, and a verified sign-in.
	a := &lifecycleAccount{email: "lifecycle-a@example.com"}
	b := &lifecycleAccount{email: "lifecycle-b@example.com"}
	for _, acct := range []*lifecycleAccount{a, b} {
		if status, body := registerAt(t, independentWebClient(t), proc.BaseURL, acct.email, registerPassword, "Lifecycle"); status != http.StatusAccepted {
			t.Fatalf("register %s = %d: %s", acct.email, status, body)
		}
	}
	msgs := smtp.WaitForMessages(2)
	for _, acct := range []*lifecycleAccount{a, b} {
		var link string
		for _, m := range msgs {
			if len(m.To) == 1 && m.To[0] == acct.email && len(m.Links()) == 1 {
				link = m.Links()[0]
			}
		}
		if link == "" {
			t.Fatalf("no verification link reached %s", acct.email)
		}
		if status, body := verifyAt(t, independentWebClient(t), proc.BaseURL, tokenFromLink(t, link)); status != http.StatusOK {
			t.Fatalf("verify %s = %d: %s", acct.email, status, body)
		}
		acct.browser = followingWebClient(t)
		resp := e2eLoginClient(t, acct.browser, proc.BaseURL, acct.email, registerPassword)
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d: %s", acct.email, resp.StatusCode, body)
		}
		_, raw := e2eGetJSON(t, acct.browser, proc.BaseURL, "/api/me")
		var me struct {
			User struct {
				UserID        string `json:"user_id"`
				Status        string `json:"status"`
				EmailVerified bool   `json:"email_verified"`
			} `json:"user"`
		}
		if err := json.Unmarshal([]byte(raw), &me); err != nil || me.User.Status != "active" || !me.User.EmailVerified {
			t.Fatalf("%s /api/me = %s (%v), want an active, verified Account", acct.email, raw, err)
		}
		acct.userID = me.User.UserID
	}

	// Each Account Connects a Plugin, which detects its Character and
	// uploads a completed Flip; the replay of a batch whose response was
	// lost answers the same acknowledgement and stores nothing twice.
	for i, acct := range []*lifecycleAccount{a, b} {
		acct.plugin = connectPluginFrom(t, proc, acct.browser, pluginBearerRequest{email: acct.email, deviceName: "RuneLite " + acct.email})
		status, raw := detectAsPlugin(t, proc, acct.plugin.AccessToken, e2eDetectionBody(fmt.Sprint(386_000+i), "Lifecycle "+acct.email[10:11], "member"))
		var detected struct {
			Outcome   string `json:"outcome"`
			Character struct {
				CharacterID string `json:"character_id"`
			} `json:"character"`
		}
		if err := json.Unmarshal([]byte(raw), &detected); status != http.StatusOK || err != nil || detected.Outcome != "assigned" {
			t.Fatalf("%s detection = %d %s, want its first Character assigned", acct.email, status, raw)
		}
		acct.character = detected.Character.CharacterID
		item := map[string]any{"item_id": recWater, "item_name": "Water rune", "price": 5, "slot": 0, "posted_at_ms": 1000, "completed_at_ms": 1001}
		buy := e2eParent("buy", "BOUGHT", 100, item)
		sell := e2eParent("sell", "SOLD", 100, item, map[string]any{"is_buy": false, "price": 7, "slot": 1, "posted_at_ms": 2000, "completed_at_ms": 2001})
		batch := e2eObservationBatch("outbox", []map[string]any{buy, sell},
			e2eObservation("buy-filled", "buy", 0, 1001, 100, "BOUGHT", "terminal"),
			e2eObservation("sell-filled", "sell", 0, 2001, 100, "SOLD", "terminal"))
		status, first := pluginCall(t, proc.BaseURL, acct.plugin.AccessToken, http.MethodPost, acct.path("/offer-observations"), batch)
		if status != http.StatusOK || !strings.Contains(first, `"acknowledged_event_ids":["buy-filled","sell-filled"]`) {
			t.Fatalf("%s upload = %d %s", acct.email, status, first)
		}
		if status, retry := pluginCall(t, proc.BaseURL, acct.plugin.AccessToken, http.MethodPost, acct.path("/offer-observations"), batch); status != http.StatusOK || retry != first {
			t.Fatalf("%s retried upload = %d %s, want %s", acct.email, status, retry, first)
		}
		assertLifecycleRecord(t, proc.BaseURL, acct)
	}

	// Personal Recommendations and a Decision for each Plugin. Once the
	// scheduler's first tick has published, no request fetches market data.
	const advice = `{"active_offers":[],"gold":100000000,"slots":8,"membership":"member","f2p_world":false}`
	recommend := func(acct *lifecycleAccount) (int, string) {
		t.Helper()
		status, raw, _ := recommendationsCall{baseURL: proc.BaseURL, path: acct.path("/recommendations"), body: advice,
			bearer: acct.plugin.AccessToken, key: newIdempotencyKey(t)}.send(t)
		return status, raw
	}
	waitForHealth(t, independentWebClient(t), proc.BaseURL, http.StatusOK)
	fetched := fw.Requests()
	status, raw := recommend(a)
	a.rec = decodeRecommendation(t, status, raw)
	status, raw = recommend(b)
	b.rec = decodeRecommendation(t, status, raw)
	for _, acct := range []*lifecycleAccount{a, b} {
		if acct.rec.UserID != acct.userID || acct.rec.CharacterID != acct.character || len(acct.rec.Items) == 0 {
			t.Fatalf("%s Recommendation = %+v, want its own Character's advice", acct.email, acct.rec.withoutIdentity())
		}
		acct.decision = decisionPayload("lifecycle-decision", acct.rec.RecommendationID, acct.rec.Items[0], "accept")
		status, raw, _ := recommendationsCall{baseURL: proc.BaseURL, path: acct.path("/decisions"), body: acct.decision, bearer: acct.plugin.AccessToken}.send(t)
		wantRecordedE2E(t, status, raw, true)
	}
	if a.rec.RecommendationID == b.rec.RecommendationID {
		t.Fatal("A and B share a Recommendation")
	}
	if got := fw.Requests(); got != fetched {
		t.Errorf("market API requests = %d after the tick's %d: per-Account advice must not fetch market data", got, fetched)
	}

	// B revokes its Linked device from the Browser: its token stops at
	// once, its Browser session and A carry on. Reconnecting B makes the
	// pre-shutdown backup hold an active credential for the retained Account.
	revokedB := b.plugin
	_, devices := e2eListDevices(t, b.browser, proc.BaseURL)
	if len(devices.Devices) != 1 {
		t.Fatalf("B's devices = %+v, want its one Linked device", devices.Devices)
	}
	resp := e2eDeleteDevice(t, b.browser, proc.BaseURL, devices.Devices[0].ID)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke B's device = %d: %s", resp.StatusCode, body)
	}
	if status, body := pluginCall(t, proc.BaseURL, revokedB.AccessToken, http.MethodGet, b.path("/flips"), ""); status != http.StatusUnauthorized {
		t.Errorf("B's revoked token = %d %s, want 401", status, body)
	}
	if got := meStatus(t, b.browser, proc.BaseURL); got != http.StatusOK {
		t.Errorf("B's Browser session after revoking its device = %d", got)
	}
	if status, body := pluginCall(t, proc.BaseURL, a.plugin.AccessToken, http.MethodGet, a.path("/flips"), ""); status != http.StatusOK {
		t.Errorf("A's token after B's revocation = %d %s", status, body)
	}
	if status, raw := recommend(a); status != http.StatusOK {
		t.Errorf("A's advice after B's revocation = %d %s", status, raw)
	}
	b.plugin = connectPluginFrom(t, proc, b.browser, pluginBearerRequest{email: b.email, deviceName: "RuneLite " + b.email})
	if status, body := pluginCall(t, proc.BaseURL, b.plugin.AccessToken, http.MethodGet, b.path("/flips"), ""); status != http.StatusOK {
		t.Fatalf("B's reconnected token = %d %s, want 200", status, body)
	}

	// The operator's procedure with every writer stopped: the hourly backup
	// from before, the deletion, and the deletion checklist's backup.
	proc.Stop()
	cliEnv := map[string]string{
		"FLIP_WEB_ORIGIN": "https://" + addr, "FLIP_STRIPE_SECRET_KEY": "sk_test_flip",
		"FLIP_STRIPE_WEBHOOK_SECRET": "whsec_test_flip", "FLIP_STRIPE_PRODUCT_ID": "prod_test_flip",
		"FLIP_STRIPE_PRICE_MONTHLY": "price_test_monthly", "FLIP_STRIPE_PRICE_ANNUAL": "price_test_annual",
		"FLIP_STRIPE_API_BASE": stripe.url,
	}
	run := func(args ...string) harness.Result {
		t.Helper()
		return w.RunRawEnv(t, cliEnv, "", float64(time.Now().UnixMilli())/1000, args...)
	}
	keys := t.TempDir()
	identity, recipient := ageKeygen(t, keys, "identity.txt")
	recipients := filepath.Join(keys, "recipients.txt")
	if err := os.WriteFile(recipients, []byte(recipient+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ledger := filepath.Join(t.TempDir(), "deletion-ledger.json")
	if got := run("accounts", "deletion-ledger", "init", "--ledger", ledger); got.ExitCode != 0 {
		t.Fatalf("init ledger: %s%s", got.Stdout, got.Stderr)
	}
	backups := t.TempDir()
	backup := func(receipts string) string {
		t.Helper()
		res := run("journal", "backup", "--ledger", ledger, "--recipients", recipients, "--out", backups)
		m := backupLine.FindStringSubmatch(res.Stdout)
		if res.ExitCode != 0 || m == nil || m[4] != receipts {
			t.Fatalf("backup: exit=%d %s%s; want %s deletion receipt(s)", res.ExitCode, res.Stdout, res.Stderr, receipts)
		}
		return m[1]
	}
	before := backup("0")
	if got := run("accounts", "delete", "--user", a.userID, "--confirm", a.userID, "--ledger", ledger); got.ExitCode != 0 || !strings.Contains(got.Stdout, "Erased Account") {
		t.Fatalf("delete A: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}
	after := backup("1")

	restored := harness.NewWorkdir(t)
	if err := os.MkdirAll(filepath.Dir(restored.JournalPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := run("accounts", "restore-check", "--backup", before, "--receipts-from", after, "--identity", identity,
		"--destination", restored.JournalPath()); got.ExitCode != 0 || !strings.Contains(got.Stdout, "1 Account(s) erased") {
		t.Fatalf("restore-check: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}

	// The restored copy, served on the same origin at the same clock, so
	// every credential it refuses would otherwise still be live.
	proc = restored.StartWebAt(t, addr, map[string]string{"FLIP_NOW": webEnv["FLIP_NOW"]})
	for _, acct := range []*lifecycleAccount{a, b} {
		if got := meStatus(t, acct.browser, proc.BaseURL); got != http.StatusUnauthorized {
			t.Errorf("%s pre-restore Browser session = %d", acct.email, got)
		}
		if status, body := pluginCall(t, proc.BaseURL, acct.plugin.AccessToken, http.MethodGet, "/api/me", ""); status != http.StatusUnauthorized {
			t.Errorf("%s pre-restore Plugin access token = %d %s", acct.email, status, body)
		}
		if status, body := refreshPlugin(t, proc, acct.plugin.RefreshToken); status != http.StatusBadRequest || !strings.Contains(body, "invalid_grant") {
			t.Errorf("%s pre-restore refresh token = %d %s", acct.email, status, body)
		}
	}
	if resp := e2eLoginClient(t, independentWebClient(t), proc.BaseURL, a.email, registerPassword); resp.StatusCode == http.StatusOK {
		t.Error("the deleted Account signed in to the restored copy")
	} else {
		readAndClose(t, resp)
	}
	b.browser = followingWebClient(t)
	if resp := e2eLoginClient(t, b.browser, proc.BaseURL, b.email, registerPassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("B login to the restored copy = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	assertLifecycleRecord(t, proc.BaseURL, b)
	status, raw, _ = recommendationsCall{client: b.browser, baseURL: proc.BaseURL, path: b.path("/decisions"), body: b.decision}.send(t)
	wantRecordedE2E(t, status, raw, false)

	// A's former Character and Recommendation answer B exactly as ones
	// that never existed.
	never := "38600000-0000-4000-8000-000000000000"
	for _, suffix := range []string{"/offers", "/flips"} {
		gotStatus, gotBody := getStatus(t, b.browser, proc.BaseURL, a.path(suffix))
		wantStatus, wantBody := getStatus(t, b.browser, proc.BaseURL, "/api/characters/"+never+suffix)
		if gotStatus != http.StatusNotFound || gotStatus != wantStatus || gotBody != wantBody {
			t.Errorf("B reading A's former %s = %d %s, want %d %s", suffix, gotStatus, gotBody, wantStatus, wantBody)
		}
	}
	reuse := func(recommendationID int64) (int, string) {
		t.Helper()
		body := decisionPayload("reuse-"+strconv.FormatInt(recommendationID, 10), recommendationID, a.rec.Items[0], "accept")
		status, raw, _ := recommendationsCall{client: b.browser, baseURL: proc.BaseURL, path: b.path("/decisions"), body: body}.send(t)
		return status, raw
	}
	gotStatus, gotBody := reuse(a.rec.RecommendationID)
	wantStatus, wantBody := reuse(a.rec.RecommendationID + b.rec.RecommendationID + 1_000)
	if gotStatus != http.StatusNotFound || gotStatus != wantStatus || gotBody != wantBody {
		t.Errorf("B deciding on A's former Recommendation = %d %s, want %d %s", gotStatus, gotBody, wantStatus, wantBody)
	}
}

// assertLifecycleRecord checks through acct's Browser that its Character
// holds the uploaded buy and sell exactly once, matched into one Flip.
func assertLifecycleRecord(t *testing.T, baseURL string, acct *lifecycleAccount) {
	t.Helper()
	status, raw := getStatus(t, acct.browser, baseURL, acct.path("/offers"))
	if status != http.StatusOK {
		t.Fatalf("%s offers = %d %s", acct.email, status, raw)
	}
	offers := e2eDecodeOffers(t, raw)
	if len(offers) != 2 || e2eOfferByUUID(offers, "buy")["qty_filled"] != float64(100) || e2eOfferByUUID(offers, "sell")["qty_filled"] != float64(100) {
		t.Fatalf("%s offers = %s, want the buy and the sell once each", acct.email, raw)
	}
	status, raw = getStatus(t, acct.browser, baseURL, acct.path("/flips"))
	var flips map[string]any
	if status != http.StatusOK || json.Unmarshal([]byte(raw), &flips) != nil {
		t.Fatalf("%s flips = %d %s", acct.email, status, raw)
	}
	if got := flipsSummary(t, acct.email+" flips", flips); len(got) != 1 || got[0] != "Water rune: buy->sell" {
		t.Fatalf("%s flips = %v, want one Water rune Flip", acct.email, got)
	}
	if qty := flips["totals"].(map[string]any)["qty"]; qty != float64(100) {
		t.Fatalf("%s flipped %v units, want 100", acct.email, qty)
	}
}

func getStatus(t *testing.T, client *http.Client, baseURL, path string) (int, string) {
	t.Helper()
	resp, body := e2eGetJSON(t, client, baseURL, path)
	return resp.StatusCode, body
}
