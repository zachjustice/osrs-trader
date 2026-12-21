package e2e

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func isolatedWebClient(t *testing.T, proc *harness.WebProcess) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{
		Transport: proc.Client.Transport,
		Jar:       jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func e2eLoginWithClient(t *testing.T, proc *harness.WebProcess, client *http.Client, email string) {
	t.Helper()
	csrfResp, err := client.Get(proc.BaseURL + "/api/auth/csrf")
	if err != nil {
		t.Fatal(err)
	}
	var csrf struct {
		Token string `json:"csrf_token"`
	}
	if err := json.NewDecoder(csrfResp.Body).Decode(&csrf); err != nil {
		t.Fatal(err)
	}
	csrfResp.Body.Close()

	body, _ := json.Marshal(map[string]string{"email": email, "password": loginFixturePassword})
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/login", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", csrf.Token)
	req.Header.Set("Referer", proc.BaseURL+"/login")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login %s = %d: %s", email, resp.StatusCode, got)
	}
}

func TestWebHelpDescribesProtectedSurface(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	root := w.RunRaw(t, "", 0, "--help")
	if root.ExitCode != 0 || !regexp.MustCompile(`(?m)^ +web +`).MatchString(root.Stdout) {
		t.Fatalf("web command not discoverable without an Account: exit=%d stdout=%q stderr=%q", root.ExitCode, root.Stdout, root.Stderr)
	}
	result := w.RunRaw(t, "", 0, "web", "--help")
	if result.ExitCode != 0 {
		t.Fatalf("flip web --help exit = %d; stderr: %s", result.ExitCode, result.Stderr)
	}
	for _, want := range []string{"protected page shells", "administrator-only Swagger", "takes no --user"} {
		if !strings.Contains(result.Stdout, want) {
			t.Errorf("flip web --help missing %q:\n%s", want, result.Stdout)
		}
	}
}

func TestWebPageNavigationUsesBuiltPublicShellsAndSafeReturns(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	proc := w.StartWeb(t, nil)

	loginResp := mustGet(t, proc, "/login")
	loginBody := readAndClose(t, loginResp)
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login = %d: %s", loginResp.StatusCode, loginBody)
	}
	if loginResp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("login Referrer-Policy = %q, want no-referrer", loginResp.Header.Get("Referrer-Policy"))
	}
	asset := regexp.MustCompile(`src="(/assets/[^"]+\.js)"`).FindStringSubmatch(loginBody)
	if len(asset) != 2 {
		t.Fatalf("built login shell does not reference a Vite asset: %s", loginBody)
	}
	assetResp := mustGet(t, proc, asset[1])
	if body := readAndClose(t, assetResp); assetResp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", asset[1], assetResp.StatusCode, body)
	}

	// Home's example opportunities draw their item icons from the public asset tree.
	iconResp := mustGet(t, proc, "/assets/items/death-rune.png")
	if body := readAndClose(t, iconResp); iconResp.StatusCode != http.StatusOK || iconResp.Header.Get("Content-Type") != "image/png" {
		t.Errorf("GET item icon = %d %q: %.80s", iconResp.StatusCode, iconResp.Header.Get("Content-Type"), body)
	}

	if home := mustGet(t, proc, "/"); home.StatusCode != http.StatusOK {
		t.Fatalf("anonymous Home = %d: %s", home.StatusCode, readAndClose(t, home))
	} else {
		home.Body.Close()
	}

	for _, target := range []string{"/account?tab=current", "/account/sessions?tab=current"} {
		resp := mustGet(t, proc, target)
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusSeeOther {
			t.Errorf("GET %s = %d, want 303: %s", target, resp.StatusCode, body)
		}
		if location := resp.Header.Get("Location"); !strings.HasPrefix(location, "/login?return_to=%2F") {
			t.Errorf("GET %s Location = %q, want encoded relative return path", target, location)
		}
	}

	for _, target := range []string{
		"/login?return_to=https%3A%2F%2Fattacker.example%2Fsteal",
		"/login?return_to=%2F%2Fattacker.example%2Fsteal",
		"/login?return_to=%2Faccount%252Fsessions",
		"/login?return_to=%2Faccount%255Csessions",
		"/login?return_to=%2Faccount%252525252Fsessions",
		"/login?return_to=%2Faccount%252525255Csessions",
	} {
		resp := mustGet(t, proc, target)
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
			t.Errorf("GET %s = %d Location %q, want clean /login rejection: %s", target, resp.StatusCode, resp.Header.Get("Location"), body)
		}
	}
	if resp := mustGet(t, proc, "/login?return_to=%2Faccount%2Fsessions%3Ftab%3Dcurrent"); resp.StatusCode != http.StatusOK {
		body := readAndClose(t, resp)
		t.Errorf("safe login return path = %d, want 200: %s", resp.StatusCode, body)
	} else {
		resp.Body.Close()
	}

	for _, target := range []string{"/src/main.jsx", "/not-a-page"} {
		resp := mustGet(t, proc, target)
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusUnauthorized || !contains(body, `"code":"authentication_required"`) {
			t.Errorf("GET %s = %d %s, want unclassified JSON 401", target, resp.StatusCode, body)
		}
	}

	req, _ := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/me", nil)
	req.Header.Set("Accept", "text/html")
	resp, err := proc.Client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("Location") != "" || !contains(body, `"code":"authentication_required"`) {
		t.Errorf("HTML-accepting API request = %d Location %q %s, want JSON 401 without redirect", resp.StatusCode, resp.Header.Get("Location"), body)
	}
}

