package e2e

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// caddyHost is the canonical host the proxied deployment answers for.
const caddyHost = "flip.test"

// TestCaddyFrontsFlipWebAsShipped runs the repository's own deploy/Caddyfile,
// under the pinned Caddy release, in front of the compiled server configured
// as docs/deployment.md says. Only the listening ports, the ACME issuer and
// the upstream port differ from production, and those are rewritten below.
//
// FLIP_CADDY_BIN names the binary; `deploy/validate-caddy.sh --bin` fetches
// and verifies it. Without it the test skips, because the suite never
// downloads anything itself.
func TestCaddyFrontsFlipWebAsShipped(t *testing.T) {
	t.Parallel()
	caddyBin := os.Getenv("FLIP_CADDY_BIN")
	if caddyBin == "" {
		t.Skip("FLIP_CADDY_BIN is unset; run `deploy/validate-caddy.sh --bin` and export its path")
	}

	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, resetUserA, resetMailA, "active", true)
	smtp := harness.StartMailServer(t, w.Dir)
	// Caddy verifies flip web's certificate as the name `localhost`.
	certFile, keyFile, caFile := writeUpstreamCertificate(t)
	env := smtp.MailEnv("https://" + caddyHost)
	for key, value := range map[string]string{
		"FLIP_WEB_ORIGIN":          "https://" + caddyHost,
		"FLIP_WEB_TLS_CERT_FILE":   certFile,
		"FLIP_WEB_TLS_KEY_FILE":    keyFile,
		"FLIP_WEB_TRUSTED_PROXIES": "127.0.0.1",
	} {
		env[key] = value
	}
	web := w.StartWeb(t, env)
	px, output := launchCaddy(t, caddyBin, strings.TrimPrefix(web.BaseURL, "https://"), caFile,
		map[string]string{"{$FLIP_DOMAIN_MODE:single_site}": "qfa_moved"})
	px.waitReady(t, output)

	t.Run("old authority never forwards credentials or link parameters", func(t *testing.T) {
		for _, scheme := range []string{"http", "https"} {
			for _, tc := range []struct {
				method, path string
				status       int
				location     string
			}{
				{"GET", "/login?return_to=private", 302, "https://qfaplugin.online/#moved"},
				{"GET", "/reset-password?token=private", 410, ""},
				{"GET", "/authorize?state=private", 410, ""},
				{"GET", "/api/me", 410, ""},
				{"POST", "/", 410, ""},
				{"POST", "/api/billing/stripe-webhook", 410, ""},
			} {
				req, err := http.NewRequest(tc.method, scheme+"://flip.zachjustice.dev"+tc.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := px.client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				readAndClose(t, resp)
				if loc := resp.Header.Get("Location"); resp.StatusCode != tc.status || loc != tc.location {
					t.Errorf("%s %s got %d Location %q", tc.method, req.URL, resp.StatusCode, loc)
				}
			}
		}
	})

	t.Run("resets a password through the proxy", func(t *testing.T) {
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		client := *px.client
		client.Jar = jar
		baseURL := "https://" + caddyHost
		post := func(path string, body []byte, origin string) *http.Response {
			t.Helper()
			token := e2eCSRFToken(t, &client, baseURL)
			req, err := http.NewRequest(http.MethodPost, baseURL+path, strings.NewReader(string(body)))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", token)
			req.Header.Set("Origin", origin)
			req.Header.Set("Referer", baseURL+"/forgot-password")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			return resp
		}
		for _, origin := range []string{"https://attacker.example.com", "https://flip.zachjustice.dev", baseURL} {
			resp := post("/api/auth/password/reset-request", resetRequestBody(resetMailA), origin)
			body := readAndClose(t, resp)
			want := http.StatusAccepted
			if origin != baseURL {
				want = http.StatusForbidden
			}
			if resp.StatusCode != want {
				t.Fatalf("reset request through Caddy with Origin %s = %d, want %d: %s", origin, resp.StatusCode, want, body)
			}
		}
		messages := smtp.WaitForMessages(1)
		links := messages[0].Links()
		if len(links) != 1 || !strings.HasPrefix(links[0], baseURL+"/reset-password#") {
			t.Fatal("reset mail must carry one link at the public origin")
		}
		const replacement = "a replacement password through Caddy"
		resp := post("/api/auth/password/reset", resetBody(tokenFromLink(t, links[0]), replacement), baseURL)
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("reset through Caddy = %d, want 204: %s", resp.StatusCode, body)
		}
		credentials, err := json.Marshal(map[string]string{"email": resetMailA, "password": replacement})
		if err != nil {
			t.Fatal(err)
		}
		// The Referer fallback must also work when Origin is absent.
		resp = post("/api/auth/login", credentials, "")
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("new-password login through Caddy = %d, want 200: %s", resp.StatusCode, body)
		}
	})

	t.Run("serves the canonical host over HTTPS", func(t *testing.T) {
		resp := px.get(t, "https", caddyHost, "/api/tax-config", nil)
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET /api/tax-config through Caddy = %d, want 200: %s", resp.StatusCode, body)
		}
	})

	t.Run("passes flip's framing, sniffing and HSTS headers through", func(t *testing.T) {
		for path, status := range map[string]int{
			"/login":                    http.StatusOK,
			"/authorize?request_id=x":   http.StatusSeeOther,
			"/api/tax-config":           http.StatusOK,
			"/favicon.svg":              http.StatusOK,
			"/api/totally-unknown-path": http.StatusUnauthorized,
		} {
			resp := px.get(t, "https", caddyHost, path, nil)
			readAndClose(t, resp)
			if resp.StatusCode != status {
				t.Errorf("GET %s through Caddy = %d, want %d", path, resp.StatusCode, status)
			}
			for header, want := range map[string]string{
				"Content-Security-Policy": "frame-ancestors 'none'",
				"X-Frame-Options":         "DENY",
				"X-Content-Type-Options":  "nosniff",
				// The proxied origin is not loopback.
				"Strict-Transport-Security": "max-age=31536000",
			} {
				if got := resp.Header.Values(header); len(got) != 1 || got[0] != want {
					t.Errorf("GET %s through Caddy %s = %q, want %q", path, header, got, want)
				}
			}
		}
	})

	t.Run("serves a trusted P-384 leaf to hybrid and classical clients", func(t *testing.T) {
		// Caddy's internal CA stands in for the public one; the leaf's key
		// type comes from the shipped Caddyfile either way.
		rootPEM, err := os.ReadFile(filepath.Join(px.dataDir, "pki", "authorities", "local", "root.crt"))
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(rootPEM) {
			t.Fatal("Caddy's local root is not PEM")
		}
		classical := []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384}
		for _, tc := range []struct {
			name      string
			version   uint16
			curves    []tls.CurveID
			wantCurve tls.CurveID // zero: any classical group
		}{
			{"hybrid TLS 1.3", tls.VersionTLS13, []tls.CurveID{tls.X25519MLKEM768, tls.X25519}, tls.X25519MLKEM768},
			{"classical-only TLS 1.3", tls.VersionTLS13, classical, 0},
			{"classical-only TLS 1.2", tls.VersionTLS12, classical, 0},
		} {
			config := &tls.Config{RootCAs: roots, MinVersion: tc.version, MaxVersion: tc.version, CurvePreferences: tc.curves}
			client := &http.Client{
				Timeout: 10 * time.Second,
				Transport: &http.Transport{
					TLSClientConfig: config,
					DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
						return (&net.Dialer{}).DialContext(ctx, network, px.httpsAddr)
					},
				},
			}
			resp, err := client.Get("https://" + caddyHost + "/api/tax-config")
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
				continue
			}
			readAndClose(t, resp)
			if resp.StatusCode != http.StatusOK {
				t.Errorf("%s: GET /api/tax-config = %d, want 200", tc.name, resp.StatusCode)
			}
			state := resp.TLS
			if key, ok := state.PeerCertificates[0].PublicKey.(*ecdsa.PublicKey); !ok || key.Curve != elliptic.P384() {
				t.Errorf("%s: leaf key %s, want ECDSA P-384", tc.name, state.PeerCertificates[0].PublicKeyAlgorithm)
				if ok {
					t.Errorf("%s: leaf curve %s", tc.name, key.Curve.Params().Name)
				}
			}
			if tc.wantCurve != 0 && state.CurveID != tc.wantCurve {
				t.Errorf("%s: negotiated %v, want %v", tc.name, state.CurveID, tc.wantCurve)
			}
			if tc.wantCurve == 0 && !slices.Contains(classical, state.CurveID) {
				t.Errorf("%s: negotiated %v, want one of %v", tc.name, state.CurveID, classical)
			}
		}
	})

	t.Run("passes flip verify-https", func(t *testing.T) {
		root := filepath.Join(px.dataDir, "pki", "authorities", "local", "root.crt")
		res := w.Run(t, "", 0, "verify-https", "--host", caddyHost, "--connect", px.httpsAddr, "--ca-file", root)
		if res.ExitCode != 0 {
			t.Fatalf("flip verify-https against the shipped Caddyfile: exit %d\nstdout: %s\nstderr: %s", res.ExitCode, res.Stdout, res.Stderr)
		}
	})

	t.Run("redirects HTTP to HTTPS", func(t *testing.T) {
		resp := px.get(t, "http", caddyHost, "/login?x=1", nil)
		readAndClose(t, resp)
		if resp.StatusCode != http.StatusPermanentRedirect || resp.Header.Get("Location") != "https://"+caddyHost+"/login?x=1" {
			t.Errorf("HTTP GET = %d Location %q, want 308 to the https URL", resp.StatusCode, resp.Header.Get("Location"))
		}
	})

	t.Run("answers no other host", func(t *testing.T) {
		if resp, err := px.do("http", "other.test", "/", nil); err == nil {
			readAndClose(t, resp)
			t.Errorf("HTTP for another host = %d, want the connection dropped", resp.StatusCode)
		}
		if resp, err := px.do("https", "other.test", "/", nil); err == nil {
			readAndClose(t, resp)
			t.Errorf("HTTPS for another host = %d, want no certificate offered", resp.StatusCode)
		}
		resp := px.get(t, "https", caddyHost, "/api/tax-config", map[string]string{"Host": "other.test"})
		readAndClose(t, resp)
		if resp.StatusCode != http.StatusMisdirectedRequest {
			t.Errorf("Host other than the TLS server name = %d, want 421", resp.StatusCode)
		}
	})

	t.Run("replaces client forwarded headers", func(t *testing.T) {
		spoof := map[string]string{
			"X-Forwarded-Host":  "attacker.example.com",
			"X-Forwarded-Proto": "http",
		}
		resp := px.get(t, "https", caddyHost, "/api/tax-config", spoof)
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("spoofed host and scheme through Caddy = %d, want 200 judged on what Caddy saw: %s", resp.StatusCode, body)
		}
		// Each request claims another client; replaced, they all share the
		// real client's per-address budget.
		limited := false
		for i := 1; i <= 20 && !limited; i++ {
			resp := px.post(t, "/api/client-errors", `{}`, map[string]string{
				"Content-Type":    "application/json",
				"Origin":          "https://" + caddyHost,
				"X-Forwarded-For": fmt.Sprintf("203.0.113.%d", i),
			})
			readAndClose(t, resp)
			limited = resp.StatusCode == http.StatusTooManyRequests
		}
		if !limited {
			t.Error("spoofed X-Forwarded-For values reached flip web as distinct clients")
		}
	})
}

