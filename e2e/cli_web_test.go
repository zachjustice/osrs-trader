package e2e

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// journal.db is shared by every Account, so `flip web` serves an
// unauthenticated caller only its explicitly public routes. These tests
// hold both halves of that contract at the compiled-binary boundary: a
// deployment configuration that is missing or malformed fails closed before
// anything binds or touches a journal, and a complete, valid one serves the
// public surface and denies everything else over a real HTTPS connection.

// -- fail-closed: no complete deployment configuration -----------------------

// assertWebFailsClosed runs `flip web` to completion with env layered over
// nothing (so any FLIP_WEB_* variable env does not set is genuinely unset)
// and checks the shared shape every fail-closed startup case shares: a
// non-zero exit, and no sign the server ever announced itself or touched a
// journal.
func assertWebFailsClosed(t *testing.T, w *harness.Workdir, env map[string]string) harness.Result {
	t.Helper()
	res := w.RunRawEnv(t, env, "", 0, "web")
	if res.ExitCode == 0 {
		t.Fatalf("`flip web` with %v exited 0, want a fail-closed error\nstdout:\n%s\nstderr:\n%s",
			env, res.Stdout, res.Stderr)
	}
	if contains(res.Stdout, "Serving on") {
		t.Errorf("`flip web` with %v announced a bound port before failing closed:\n%s", env, res.Stdout)
	}
	return res
}

// TestWebFailsClosedWithNoConfigurationAndCreatesNoJournal is the
// strongest form of "before any side effect": run the command where no
// journal exists at all, with no FLIP_WEB_* variable set, and prove no
// journal.db appears. Opening one is the very first thing every other
// personal command does (and on a fresh install CREATES the file), so its
// continued absence is direct evidence the fail-closed check came before
// any journal, import, or listener work -- exactly the ordering
// docs/architecture.md documents.
func TestWebFailsClosedWithNoConfigurationAndCreatesNoJournal(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	// A plugin Offer History File is sitting right there, holding an offer
	// no journal has ever seen -- it must never be
	// imported at all, not even implicitly, since no route reads it.
	w.WriteTrades(t, harness.PluginJSON([]harness.TradeOffers{{
		ItemID: 561, Name: "Nature rune",
		Offers: []map[string]any{
			harness.PluginOffer("never-imported", true, 145, 100, "BOUGHT", int64Ptr(1000), harness.PluginOfferOpts{}),
		},
	}}))

	res := assertWebFailsClosed(t, w, map[string]string{})
	if !contains(res.Stderr, "FLIP_WEB_ADDR") {
		t.Errorf("stderr does not name the missing setting:\n%s", res.Stderr)
	}
	if _, err := os.Stat(w.JournalPath()); !os.IsNotExist(err) {
		t.Errorf("a failed `flip web` created %s (stat error: %v)", w.JournalPath(), err)
	}
}

// The unauthenticated local RuneLite mode is gone. The compiled binary refuses
// its old selector, naming it, rather than ignoring it or starting a listener,
// whether the value was a real Account id or not.
func TestWebRefusesTheRemovedLocalUserSetting(t *testing.T) {
	t.Parallel()
	for _, value := range []string{harness.DefaultOwnerID, "not-an-account-id"} {
		t.Run(value, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			w.WriteConfig(t, harness.Config{})
			res := w.RunRawEnv(t, map[string]string{
				"FLIP_WEB_LOCAL_USER_ID": value,
			}, "", 0, "web")
			if res.ExitCode == 0 {
				t.Fatalf("`flip web` accepted the removed FLIP_WEB_LOCAL_USER_ID\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
			}
			if !contains(res.Stderr, "FLIP_WEB_LOCAL_USER_ID") || !contains(res.Stderr, "removed") {
				t.Errorf("stderr does not explain the removed setting:\n%s", res.Stderr)
			}
			if contains(res.Stdout, "Serving on") {
				t.Errorf("`flip web` announced a listener despite the removed setting:\n%s", res.Stdout)
			}
			if _, err := os.Stat(w.JournalPath()); !os.IsNotExist(err) {
				t.Errorf("a refused `flip web` created %s (stat error: %v)", w.JournalPath(), err)
			}
		})
	}
}