func TestWebPageNavigationReloadsAccountState(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	const userID = "38383838-3838-4838-8838-383838383838"
	seedLoginFixture(t, w, userID, "navigation@example.com", "pending", false)
	proc := w.StartWeb(t, nil)
	e2eLoginWithClient(t, proc, proc.Client, "navigation@example.com")

	for _, target := range []string{"/account", "/account/sessions"} {
		resp := mustGet(t, proc, target)
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("pending GET %s = %d: %s", target, resp.StatusCode, body)
		}
	}
	root := mustGet(t, proc, "/")
	rootBody := readAndClose(t, root)
	if root.StatusCode != http.StatusOK || !contains(rootBody, `id="root"`) {
		t.Fatalf("pending GET / = %d %s, want the public Home shell", root.StatusCode, rootBody)
	}

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`UPDATE users SET status='active', email_verified_at_ms=1700000000001 WHERE user_id=?`, userID); err != nil {
		t.Fatal(err)
	}
	root = mustGet(t, proc, "/")
	if body := readAndClose(t, root); root.StatusCode != http.StatusOK {
		t.Fatalf("verified GET / = %d: %s", root.StatusCode, body)
	}

	if _, err := db.Exec(`UPDATE users SET status='disabled' WHERE user_id=?`, userID); err != nil {
		t.Fatal(err)
	}
	account := mustGet(t, proc, "/account")
	body := readAndClose(t, account)
	if account.StatusCode != http.StatusSeeOther || account.Header.Get("Location") != "/login?return_to=%2Faccount" {
		t.Errorf("disabled GET /account = %d Location %q: %s", account.StatusCode, account.Header.Get("Location"), body)
	}
}

func TestWebSwaggerRequiresCurrentVerifiedAdministrator(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, "39393939-3939-4939-8939-393939393939", "swagger-pending@example.com", "pending", false)
	seedLoginFixture(t, w, "40404040-4040-4040-8040-404040404040", "swagger-user@example.com", "active", true)
	const adminID = "41414141-4141-4141-8141-414141414141"
	seedLoginFixture(t, w, adminID, "swagger-admin@example.com", "active", true)
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`UPDATE users SET role='admin' WHERE email IN ('swagger-pending@example.com','swagger-admin@example.com')`); err != nil {
		t.Fatal(err)
	}
	proc := w.StartWeb(t, nil)

	anonUI := mustGet(t, proc, "/swagger/index.html")
	anonUI.Body.Close()
	if anonUI.StatusCode != http.StatusSeeOther || anonUI.Header.Get("Location") != "/login?return_to=%2Fswagger%2Findex.html" {
		t.Errorf("anonymous Swagger UI = %d Location %q, want page redirect", anonUI.StatusCode, anonUI.Header.Get("Location"))
	}
	req, _ := http.NewRequest(http.MethodGet, proc.BaseURL+"/swagger/doc.json", nil)
	req.Header.Set("Accept", "text/html")
	anonDoc, err := proc.Client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	anonDocBody := readAndClose(t, anonDoc)
	if anonDoc.StatusCode != http.StatusUnauthorized || anonDoc.Header.Get("Location") != "" || !contains(anonDocBody, `"code":"authentication_required"`) {
		t.Errorf("anonymous Swagger doc = %d Location %q %s, want JSON 401", anonDoc.StatusCode, anonDoc.Header.Get("Location"), anonDocBody)
	}

	pending := isolatedWebClient(t, proc)
	user := isolatedWebClient(t, proc)
	admin := isolatedWebClient(t, proc)
	e2eLoginWithClient(t, proc, pending, "swagger-pending@example.com")
	e2eLoginWithClient(t, proc, user, "swagger-user@example.com")
	e2eLoginWithClient(t, proc, admin, "swagger-admin@example.com")

	assertDenied := func(client *http.Client, target, code string) {
		t.Helper()
		resp, err := client.Get(proc.BaseURL + target)
		if err != nil {
			t.Fatal(err)
		}
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusForbidden || !contains(body, `"code":"`+code+`"`) {
			t.Errorf("GET %s = %d %s, want 403 %s", target, resp.StatusCode, body, code)
		}
		if contains(body, `"swagger"`) || contains(body, `"paths"`) {
			t.Errorf("denied GET %s exposed Swagger document content: %s", target, body)
		}
		if resp.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("denied GET %s Cache-Control = %q, want no-store", target, resp.Header.Get("Cache-Control"))
		}
	}
	for _, target := range []string{"/swagger/index.html", "/swagger/doc.json"} {
		assertDenied(pending, target, "email_verification_required")
		assertDenied(user, target, "administrator_required")
		resp, err := admin.Get(proc.BaseURL + target)
		if err != nil {
			t.Fatal(err)
		}
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("admin GET %s = %d: %s", target, resp.StatusCode, body)
		}
		if target == "/swagger/doc.json" {
			var document struct {
				Swagger string `json:"swagger"`
			}
			if err := json.Unmarshal([]byte(body), &document); err != nil || document.Swagger != "2.0" {
				t.Errorf("Swagger document marker = %q (decode error %v), want 2.0", document.Swagger, err)
			}
		}
	}

	if _, err := db.Exec(`UPDATE users SET role='user' WHERE user_id=?`, adminID); err != nil {
		t.Fatal(err)
	}
	assertDenied(admin, "/swagger/doc.json", "administrator_required")
}