func TestCaddyProtectsRequestHandles(t *testing.T) {
	t.Parallel()
	bin := os.Getenv("FLIP_CADDY_BIN")
	if bin == "" {
		t.Skip("FLIP_CADDY_BIN is unset")
	}
	const base = "https://" + caddyHost
	w := seedPreviewWorkdir(t)
	cert, key, ca := writeUpstreamCertificate(t)
	web := w.StartWeb(t, map[string]string{
		"FLIP_WEB_ORIGIN":          base,
		"FLIP_WEB_TLS_CERT_FILE":   cert,
		"FLIP_WEB_TLS_KEY_FILE":    key,
		"FLIP_WEB_TRUSTED_PROXIES": "127.0.0.1",
	})
	// A stopped upstream should emit the proxy error without a minute of retries.
	px, output := launchCaddy(t, bin, strings.TrimPrefix(web.BaseURL, "https://"), ca,
		map[string]string{"lb_try_duration 60s": "lb_try_duration 0s"})
	px.waitReady(t, output)
	check := func(resp *http.Response, want int) {
		t.Helper()
		if body := readAndClose(t, resp); resp.StatusCode != want {
			t.Fatalf("response = %d, want %d: %s", resp.StatusCode, want, body)
		}
	}
	get := func(path, tag string, want int) {
		t.Helper()
		check(px.get(t, "https", caddyHost, path, map[string]string{
			"Referer":          base + "/authorize?request_id=PRIVATEref" + tag,
			"Authorization":    "Bearer PRIVATEbearer" + tag,
			"Cookie":           "session=PRIVATEcookie" + tag,
			"X-CSRF-Token":     "PRIVATEcsrf" + tag,
			"Stripe-Signature": "PRIVATEstripe" + tag,
		}), want)
	}
	get("/billing?context=PRIVATEpurchase&return_to=PRIVATEreturn", "ok", http.StatusOK)
	get("/api/character-connections/PRIVATEcharacter", "denied", http.StatusUnauthorized)

	browser := px.newClient(false)
	check(e2eLoginClient(t, browser, base, previewMailA, loginFixturePassword), http.StatusOK)
	query, err := url.ParseQuery(authorizeQuery("http://127.0.0.1:49152/callback"))
	if err != nil {
		t.Fatal(err)
	}
	query.Set("state", "PRIVATEstate")
	status, body := authorizeAt(t, px.newClient(false), base, query.Encode())
	var created authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &created); err != nil || status != http.StatusOK || created.RequestID == "" {
		t.Fatalf("authorize = %d: %s", status, body)
	}
	id := created.RequestID
	review := reviewAt(t, browser, base, id)
	check(reviewedFormDecisionFrom(t, browser, base, "approve", id, review, "https://other.test/authorize?request_id=PRIVATEforeign"), http.StatusForbidden)
	check(reviewedFormDecision(t, browser, base, "approve", id, review), http.StatusSeeOther)

	web.Stop()
	get("/api/billing/contexts/PRIVATEcontext?request_id=PRIVATErequest&refresh_request_id=PRIVATErefresh", "failed", http.StatusBadGateway)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(25 * time.Millisecond) {
		raw, _ := os.ReadFile(px.accessLog)
		errors := output.String()
		seen := map[int]bool{}
		for line := range bytes.Lines(raw) {
			var entry struct {
				Status   int      `json:"status"`
				Duration *float64 `json:"duration"`
			}
			if json.Unmarshal(line, &entry) == nil && entry.Duration != nil {
				seen[entry.Status] = true
			}
		}
		if seen[200] && seen[303] && seen[401] && seen[403] && seen[502] && strings.Contains(errors, "http.log.error") {
			for name, log := range map[string]string{"access": string(raw), "error": errors} {
				for _, secret := range []string{"PRIVATE", id, review, authorizeTestChallenge} {
					if strings.Contains(log, secret) {
						t.Errorf("%s log contains a request handle or credential", name)
					}
				}
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing proxy diagnostics, statuses with duration: %v", seen)
		}
	}
}