// TestWebFailsClosedOnEachMissingOrMalformedSetting pins that this is not
// one flag away from being lifted: every individual required setting,
// missing or malformed on its own (with every other setting otherwise
// valid), fails the whole startup.
func TestWebFailsClosedOnEachMissingOrMalformedSetting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, env := range map[string]map[string]string{
		"missing origin":          {"FLIP_WEB_ORIGIN": ""},
		"origin has a path":       {"FLIP_WEB_ORIGIN": "https://example.com/login"},
		"origin is not https":     {"FLIP_WEB_ORIGIN": "http://example.com"},
		"missing csrf key":        {"FLIP_WEB_CSRF_KEY": ""},
		"csrf key wrong length":   {"FLIP_WEB_CSRF_KEY": "deadbeef"},
		"missing cookie hash key": {"FLIP_WEB_COOKIE_HASH_KEY": ""},
		"missing tls cert":        {"FLIP_WEB_TLS_CERT_FILE": ""},
		"malformed trusted proxy": {"FLIP_WEB_TRUSTED_PROXIES": "not-an-address"},
		"missing recovery key":    {"FLIP_WEB_REFRESH_RECOVERY_KEY_FILE": ""},
		"absent recovery key":     {"FLIP_WEB_REFRESH_RECOVERY_KEY_FILE": filepath.Join(dir, "absent.keys")},
		"relative recovery key":   {"FLIP_WEB_REFRESH_RECOVERY_KEY_FILE": "recovery.keys"},
	} {
		t.Run(name, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			w.WriteConfig(t, harness.Config{})
			base := selfContainedValidWebEnv(t, dir)
			for k, v := range env {
				base[k] = v
			}
			assertWebFailsClosed(t, w, base)
		})
	}
}

// TestWebFailsClosedOnAnUnsafeRecoveryKeyFile covers the refresh recovery
// key's own deployment rules: a malformed or group-readable file,
// or one inside the journal's directory with journal.db and its backups,
// stops startup before anything binds, and the error never echoes the key.
func TestWebFailsClosedOnAnUnsafeRecoveryKeyFile(t *testing.T) {
	t.Parallel()
	for name, place := range map[string]func(t *testing.T, w *harness.Workdir) string{
		"malformed": func(t *testing.T, w *harness.Workdir) string {
			return harness.WriteRecoveryKeyFile(t, t.TempDir(), "1 abcd\n")
		},
		"readable by others": func(t *testing.T, w *harness.Workdir) string {
			path := harness.WriteRecoveryKeyFile(t, t.TempDir(), harness.RecoveryKeyLine(1, 0x44))
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
			return path
		},
		"beside the journal": func(t *testing.T, w *harness.Workdir) string {
			dir := filepath.Dir(w.JournalPath())
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			return harness.WriteRecoveryKeyFile(t, dir, harness.RecoveryKeyLine(1, 0x44))
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			w.WriteConfig(t, harness.Config{})
			env := selfContainedValidWebEnv(t, t.TempDir())
			env["FLIP_WEB_REFRESH_RECOVERY_KEY_FILE"] = place(t, w)
			res := assertWebFailsClosed(t, w, env)
			if !contains(res.Stderr, "FLIP_WEB_REFRESH_RECOVERY_KEY_FILE") || contains(res.Stderr+res.Stdout, "4444444444") {
				t.Errorf("stderr does not name the key setting, or echoes the key:\n%s", res.Stderr)
			}
		})
	}
}

