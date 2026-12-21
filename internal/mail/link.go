package mail

// link.go builds the one class of URL this package ever produces: a fixed
// page path under a validated, configured HTTPS origin, with the action
// token in the fragment. LinkBuilder.Link takes no *http.Request and reads
// no header -- it cannot consult a Host, Origin, Referer, or forwarding
// header because none is ever in scope, which is what makes "these links
// cannot be redirected by request data" true by construction rather than by
// a check somewhere that a future edit could remove.
import (
	"fmt"
	"net/url"
	"strings"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// pagePathFor and the fixed page paths it returns live in content.go's
// purposePolicies table, alongside each purpose's subject and body -- one
// table rather than a switch of its own here.

// LinkBuilder composes canonical action links from one validated HTTPS
// origin, fixed at construction. There is no method to override the origin
// per call, which is the other half of "request data cannot influence a
// rendered link": even a caller with a *http.Request in hand has no
// parameter through which to pass it in.
type LinkBuilder struct {
	origin string
}

// NewLinkBuilder validates origin (scheme https, non-empty host, no path,
// query, fragment, or userinfo) and returns a LinkBuilder fixed to it.
func NewLinkBuilder(origin string) (LinkBuilder, error) {
	validated, err := validateOrigin(origin)
	if err != nil {
		return LinkBuilder{}, err
	}
	return LinkBuilder{origin: validated}, nil
}

// Link composes the canonical link for purpose, carrying token in the URL
// fragment: "<origin><path>#<token>". The token is placed after "#" rather
// than in the path or query so that ordinary GET navigation -- a browser
// following the link, an intermediate proxy, a link-preview crawler --
// never transmits it to any server; only client-side script reading
// window.location.hash can see it. Redemption must therefore
// happen through an explicit POST body, never a GET the fragment could be
// mistaken for authorizing.
func (b LinkBuilder) Link(purpose auth.ActionPurpose, token auth.ActionToken) (string, error) {
	path, err := pagePathFor(purpose)
	if err != nil {
		return "", err
	}
	raw := string(token)
	if raw == "" {
		return "", fmt.Errorf("mail: empty action token")
	}
	return b.origin + path + "#" + raw, nil
}

// validateOrigin applies the same canonical-origin format policy
// internal/tradelog/web's SecurityConfig uses for FLIP_WEB_ORIGIN: an
// https:// origin with no path, query, fragment, or userinfo. It is
// duplicated rather than imported from that package because internal/mail
// must not depend on internal/tradelog/web (a lower-level delivery
// boundary importing the HTTP composition layer would invert this
// codebase's package ordering); see docs/architecture.md.
func validateOrigin(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("mail: origin is required, e.g. \"https://flip.example.com\"")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" ||
		u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", fmt.Errorf("mail: origin must be an https:// origin with no path, query, fragment or userinfo")
	}
	return trimmed, nil
}