// Caddy must wait for EOF at the largest permitted body size before it opens
// an upstream request. An unfinished chunked upload must not occupy a flip
// web in-flight slot.
func TestCaddyBuffersMaximumBodyUntilEOF(t *testing.T) {
	t.Parallel()
	caddyBin := os.Getenv("FLIP_CADDY_BIN")
	if caddyBin == "" {
		t.Skip("FLIP_CADDY_BIN is unset; run `deploy/validate-caddy.sh --bin` and export its path")
	}

	certFile, keyFile, caFile := writeUpstreamCertificate(t)
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	upstreamReached := make(chan struct{}, 1)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tax-config" {
			w.WriteHeader(http.StatusOK) // startCaddy's readiness probe
			return
		}
		upstreamReached <- struct{}{}
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	upstream.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	upstream.StartTLS()
	t.Cleanup(upstream.Close)
	px := startCaddy(t, caddyBin, strings.TrimPrefix(upstream.URL, "https://"), caFile)

	reader, writer := io.Pipe()
	defer writer.Close()
	req, err := http.NewRequest(http.MethodPost, "https://"+caddyHost+"/api/unfinished-upload", reader)
	if err != nil {
		t.Fatal(err)
	}
	requestDone := make(chan error, 1)
	go func() {
		resp, err := px.client.Do(req)
		if err == nil {
			_, err = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				err = fmt.Errorf("completed upload = %d, want 204", resp.StatusCode)
			}
		}
		requestDone <- err
	}()

	writeDone := make(chan error, 1)
	go func() {
		_, err := writer.Write(bytes.Repeat([]byte{'x'}, 2<<20))
		writeDone <- err
	}()
	select {
	case err := <-writeDone:
		if err != nil {
			t.Fatalf("write 2 MiB without EOF: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Caddy did not read the 2 MiB body")
	}

	select {
	case <-upstreamReached:
		t.Fatal("unfinished 2 MiB body reached the upstream")
	case <-time.After(500 * time.Millisecond):
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-upstreamReached:
	case <-time.After(5 * time.Second):
		t.Fatal("completed 2 MiB body never reached the upstream")
	}
	select {
	case err := <-requestDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("completed 2 MiB request did not finish")
	}
}