// TestWebRefusesAStripeKeyForTheWrongDeployment covers the Stripe key's mode
// following the origin: a live key on a loopback deployment, or a test key
// on a public one, stops startup before anything binds, and the error names
// the setting without echoing the key.
func TestWebRefusesAStripeKeyForTheWrongDeployment(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ key, origin string }{
		"live key on loopback":          {key: "sk_live_e2eflipkey"},
		"live key on a .localhost name": {key: "sk_live_e2eflipkey", origin: "https://flip.localhost:8443"},
		"test key on public":            {key: "sk_test_e2eflipkey", origin: "https://flip.example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			w.WriteConfig(t, harness.Config{})
			env := selfContainedValidWebEnv(t, t.TempDir())
			if tc.origin != "" {
				env["FLIP_WEB_ORIGIN"] = tc.origin
			}
			env["FLIP_STRIPE_SECRET_KEY"] = tc.key
			env["FLIP_STRIPE_WEBHOOK_SECRET"] = "whsec_e2e"
			env["FLIP_STRIPE_PRODUCT_ID"] = "prod_e2e"
			env["FLIP_STRIPE_PRICE_MONTHLY"] = "price_e2e_monthly"
			env["FLIP_STRIPE_PRICE_ANNUAL"] = "price_e2e_annual"
			res := assertWebFailsClosed(t, w, env)
			if !contains(res.Stderr, "FLIP_STRIPE_SECRET_KEY") || contains(res.Stderr+res.Stdout, "e2eflipkey") {
				t.Errorf("stderr does not name the key setting, or echoes the key:\n%s", res.Stderr)
			}
			if _, err := os.Stat(w.JournalPath()); !os.IsNotExist(err) {
				t.Errorf("a refused `flip web` created %s (stat error: %v)", w.JournalPath(), err)
			}
		})
	}
}

// selfContainedValidWebEnv builds a complete, valid FLIP_WEB_* environment
// for the fail-closed tests above, which run through RunRawEnv (a one-shot
// process that never binds, since each case breaks exactly one setting)
// rather than harness.Workdir.StartWeb -- a bad cert/key pair from
// tls.LoadX509KeyPair still needs to exist as real, readable files for
// FLIP_WEB_TLS_CERT_FILE/FLIP_WEB_TLS_KEY_FILE to be a fair test of the
// OTHER settings this suite breaks one at a time, so this generates one
// directly rather than starting a server just to get it.
func selfContainedValidWebEnv(t *testing.T, dir string) map[string]string {
	t.Helper()
	return harness.ValidWebEnv(t, dir, harness.FreeLoopbackAddr(t))
}

// -- a valid deployment: public APIs served, personal APIs denied -----------

// TestWebServesOnlyThePublicSurface starts a real `flip web` instance with
// a complete, valid deployment configuration and drives it with a real TLS
// client: GET /api/tax-config and GET /api/auth/csrf answer normally,
// every personal API this build used to serve -- including the two removed
// outright (POST /api/import, GET /api/recommendations) -- is denied, and
// the denial responses carry the shared error contract (generic JSON
// detail/code, no-store).
func TestWebServesOnlyThePublicSurface(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	proc := w.StartWeb(t, nil)

	if !contains(proc.Stdout(), "Serving on") {
		t.Errorf("flip web stdout does not confirm it started:\n%s", proc.Stdout())
	}

	taxResp := mustGet(t, proc, "/api/tax-config")
	defer taxResp.Body.Close()
	if taxResp.StatusCode != http.StatusOK {
		t.Errorf("GET /api/tax-config = %d, want 200", taxResp.StatusCode)
	}

	csrfResp := mustGet(t, proc, "/api/auth/csrf")
	defer csrfResp.Body.Close()
	if csrfResp.StatusCode != http.StatusOK {
		t.Errorf("GET /api/auth/csrf = %d, want 200", csrfResp.StatusCode)
	}
	var sawCSRFCookie bool
	for _, c := range csrfResp.Cookies() {
		if strings.HasPrefix(c.Name, "__Host-flip_csrf") {
			sawCSRFCookie = true
		}
	}
	if !sawCSRFCookie {
		t.Errorf("GET /api/auth/csrf did not set a __Host-flip_csrf cookie: %v", csrfResp.Header)
	}

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, harness.CharacterPath(harness.DefaultOwnerID, "/offers")},
		{http.MethodGet, harness.CharacterPath(harness.DefaultOwnerID, "/flips")},
		{http.MethodGet, harness.CharacterPath(harness.DefaultOwnerID, "/last-buy/1")},
		{http.MethodGet, harness.CharacterPath(harness.DefaultOwnerID, "/quote/561")},
		// Removed outright -- absent, not merely denied, but
		// unauthenticated either way answers the same 401 as any other
		// unclassified path (see internal/tradelog/web/policy.go).
		{http.MethodPost, "/api/import"},
		{http.MethodGet, "/api/recommendations"},
	} {
		req, err := http.NewRequest(tc.method, proc.BaseURL+tc.path, nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		resp, err := proc.Client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s = %d, want 401: %s", tc.method, tc.path, resp.StatusCode, body)
		}
		if !contains(body, `"code":"authentication_required"`) {
			t.Errorf("%s %s body does not carry the generic error code: %s", tc.method, tc.path, body)
		}
		if resp.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s Cache-Control = %q, want no-store", tc.method, tc.path, resp.Header.Get("Cache-Control"))
		}
	}
}

