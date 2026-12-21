package e2e

// The shared server depends on nothing on the operator's
// machine. A real, valid Offer History File (and its backup) sits at the
// plugin's default path under the server's HOME -- exactly where the
// removed startup import used to read it -- and every plugin-file setting
// that server ever had or might plausibly grow is set hostile or pointing
// nowhere. The server has no such setting any more, so those are a tripwire
// for one being reintroduced. The compiled HTTPS server must start, serve,
// and leave the owner's journal exactly as seeded -- and /api/import must
// not exist at all, even for a signed-in, verified caller: it answers
// exactly as a path that was never registered does.

import (
	"net/http"
	"os"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func TestWebReadsNoServerLocalFileAndHasNoImportRoute(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, ledgerUserA, ledgerEmailA, "active", true)
	w.SeedCharacter(t, ledgerUserA)

	history := harness.PluginJSON([]harness.TradeOffers{{
		ItemID: 561, Name: "Nature rune",
		Offers: []map[string]any{
			harness.PluginOffer("never-imported", true, 145, 100, "BOUGHT", int64Ptr(1000), harness.PluginOfferOpts{}),
		},
	}})
	w.WriteTrades(t, history)
	w.WriteTradesBackup(t, history)

	proc := w.StartWeb(t, map[string]string{
		"FLIP_WEB_PLUGIN_FILE":     "/definitely/missing/trades.json",
		"FLIP_WEB_TRADES_PATH":     "/etc/passwd",
		"FLIP_WEB_BACKUP_FILE":     "../../../etc/shadow",
		"FLIP_PLUGIN_FILE":         w.TradesPath(),
		"FLIP_PLUGIN_BACKUP":       "$(false)",
		"FLIP_WEB_IMPORT_ON_START": "true",
	})

	client := independentWebClient(t)
	resp := e2eLoginClient(t, client, proc.BaseURL, ledgerEmailA, loginFixturePassword)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, body)
	}

	// The history file would have produced an Offer had anything read it.
	ledger, raw := e2eGetJSON(t, client, proc.BaseURL, ownCharacterPath(t, client, "/offers"))
	if ledger.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/offers = %d: %s", ledger.StatusCode, raw)
	}
	if rows := e2eDecodeOffers(t, raw); len(rows) != 0 {
		t.Errorf("the ledger holds %d Offers after startup; a server-local file was read: %s", len(rows), raw)
	}

	// /api/import is absent: not 410, not a redirect, not a method error --
	// indistinguishable from a path no build ever registered.
	probe := func(method, path string) (int, string) {
		req, err := http.NewRequest(method, proc.BaseURL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if method != http.MethodGet {
			req.Header.Set("X-CSRF-Token", e2eCSRFToken(t, client, proc.BaseURL))
			req.Header.Set("Referer", proc.BaseURL+"/")
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		body := readAndClose(t, res)
		if loc := res.Header.Get("Location"); loc != "" {
			t.Errorf("%s %s redirected to %q", method, path, loc)
		}
		return res.StatusCode, string(body)
	}
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodPut, http.MethodDelete} {
		wantStatus, wantBody := probe(method, "/api/never-registered-route")
		gotStatus, gotBody := probe(method, "/api/import")
		if gotStatus != wantStatus || gotBody != wantBody {
			t.Errorf("%s /api/import = %d %s, want the never-registered answer %d %s",
				method, gotStatus, gotBody, wantStatus, wantBody)
		}
		if gotStatus == http.StatusGone || (gotStatus >= 200 && gotStatus < 400) {
			t.Errorf("%s /api/import = %d, want it absent", method, gotStatus)
		}
	}

	// Neither history file was touched.
	for _, path := range []string{w.TradesPath(), w.TradesBackupPath()} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != string(history) {
			t.Errorf("%s changed or vanished (err=%v)", path, err)
		}
	}
}