// writeUpstreamCertificate follows the deployment's CA and leaf signing
// sequence so Caddy must validate a separate issuer and localhost SAN.
func writeUpstreamCertificate(t *testing.T) (certFile, keyFile, caFile string) {
	t.Helper()
	dir := t.TempDir()
	caKey := filepath.Join(dir, "ca.key")
	caFile = filepath.Join(dir, "ca.pem")
	keyFile = filepath.Join(dir, "upstream.key")
	csrFile := filepath.Join(dir, "upstream.csr")
	extFile := filepath.Join(dir, "ext.cnf")
	certFile = filepath.Join(dir, "upstream.pem")
	commands := [][]string{
		{"genrsa", "-out", caKey, "2048"},
		{"req", "-x509", "-new", "-key", caKey, "-sha256", "-days", "1", "-subj", "/CN=flip upstream CA", "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "keyUsage=critical,keyCertSign,cRLSign", "-out", caFile},
		{"genrsa", "-out", keyFile, "2048"},
		{"req", "-new", "-key", keyFile, "-subj", "/CN=localhost", "-out", csrFile},
		{"x509", "-req", "-in", csrFile, "-CA", caFile, "-CAkey", caKey, "-CAcreateserial", "-days", "1", "-sha256", "-extfile", extFile, "-out", certFile},
	}
	if err := os.WriteFile(extFile, []byte("basicConstraints=CA:FALSE\nkeyUsage=digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:localhost\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range commands {
		if output, err := exec.Command("openssl", args...).CombinedOutput(); err != nil {
			t.Fatalf("openssl %s: %v: %s", args[0], err, output)
		}
	}
	return certFile, keyFile, caFile
}

type caddyProxy struct {
	httpAddr, httpsAddr string
	accessLog           string
	dataDir             string
	client              *http.Client
}

// startCaddy runs deploy/Caddyfile on free loopback ports, issuing from
// Caddy's internal CA instead of ACME, with upstream as flip web's address,
// and returns once Caddy has proxied a request to it.
func startCaddy(t *testing.T, bin, upstream, upstreamCA string) *caddyProxy {
	t.Helper()
	px, output := launchCaddy(t, bin, upstream, upstreamCA, nil)
	px.waitReady(t, output)
	return px
}

func (px *caddyProxy) waitReady(t *testing.T, output *syncBuilder) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		resp, err := px.do("https", caddyHost, "/api/tax-config", nil)
		if err == nil {
			readAndClose(t, resp)
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("caddy never proxied to flip web (last error %v):\n%s", err, output.String())
		}
	}
}