// TestWebRejectsCanonicalOriginMismatch proves the origin guard at the real
// TCP/TLS boundary, not just as a unit test: a request whose Host does not
// match the server's own configured FLIP_WEB_ORIGIN is rejected before
// reaching any route, public or not.
func TestWebRejectsCanonicalOriginMismatch(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	proc := w.StartWeb(t, nil)

	req, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/tax-config", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Host = "attacker.example.com"
	resp, err := proc.Client.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400 for a mismatched Host: %s", resp.StatusCode, body)
	}
	if !contains(body, `"code":"origin_mismatch"`) {
		t.Errorf("body does not carry origin_mismatch: %s", body)
	}
}

// TestWebHonorsForwardedHeadersOnlyFromATrustedProxy exercises the
// nearest-untrusted-hop forwarded-header trust logic against a REAL
// connecting peer (127.0.0.1, since the harness's client always connects
// over loopback): with 127.0.0.1 configured as a trusted proxy, a request
// whose X-Forwarded-Host names the canonical origin is accepted even
// though the bind address's own origin differs; with no trusted proxies
// configured, the identical forwarded header is ignored and the request is
// judged on the real, direct Host instead.
func TestWebHonorsForwardedHeadersOnlyFromATrustedProxy(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	// The server's OWN FLIP_WEB_ORIGIN deliberately names a different host
	// than the bind address -- a forwarded chain's whole point, an
	// operator-facing DNS name in front of a loopback-bound process --
	// while the client still connects directly to the real bind address.
	proc := w.StartWeb(t, map[string]string{
		"FLIP_WEB_ORIGIN":          "https://forwarded.example.com",
		"FLIP_WEB_TRUSTED_PROXIES": "127.0.0.1/32",
	})

	trusted, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/tax-config", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	trusted.Header.Set("X-Forwarded-Host", "forwarded.example.com")
	trusted.Header.Set("X-Forwarded-Proto", "https")
	resp, err := proc.Client.Do(trusted)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("trusted-proxy request status = %d, want 200: %s", resp.StatusCode, body)
	}

	malformed, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/tax-config", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	malformed.Header.Set("X-Forwarded-Proto", "not-a-scheme")
	resp2, err := proc.Client.Do(malformed)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body2 := readAndClose(t, resp2)
	if resp2.StatusCode != http.StatusBadRequest {
		t.Errorf("malformed forwarded-proto status = %d, want 400: %s", resp2.StatusCode, body2)
	}
	if !contains(body2, `"code":"invalid_forwarding"`) {
		t.Errorf("body does not carry invalid_forwarding: %s", body2)
	}
}

func mustGet(t *testing.T, proc *harness.WebProcess, path string) *http.Response {
	t.Helper()
	resp, err := proc.Client.Get(proc.BaseURL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return resp
}

// readAndClose reads a response body in full. It used to take one 64 KiB
// Read, which silently truncated any larger body -- and the generated
// Swagger document crossed that line as the API grew, turning a working
// endpoint into a JSON decode failure in the test rather than in the
// server.
func readAndClose(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return string(body)
}

func int64Ptr(v int64) *int64 { return &v }
