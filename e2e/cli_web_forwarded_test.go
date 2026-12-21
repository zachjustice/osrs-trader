package e2e

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// TestWebRequiresAnExplicitProxyTrustChoice pins that whether a proxy sits
// in front is always written down: leaving FLIP_WEB_TRUSTED_PROXIES unset
// stops startup naming it, rather than defaulting to trusting or ignoring
// forwarded headers.
func TestWebRequiresAnExplicitProxyTrustChoice(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	env := selfContainedValidWebEnv(t, t.TempDir())
	env["FLIP_WEB_TRUSTED_PROXIES"] = ""
	res := assertWebFailsClosed(t, w, env)
	if !contains(res.Stderr, "FLIP_WEB_TRUSTED_PROXIES") || !contains(res.Stderr, "none") {
		t.Errorf("stderr does not name the setting and its explicit no-proxy value:\n%s", res.Stderr)
	}
}

// TestWebIgnoresForwardedHeadersFromAnUntrustedPeer drives the compiled
// server from a loopback peer it does not trust -- both with no trusted
// proxy at all and with a trusted range that excludes loopback -- and proves
// a spoofed X-Forwarded-Host, X-Forwarded-Proto or X-Forwarded-For changes
// neither the host and scheme the canonical-origin check judges nor the
// client address a per-address budget is charged to.
func TestWebIgnoresForwardedHeadersFromAnUntrustedPeer(t *testing.T) {
	t.Parallel()
	for name, trusted := range map[string]string{
		"none":               "none",
		"another proxy only": "10.0.0.0/8",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			t.Run("host and scheme", func(t *testing.T) {
				t.Parallel()
				proc := harness.NewWorkdir(t).StartWeb(t, map[string]string{"FLIP_WEB_TRUSTED_PROXIES": trusted})
				for _, headers := range []map[string]string{
					{"X-Forwarded-Host": "attacker.example.com"},
					{"X-Forwarded-Proto": "http"},
					// Malformed, so honoring it at all would answer invalid_forwarding.
					{"X-Forwarded-Proto": "not-a-scheme"},
				} {
					resp := forwardedGet(t, proc, headers)
					body := readAndClose(t, resp)
					if resp.StatusCode != http.StatusOK {
						t.Errorf("%v from an untrusted peer = %d, want 200 judged on the real Host and TLS: %s", headers, resp.StatusCode, body)
					}
				}
			})

			t.Run("forwarded host cannot claim the origin", func(t *testing.T) {
				t.Parallel()
				proc := harness.NewWorkdir(t).StartWeb(t, map[string]string{
					"FLIP_WEB_TRUSTED_PROXIES": trusted,
					"FLIP_WEB_ORIGIN":          "https://forwarded.example.com",
				})
				resp := forwardedGet(t, proc, map[string]string{
					"X-Forwarded-Host":  "forwarded.example.com",
					"X-Forwarded-Proto": "https",
				})
				body := readAndClose(t, resp)
				if resp.StatusCode != http.StatusBadRequest || !contains(body, `"code":"origin_mismatch"`) {
					t.Errorf("forwarded canonical host from an untrusted peer = %d %s, want 400 origin_mismatch", resp.StatusCode, body)
				}
			})

			t.Run("client address", func(t *testing.T) {
				t.Parallel()
				proc := harness.NewWorkdir(t).StartWeb(t, map[string]string{"FLIP_WEB_TRUSTED_PROXIES": trusted})
				if !clientErrorBudgetExhausts(t, proc) {
					t.Error("distinct spoofed X-Forwarded-For values from one untrusted peer each got a fresh per-address budget")
				}
			})
		})
	}

	// The control: the same requests through a trusted peer are charged to
	// each forwarded address, so the exhaustion above is the peer's own
	// budget and not a limit every caller shares.
	t.Run("trusted peer control", func(t *testing.T) {
		t.Parallel()
		proc := harness.NewWorkdir(t).StartWeb(t, map[string]string{"FLIP_WEB_TRUSTED_PROXIES": "127.0.0.1"})
		if clientErrorBudgetExhausts(t, proc) {
			t.Error("distinct forwarded addresses through a trusted peer shared one budget")
		}
	})
}

func forwardedGet(t *testing.T, proc *harness.WebProcess, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/tax-config", nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := proc.Client.Do(req)
	if err != nil {
		t.Fatalf("GET /api/tax-config: %v", err)
	}
	return resp
}

// clientErrorBudgetExhausts posts twice POST /api/client-errors' per-address
// burst, each claiming a different X-Forwarded-For, and reports whether any
// was refused for rate. The budget is charged before the body is read, so an
// empty report spends it as well as a real one.
func clientErrorBudgetExhausts(t *testing.T, proc *harness.WebProcess) bool {
	t.Helper()
	for i := 1; i <= 20; i++ {
		resp := postReport(t, proc, `{}`, map[string]string{"X-Forwarded-For": fmt.Sprintf("203.0.113.%d", i)})
		if resp.StatusCode == http.StatusTooManyRequests {
			return true
		}
	}
	return false
}