// launchCaddy starts Caddy as startCaddy does, after replacing each key of
// edits in the shipped Caddyfile with its value, without waiting for it.
func launchCaddy(t *testing.T, bin, upstream, upstreamCA string, edits map[string]string) (*caddyProxy, *syncBuilder) {
	t.Helper()
	shipped, err := os.ReadFile(filepath.Join("..", "deploy", "Caddyfile"))
	if err != nil {
		t.Fatal(err)
	}
	httpAddr, httpsAddr, releasePorts := reserveCaddyPorts(t)
	t.Cleanup(releasePorts)
	_, httpPort, _ := net.SplitHostPort(httpAddr)
	_, httpsPort, _ := net.SplitHostPort(httpsAddr)
	dir := t.TempDir()
	px := &caddyProxy{httpAddr: httpAddr, httpsAddr: httpsAddr, accessLog: filepath.Join(dir, "access.log"), dataDir: filepath.Join(dir, "data")}

	config := string(shipped)
	if !strings.Contains(config, "https://127.0.0.1:8443") || !strings.Contains(config, "\n{\n") {
		t.Fatal("deploy/Caddyfile no longer has the upstream or global block this test rewrites")
	}
	config = strings.Replace(config, "https://127.0.0.1:8443", "https://"+upstream, 1)
	config = strings.Replace(config, "\n{\n", fmt.Sprintf("\n{\n\thttp_port %s\n\thttps_port %s\n\tadmin off\n\tlocal_certs\n\tskip_install_trust\n\tstorage file_system %s\n",
		httpPort, httpsPort, px.dataDir), 1)
	for from, to := range edits {
		if !strings.Contains(config, from) {
			t.Fatalf("deploy/Caddyfile no longer contains %q", from)
		}
		config = strings.Replace(config, from, to, 1)
	}
	configFile := filepath.Join(dir, "Caddyfile")
	if err := os.WriteFile(configFile, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "run", "--config", configFile, "--adapter", "caddyfile")
	cmd.Env = []string{
		"HOME=" + dir, "XDG_DATA_HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "PATH=" + os.Getenv("PATH"),
		"FLIP_HOST=" + caddyHost, "ACME_EMAIL=ops@example.com",
		"FLIP_UPSTREAM_CA=" + upstreamCA, "FLIP_ACCESS_LOG=" + px.accessLog,
	}
	output := &syncBuilder{}
	cmd.Stdout, cmd.Stderr = output, output
	releasePorts()
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("caddy output:\n%s", output.String())
		}
	})

	px.client = &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			// Caddy's internal CA is not trusted here; what is under test is
			// the proxy's behavior, and the server name is still sent.
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				target := httpsAddr
				if _, port, _ := net.SplitHostPort(addr); port == "80" {
					target = httpAddr
				}
				return (&net.Dialer{}).DialContext(ctx, network, target)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return px, output
}

