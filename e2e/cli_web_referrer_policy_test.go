package e2e

// The compiled `flip web`, serving the built web/dist shell,
// gives /authorize -- and only /authorize -- a same-origin referrer policy, in
// its header and in the shell's meta tag alike, stated before anything the
// shell loads. Its Approve and Deny forms are native posts, and under
// no-referrer a browser sends them with "Origin: null", which the CSRF check
// refuses. Every other page keeps no-referrer. web/tests/authorize.pw.js
// covers what a real browser then sends from each page.

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// requireShellPolicy holds one page shell response to a single referrer
// policy, stated by the header and by the shell's one meta tag, ahead of
// every script, stylesheet and icon it loads.
func requireShellPolicy(t *testing.T, what string, resp *http.Response, shell, policy string) {
	t.Helper()
	if resp.StatusCode != http.StatusOK || !strings.Contains(shell, `id="root"`) {
		t.Fatalf("%s = %d, want the page shell: %s", what, resp.StatusCode, shell)
	}
	if got := resp.Header.Get("Referrer-Policy"); got != policy {
		t.Errorf("%s Referrer-Policy = %q, want %q", what, got, policy)
	}
	meta := `<meta name="referrer" content="` + policy + `"`
	at := strings.Index(shell, meta)
	if at < 0 || strings.Count(strings.ToLower(shell), "referrer") != 1+strings.Count(policy, "referrer") {
		t.Errorf("%s shell does not state %s exactly once: %s", what, policy, shell)
	}
	for _, tag := range []string{"<script", "<link", "<style"} {
		if i := strings.Index(shell, tag); i < 0 && tag != "<style" {
			t.Errorf("%s shell loads no %s; is it the built shell? %s", what, tag, shell)
		} else if i >= 0 && i < at {
			t.Errorf("%s shell loads %s before its referrer policy: %s", what, tag, shell)
		}
	}
}

func TestWebAuthorizeShellIsTheOnlySameOriginPage(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	const owner = "23823823-8238-4238-8238-238238238238"
	seedLoginFixture(t, w, owner, "referrer-policy@example.com", "active", true)
	proc := w.StartWeb(t, nil)
	client := isolatedWebClient(t, proc)

	entry, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/auth/authorize?"+authorizeQuery("http://127.0.0.1:49152/callback"), nil)
	if err != nil {
		t.Fatal(err)
	}
	entry.Header.Set("Accept", "text/html,application/xhtml+xml")
	resp, err := client.Do(entry)
	if err != nil {
		t.Fatal(err)
	}
	readAndClose(t, resp)
	page := resp.Header.Get("Location")
	if parsed, err := url.Parse(page); err != nil || parsed.Path != "/authorize" {
		t.Fatalf("browser entry Location = %q, want the authorization page", page)
	}

	// Signed out, the page is a same-origin redirect to sign-in, which is an
	// ordinary no-referrer page.
	resp, _ = browserGet(t, client, proc.BaseURL+page)
	login := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || login != "/login?return_to="+url.QueryEscape(page) {
		t.Fatalf("signed-out %s = %d Location %q, want sign-in returning to it", page, resp.StatusCode, login)
	}
	resp, ordinary := browserGet(t, client, proc.BaseURL+login)
	requireShellPolicy(t, "GET "+login, resp, ordinary, "no-referrer")

	e2eLoginWithClient(t, proc, client, "referrer-policy@example.com")
	resp, authorize := browserGet(t, client, proc.BaseURL+page)
	requireShellPolicy(t, "GET "+page, resp, authorize, "same-origin")
	// The same shell otherwise: only the policy differs.
	if want := strings.Replace(ordinary, `content="no-referrer"`, `content="same-origin"`, 1); authorize != want {
		t.Errorf("the authorization shell differs from the ordinary shell beyond its policy:\n%s\nwant\n%s", authorize, want)
	}
	head, err := http.NewRequest(http.MethodHead, proc.BaseURL+page, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = client.Do(head)
	if err != nil {
		t.Fatal(err)
	}
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK || body != "" || resp.Header.Get("Referrer-Policy") != "same-origin" {
		t.Errorf("HEAD %s = %d Referrer-Policy %q body %q", page, resp.StatusCode, resp.Header.Get("Referrer-Policy"), body)
	}

	for _, path := range append([]string{"/register", "/verify-email", "/forgot-password"}, isolationPages...) {
		resp, shell := browserGet(t, client, proc.BaseURL+path)
		requireShellPolicy(t, "GET "+path, resp, shell, "no-referrer")
		if shell != ordinary {
			t.Errorf("GET %s shell differs from the sign-in shell", path)
		}
	}
}