func TestWebPluginAuthorizationBrowserNavigationKeepsOnlyHandle(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	const owner = "62626262-6262-4626-8626-626262626262"
	seedLoginFixture(t, w, owner, "browser-preview@example.com", "active", true)
	proc := w.StartWeb(t, nil)
	client := isolatedWebClient(t, proc)

	query := authorizeQuery("http://127.0.0.1:49152/callback")
	entry, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/auth/authorize?"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	entry.Header.Set("Accept", "text/html,application/xhtml+xml")
	resp, err := client.Do(entry)
	if err != nil {
		t.Fatal(err)
	}
	readAndClose(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("browser entry = %d, want 303", resp.StatusCode)
	}
	if resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("browser entry Referrer-Policy = %q, want no-referrer", resp.Header.Get("Referrer-Policy"))
	}
	page := resp.Header.Get("Location")
	parsed, err := url.Parse(page)
	if err != nil {
		t.Fatal(err)
	}
	handle := parsed.Query().Get("request_id")
	if parsed.Path != "/authorize" || handle == "" || len(parsed.Query()) != 1 || strings.Contains(page, "callback") || strings.Contains(page, "code_challenge") {
		t.Fatalf("browser destination leaked OAuth input or lost handle: %q", page)
	}
	if got := mustGet(t, proc, page); got.StatusCode != http.StatusSeeOther || got.Header.Get("Location") != "/login?return_to="+url.QueryEscape(page) {
		body := readAndClose(t, got)
		t.Fatalf("cold preview = %d Location %q: %s", got.StatusCode, got.Header.Get("Location"), body)
	} else {
		got.Body.Close()
	}
	for _, path := range []string{"/login?return_to=" + url.QueryEscape(page), "/register?request_id=" + url.QueryEscape(handle), "/verify-email"} {
		response := mustGet(t, proc, path)
		body := readAndClose(t, response)
		if response.StatusCode != http.StatusOK || !strings.Contains(body, "id=\"root\"") || response.Header.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("GET %s = %d: %s", path, response.StatusCode, body)
		}
	}
	e2eLoginWithClient(t, proc, client, "browser-preview@example.com")
	response, err := client.Get(proc.BaseURL + page)
	if err != nil {
		t.Fatal(err)
	}
	body := readAndClose(t, response)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "id=\"root\"") {
		t.Fatalf("signed-in preview shell = %d: %s", response.StatusCode, body)
	}
	status, previewBody := previewAt(t, client, proc.BaseURL, handle)
	if status != http.StatusOK || !strings.Contains(previewBody, "browser-preview@example.com") {
		t.Fatalf("preview from browser handle = %d: %s", status, previewBody)
	}
	status, jsonBody := authorizeAt(t, client, proc.BaseURL, query)
	if status != http.StatusOK || !strings.Contains(jsonBody, `"request_id"`) {
		t.Fatalf("API entry contract = %d: %s", status, jsonBody)
	}
}