// syncBuilder collects a process's output while a test may read it.
type syncBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuilder) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuilder) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Caddy listens on wildcard TCP ports and also starts a UDP listener for
// HTTP/3. Keep all three ports reserved while preparing its config so a
// TCP-only free-port check cannot select a port already in use over UDP.
// The ports come from below the ephemeral range, so no other test's outgoing
// connection takes one between release and Caddy's bind.
func reserveCaddyPorts(t *testing.T) (httpAddr, httpsAddr string, release func()) {
	t.Helper()
	httpListener, err := harness.ListenBelowEphemeral("")
	if err != nil {
		t.Fatal(err)
	}
	httpPort := fmt.Sprint(httpListener.Addr().(*net.TCPAddr).Port)
	for range 50 {
		httpsListener, err := harness.ListenBelowEphemeral("")
		if err != nil {
			httpListener.Close()
			t.Fatal(err)
		}
		httpsPort := fmt.Sprint(httpsListener.Addr().(*net.TCPAddr).Port)
		udpListener, err := net.ListenPacket("udp", ":"+httpsPort)
		if err != nil {
			httpsListener.Close()
			continue
		}
		released := false
		release = func() {
			if released {
				return
			}
			released = true
			udpListener.Close()
			httpsListener.Close()
			httpListener.Close()
		}
		return net.JoinHostPort("127.0.0.1", httpPort), net.JoinHostPort("127.0.0.1", httpsPort), release
	}
	httpListener.Close()
	t.Fatal("could not reserve a Caddy HTTPS port free for both TCP and UDP")
	return "", "", nil
}

// do sends a GET for host, which the client dials on Caddy's HTTP or HTTPS
// listener by scheme; a "Host" entry in headers overrides only the Host
// header, keeping host as the TLS server name.
func (px *caddyProxy) do(scheme, host, path string, headers map[string]string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, scheme+"://"+host+path, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	return px.client.Do(req)
}

func (px *caddyProxy) get(t *testing.T, scheme, host, path string, headers map[string]string) *http.Response {
	t.Helper()
	resp, err := px.do(scheme, host, path, headers)
	if err != nil {
		t.Fatalf("GET %s://%s%s: %v", scheme, host, path, err)
	}
	return resp
}

func (px *caddyProxy) post(t *testing.T, path, body string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "https://"+caddyHost+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := px.client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return resp
}

