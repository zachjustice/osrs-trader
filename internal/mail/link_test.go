package mail

import (
	"net/url"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

func mustToken(t *testing.T) auth.ActionToken {
	t.Helper()
	tok, err := auth.NewActionToken()
	if err != nil {
		t.Fatalf("NewActionToken: %v", err)
	}
	return tok
}

func TestLinkBuilderRejectsInvalidOrigins(t *testing.T) {
	for _, origin := range []string{
		"http://flip.example.com",
		"https://flip.example.com/path",
		"https://flip.example.com?q=1",
		"https://flip.example.com#frag",
		"https://user:pass@flip.example.com",
		"",
		"not a url",
	} {
		t.Run(origin, func(t *testing.T) {
			if _, err := NewLinkBuilder(origin); err == nil {
				t.Fatalf("origin %q accepted, want rejected", origin)
			}
		})
	}
}

// TestLinkUsesOnlyTheConfiguredOrigin is the canonical-origin-resistance
// test: LinkBuilder.Link takes no request, header, or Host value at all --
// its only inputs are the purpose and the token -- so the rendered link can
// only ever reflect the origin fixed at construction, whatever that origin
// is. There is no code path by which a hostile Host/Origin/Referer/
// forwarding value could reach it, because there is no parameter for one.
func TestLinkUsesOnlyTheConfiguredOrigin(t *testing.T) {
	origins := []string{
		"https://flip.example.com",
		"https://attacker.example.net",
		"https://flip.example.com:8443",
	}
	tok := mustToken(t)
	for _, origin := range origins {
		b, err := NewLinkBuilder(origin)
		if err != nil {
			t.Fatalf("NewLinkBuilder(%q): %v", origin, err)
		}
		link, err := b.Link(auth.ActionVerifyEmail, tok)
		if err != nil {
			t.Fatalf("Link: %v", err)
		}
		if !strings.HasPrefix(link, origin+pathVerifyEmail+"#") {
			t.Errorf("link = %q, want prefix %q", link, origin+pathVerifyEmail+"#")
		}
	}
}

func TestLinkPathIsFixedPerPurpose(t *testing.T) {
	tok := mustToken(t)
	b, err := NewLinkBuilder("https://flip.example.com")
	if err != nil {
		t.Fatalf("NewLinkBuilder: %v", err)
	}
	cases := []struct {
		purpose auth.ActionPurpose
		path    string
	}{
		{auth.ActionVerifyEmail, pathVerifyEmail},
		{auth.ActionResetPassword, pathResetPassword},
		{auth.ActionChangeEmail, pathChangeEmail},
	}
	for _, c := range cases {
		link, err := b.Link(c.purpose, tok)
		if err != nil {
			t.Fatalf("Link(%s): %v", c.purpose, err)
		}
		u, err := url.Parse(link)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", link, err)
		}
		if u.Path != c.path {
			t.Errorf("purpose %s: path = %q, want %q", c.purpose, u.Path, c.path)
		}
	}
}

func TestLinkRejectsNonIssuablePurpose(t *testing.T) {
	tok := mustToken(t)
	b, err := NewLinkBuilder("https://flip.example.com")
	if err != nil {
		t.Fatalf("NewLinkBuilder: %v", err)
	}
	for _, purpose := range []auth.ActionPurpose{auth.ActionReactivate, auth.ActionPurpose("unknown")} {
		if _, err := b.Link(purpose, tok); err == nil {
			t.Errorf("purpose %q accepted, want rejected", purpose)
		}
	}
}

// TestLinkTokenIsFragmentOnly is the fragment-only-token test: the token
// must appear exactly once, as the URL fragment, never in the path or the
// query string.
func TestLinkTokenIsFragmentOnly(t *testing.T) {
	tok := mustToken(t)
	b, err := NewLinkBuilder("https://flip.example.com")
	if err != nil {
		t.Fatalf("NewLinkBuilder: %v", err)
	}
	link, err := b.Link(auth.ActionResetPassword, tok)
	if err != nil {
		t.Fatalf("Link: %v", err)
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", link, err)
	}
	raw := string(tok)
	if u.Fragment != raw {
		t.Errorf("Fragment = %q, want %q", u.Fragment, raw)
	}
	if u.RawQuery != "" {
		t.Errorf("RawQuery = %q, want empty (token must not appear in the query string)", u.RawQuery)
	}
	if strings.Contains(u.Path, raw) {
		t.Errorf("Path = %q contains the token, want it fragment-only", u.Path)
	}
	if strings.Contains(link, "?"+raw) || strings.Contains(link, "&"+raw) {
		t.Errorf("link %q carries the token as a query parameter", link)
	}
	// The token must appear exactly once (after "#"), not duplicated
	// anywhere else in the rendered string.
	if strings.Count(link, raw) != 1 {
		t.Errorf("token appears %d times in link, want exactly 1", strings.Count(link, raw))
	}
}

func TestLinkRejectsEmptyToken(t *testing.T) {
	b, err := NewLinkBuilder("https://flip.example.com")
	if err != nil {
		t.Fatalf("NewLinkBuilder: %v", err)
	}
	if _, err := b.Link(auth.ActionVerifyEmail, auth.ActionToken("")); err == nil {
		t.Error("empty token accepted, want rejected")
	}
}