// TestCaddyCarriesRequestsAcrossAFlipWebRestart restarts flip web behind the
// shipped Caddyfile the way a deploy does -- SIGTERM, wait for the process to
// exit, start the next on the same address -- while Plugin clients and a
// health monitor keep sending requests. Every one is answered, and none with
// a 5xx or a connection error: Caddy holds a request whose connection flip
// web refused until the next process accepts it, and the old process answers
// what it accepted before it exits (docs/deployment.md, What a deploy
// guarantees to requests).
func TestCaddyCarriesRequestsAcrossAFlipWebRestart(t *testing.T) {
	t.Parallel()
	caddyBin := os.Getenv("FLIP_CADDY_BIN")
	if caddyBin == "" {
		t.Skip("FLIP_CADDY_BIN is unset; run `deploy/validate-caddy.sh --bin` and export its path")
	}

	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	certFile, keyFile, caFile := writeUpstreamCertificate(t)
	web := w.StartWeb(t, map[string]string{
		"FLIP_API_BASE":            fw.BaseURL(),
		"FLIP_NOW":                 strconv.FormatFloat(marketFixtureNow, 'f', -1, 64),
		"FLIP_WEB_ORIGIN":          "https://" + caddyHost,
		"FLIP_WEB_TLS_CERT_FILE":   certFile,
		"FLIP_WEB_TLS_KEY_FILE":    keyFile,
		"FLIP_WEB_TRUSTED_PROXIES": "127.0.0.1",
	})
	px := startCaddy(t, caddyBin, strings.TrimPrefix(web.BaseURL, "https://"), caFile)
	baseURL := "https://" + caddyHost
	token := px.connectPlugin(t, recEmailA)

	// Recommendations are the Plugin's POST, which Caddy retries only when
	// flip web refused its connection, so the old process must answer every
	// one it accepted. They go at a pace inside the Account's allowance.
	type call struct{ method, path, body string }
	recommend := call{http.MethodPost, harness.CharacterPath(recUserA, "/recommendations"),
		`{"active_offers":[],"gold":1000000,"slots":8,"membership":"member","f2p_world":false}`}
	quote := harness.CharacterPath(recUserA, fmt.Sprintf("/quote/%d?", recWater)) + quoteOpen + "&membership=member&f2p_world=false"
	reads := []call{
		{method: http.MethodGet, path: "/health"},
		{method: http.MethodGet, path: harness.CharacterPath(recUserA, "/slots")},
		{method: http.MethodGet, path: harness.CharacterPath(recUserA, "/last-buy/554")},
		{method: http.MethodGet, path: quote},
		{method: http.MethodGet, path: "/api/me"},
	}
	var keys atomic.Int64
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	send := func(ctx context.Context, client *http.Client, c call) (int, string, error) {
		req, err := http.NewRequestWithContext(ctx, c.method, baseURL+c.path, strings.NewReader(c.body))
		if err != nil {
			return 0, "", err
		}
		if c.path != "/health" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if c.method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", fmt.Sprintf("00000000-0000-4000-8000-%012d", keys.Add(1)))
		}
		if httptrace.ContextClientTrace(ctx) != nil {
			req.Header.Set("Expect", "100-continue")
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", err
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(body), err
	}
	probe := px.newClient(false)
	defer probe.CloseIdleConnections()
	// The whole mix answers 200 before the restart, once the first
	// generation is in.
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		ready := true
		for _, c := range append(reads, recommend) {
			if status, body, err := send(ctx, probe, c); err != nil || status != http.StatusOK {
				ready = false
				if time.Now().After(deadline) {
					t.Fatalf("%s %s before the restart = %d, %v; want 200: %s", c.method, c.path, status, err, body)
				}
				break
			}
		}
		if ready {
			break
		}
	}

	var (
		mu       sync.Mutex
		failures []string
		sent     int
	)
	stop := make(chan struct{})
	var clients sync.WaitGroup
	defer func() { cancel(); clients.Wait(); px.client.CloseIdleConnections() }()
	run := func(calls []call, every time.Duration) {
		clients.Add(1)
		go func() {
			defer clients.Done()
			client := px.newClient(false)
			defer client.CloseIdleConnections()
			for n := 0; ; n++ {
				select {
				case <-ctx.Done():
					return
				case <-stop:
					return
				case <-time.After(every):
				}
				c := calls[n%len(calls)]

				status, body, err := send(ctx, client, c)
				mu.Lock()
				sent++
				switch {
				case err != nil:
					failures = append(failures, fmt.Sprintf("%s %s: %v", c.method, c.path, err))
				case status != http.StatusOK:
					failures = append(failures, fmt.Sprintf("%s %s = %d: %s", c.method, c.path, status, body))
				}
				mu.Unlock()
			}
		}()
	}
	for i := range 6 {
		run(append(reads[i%len(reads):], reads[:i%len(reads)]...), 10*time.Millisecond)
	}
	run([]call{recommend}, 300*time.Millisecond)
	time.Sleep(500 * time.Millisecond)
	for n := 1; n <= 2; n++ {
		// Caddy acknowledges the headers when it starts buffering the body.
		// A client-side write alone would not prove the proxy received it.
		received := make(chan struct{})
		result := make(chan error, 1)
		web = web.RestartDuring(t, func() {
			trace := &httptrace.ClientTrace{Got100Continue: sync.OnceFunc(func() { close(received) })}
			clients.Add(1)
			go func() {
				defer clients.Done()
				status, body, err := send(httptrace.WithClientTrace(ctx, trace), probe, recommend)
				if err == nil && status != http.StatusOK {
					err = fmt.Errorf("POST recommendations = %d: %s", status, body)
				}
				result <- err
			}()
			select {
			case <-received:
			case err := <-result:
				t.Fatalf("restart %d: POST finished before Caddy acknowledged headers: %v", n, err)
			case <-time.After(5 * time.Second):
				t.Fatalf("restart %d: waiting for Caddy's 100 Continue", n)
			}
		})
		select {
		case err := <-result:
			if err != nil {
				t.Fatalf("restart %d: held POST: %v", n, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("restart %d: waiting for held POST after startup", n)
		}
		time.Sleep(500 * time.Millisecond)
	}
	close(stop)
	clients.Wait()
	if len(failures) > 0 {
		t.Errorf("%d of %d requests failed across the restarts, first:\n%s", len(failures), sent, strings.Join(failures[:min(len(failures), 10)], "\n"))
	}
}

// newClient is a client that reaches caddyHost through Caddy's HTTPS port
// and any other host directly, so a Plugin's loopback callback still lands.
func (px *caddyProxy) newClient(followRedirects bool) *http.Client {
	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Timeout: 90 * time.Second,
		Jar:     jar,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if host, _, _ := net.SplitHostPort(addr); host == caddyHost {
					addr = px.httpsAddr
				}
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			},
		},
	}
	if !followRedirects {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return client
}

// connectPlugin signs email in through Caddy, approves a Plugin Connect for
// it and exchanges the code, returning the Plugin's access token.
func (px *caddyProxy) connectPlugin(t *testing.T, email string) string {
	t.Helper()
	baseURL := "https://" + caddyHost
	browser := px.newClient(true)
	resp := e2eLoginClient(t, browser, baseURL, email, loginFixturePassword)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
		t.Fatalf("login through Caddy = %d: %s", resp.StatusCode, body)
	}
	cb := startLoopbackCallback(t)
	status, body := authorizeAt(t, px.newClient(false), baseURL, pluginBearerAuthorizeQuery(cb.RedirectURI, pluginBearerRequest{email: email}))
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize through Caddy = %d: %s", status, body)
	}
	var created authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	resp = e2ePostJSON(t, browser, baseURL, "/api/auth/authorize/approve", decisionBody(created.RequestID))
	if captured := readAndClose(t, resp); captured != "captured" {
		t.Fatalf("approval through Caddy did not land on the loopback listener: %d %q", resp.StatusCode, captured)
	}
	code := cb.await(t).Get("code")
	status, body, _ = exchangeToken(t, px.newClient(false), baseURL, tokenForm(code, cb.RedirectURI, tokenTestVerifier))
	if status != http.StatusOK {
		t.Fatalf("token exchange through Caddy = %d: %s", status, body)
	}
	var issued tokenSuccessBody
	if err := json.Unmarshal([]byte(body), &issued); err != nil {
		t.Fatal(err)
	}
	return issued.AccessToken
}
