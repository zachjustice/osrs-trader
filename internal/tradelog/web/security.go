package web

// security.go is the deployment/transport boundary every route shares: a
// canonical HTTPS origin, the secure-cookie and CSRF signing keys, and the
// set of immediate peers this process trusts to supply forwarded-header
// data. None of it belongs in config.OperatorKeys (that surface is fixed
// trading-strategy knobs, not deployment secrets), so it is its own type,
// sourced from environment variables the operator sets outside any
// checked-in file, and validated once at startup: missing or malformed
// settings fail closed, before a listener binds, exactly like the refusal
// this replaces used to fail before opening a journal.
//
// Loopback development cannot relax production checks, which is why there
// is exactly one validation path here, not a --dev flag that skips it.
// Binding 127.0.0.1 does not change which environment variables are
// required or how they are checked; an operator who wants to run this
// locally sets a real (self-signed is fine) certificate, a real origin
// naming that address, and real random keys, the same as production. See
// e2e's web harness for how tests do this. The one difference a loopback
// origin (IsLoopbackOrigin) makes here is that it is never sent HSTS.
import (
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// SecurityConfig is every deployment/transport setting a real `flip web`
// process needs before it may bind a listener. LoadSecurityConfig is the
// only constructor; there is no zero-value-is-fine default for any field,
// because there is no safe default for a canonical origin, a signing key,
// or a trusted-proxy list -- guessing any of them opens an
// authorization-shaped hole.
type SecurityConfig struct {
	// Addr is the listener bind address, e.g. "127.0.0.1:8443" or
	// ":8443". Not itself a security setting, but required alongside the
	// ones that are: there is no meaningful "valid security config, no
	// address to bind it to" state.
	Addr string

	// Origin is the canonical scheme+host[:port] this deployment is
	// reachable at, e.g. "https://flip.example.com". Every request's
	// effective host/scheme (see effectiveOrigin) must match it exactly.
	Origin string
	scheme string
	host   string

	// TLSCertFile/TLSKeyFile are PEM file paths. HTTPS is mandatory -- there
	// is no plaintext bind mode.
	TLSCertFile string
	TLSKeyFile  string

	// CookieHashKey is a general-purpose 32-byte deployment secret. The
	// Browser session cookie itself needs no signing key --
	// github.com/alexedwards/scs/v2's tokens are opaque random values
	// authenticated by a server-side lookup, not a signed cookie -- so this
	// key is the keyed-hash secret for the login rate limiter's
	// "server-keyed hash of normalized email" identity (see limits.go's
	// hashedEmailKey): a limiter keyed by that hash can never be reversed
	// back to a raw address without this key, so limiter state never
	// retains one.
	CookieHashKey []byte

	// CSRFKey is gorilla/csrf's 32-byte authentication key (see csrf.go).
	CSRFKey []byte

	// TrustedProxies are the immediate peers (by exact address or CIDR)
	// whose X-Forwarded-* headers this process trusts. Empty means "trust
	// nobody", i.e. every request is treated as direct regardless of what it
	// claims; it comes only from the explicit value trustNoProxies, never
	// from an unset variable. See resolveOrigin/resolveClientAddr.
	TrustedProxies []netip.Prefix

	// RecoveryKeys is the versioned keyring that encrypts each Plugin refresh
	// rotation's recovery result (ADR 0012). In production it is
	// the private file named by FLIP_WEB_REFRESH_RECOVERY_KEY_FILE, which must
	// live outside the journal's directory so journal.db and its backups
	// never hold the key (CheckRecoveryKeyLocation). Nil makes every refresh
	// answer 503 rather than issue an unrecoverable rotation.
	RecoveryKeys auth.RecoveryKeys
	// RecoveryKeyFile is that file's path; it is not secret.
	RecoveryKeyFile string
}

// SecurityConfigError is a fail-closed startup error: which setting is
// missing or malformed, and why. Its Error() never includes the offending
// secret value.
type SecurityConfigError struct {
	Field  string
	Reason string
}

func (e *SecurityConfigError) Error() string {
	return fmt.Sprintf("flip web: invalid deployment configuration for %s: %s", e.Field, e.Reason)
}

// Environment variable names for LoadSecurityConfig. Deliberately not CLI
// flags: flags are visible in a process listing (`ps`), and secret values
// must never appear in command output.
const (
	envAddr           = "FLIP_WEB_ADDR"
	envOrigin         = "FLIP_WEB_ORIGIN"
	envTLSCertFile    = "FLIP_WEB_TLS_CERT_FILE"
	envTLSKeyFile     = "FLIP_WEB_TLS_KEY_FILE"
	envCookieHashKey  = "FLIP_WEB_COOKIE_HASH_KEY"
	envCSRFKey        = "FLIP_WEB_CSRF_KEY"
	envTrustedProxies = "FLIP_WEB_TRUSTED_PROXIES"
	envRecoveryKeys   = "FLIP_WEB_REFRESH_RECOVERY_KEY_FILE"

	// envRemovedLocalUser was the unauthenticated loopback mode's selector. It
	// is refused, not ignored, so a deployment that still sets it learns the
	// mode is gone instead of assuming it is on.
	envRemovedLocalUser = "FLIP_WEB_LOCAL_USER_ID"
)

// trustNoProxies is FLIP_WEB_TRUSTED_PROXIES' explicit "trust no peer"
// value. The setting has no default: whether a proxy sits in front is a
// fact about the deployment, and either guess is wrong somewhere -- trusting
// by default lets any client forge its address and origin, and ignoring by
// default rejects or misattributes every proxied request.
const trustNoProxies = "none"

// securityKeyLen is the required decoded length, in bytes, of
// FLIP_WEB_COOKIE_HASH_KEY and FLIP_WEB_CSRF_KEY (64 hex characters each).
// gorilla/csrf documents 32 bytes for its authentication key; the
// not-yet-used cookie-hash key is held to the same bar so both keys are
// validated identically and a future consumer inherits no surprise.
const securityKeyLen = 32

// LoadSecurityConfig reads and validates every FLIP_WEB_* environment
// variable via get (os.Getenv in production; tests inject a map lookup).
// It returns a *SecurityConfigError, never a partially-valid SecurityConfig,
// on any missing or malformed setting.
func LoadSecurityConfig(get func(string) string) (SecurityConfig, error) {
	cfg := SecurityConfig{}

	if strings.TrimSpace(get(envRemovedLocalUser)) != "" {
		return SecurityConfig{}, &SecurityConfigError{envRemovedLocalUser,
			"this setting was removed along with the unauthenticated local RuneLite mode; unset it and connect the Plugin to this server's https origin through the Sidebar"}
	}

	cfg.Addr = strings.TrimSpace(get(envAddr))
	if cfg.Addr == "" {
		return SecurityConfig{}, &SecurityConfigError{envAddr, "required, e.g. \"127.0.0.1:8443\""}
	}

	origin := strings.TrimSpace(get(envOrigin))
	if origin == "" {
		return SecurityConfig{}, &SecurityConfigError{envOrigin, "required, e.g. \"https://flip.example.com\""}
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return SecurityConfig{}, &SecurityConfigError{envOrigin,
			"must be an https:// origin with no path, query, fragment or userinfo, e.g. \"https://flip.example.com\""}
	}
	cfg.Origin = origin
	cfg.scheme = u.Scheme
	cfg.host = u.Host

	cfg.TLSCertFile = strings.TrimSpace(get(envTLSCertFile))
	cfg.TLSKeyFile = strings.TrimSpace(get(envTLSKeyFile))
	if cfg.TLSCertFile == "" || cfg.TLSKeyFile == "" {
		return SecurityConfig{}, &SecurityConfigError{envTLSCertFile + "/" + envTLSKeyFile,
			"both are required PEM file paths"}
	}
	if _, err := tls.LoadX509KeyPair(cfg.TLSCertFile, cfg.TLSKeyFile); err != nil {
		return SecurityConfig{}, &SecurityConfigError{envTLSCertFile + "/" + envTLSKeyFile,
			"could not load as a matching certificate/key pair"}
	}

	cfg.CookieHashKey, err = decodeSecurityKey(get(envCookieHashKey))
	if err != nil {
		return SecurityConfig{}, &SecurityConfigError{envCookieHashKey, err.Error()}
	}
	cfg.CSRFKey, err = decodeSecurityKey(get(envCSRFKey))
	if err != nil {
		return SecurityConfig{}, &SecurityConfigError{envCSRFKey, err.Error()}
	}

	cfg.TrustedProxies, err = parseTrustedProxies(get(envTrustedProxies))
	if err != nil {
		return SecurityConfig{}, &SecurityConfigError{envTrustedProxies, err.Error()}
	}

	cfg.RecoveryKeyFile = strings.TrimSpace(get(envRecoveryKeys))
	if cfg.RecoveryKeyFile == "" {
		return SecurityConfig{}, &SecurityConfigError{envRecoveryKeys,
			"required, the absolute path of a private (chmod 600) file of \"<version> <64 hex characters>\" lines, outside the journal directory"}
	}
	keys, err := auth.LoadRecoveryKeyFile(cfg.RecoveryKeyFile)
	if err != nil {
		return SecurityConfig{}, &SecurityConfigError{envRecoveryKeys, err.Error()}
	}
	cfg.RecoveryKeys = keys

	return cfg, nil
}

// CheckRecoveryKeyLocation fails closed when the recovery key file sits in
// or below the journal's directory. That directory is what holds journal.db
// and its upgrade backups, and a key copied along with them would let the
// copy decrypt recovery results.
func CheckRecoveryKeyLocation(cfg SecurityConfig, journalPath string) error {
	journalDir, err := filepath.Abs(filepath.Dir(journalPath))
	if err != nil {
		return &SecurityConfigError{envRecoveryKeys, "the journal directory cannot be resolved"}
	}
	if resolved, err := filepath.EvalSymlinks(journalDir); err == nil {
		journalDir = resolved
	}
	keyPath := cfg.RecoveryKeyFile
	if resolved, err := filepath.EvalSymlinks(keyPath); err == nil {
		keyPath = resolved
	}
	rel, err := filepath.Rel(journalDir, keyPath)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return &SecurityConfigError{envRecoveryKeys, "must be outside the journal directory and its backups"}
	}
	return nil
}

// decodeSecurityKey requires exactly securityKeyLen bytes of lowercase- or
// uppercase-hex, so a truncated or accidentally-base64 value fails loudly
// rather than silently hashing to a weaker key.
func decodeSecurityKey(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("required, %d bytes hex-encoded (%d hex characters)", securityKeyLen, securityKeyLen*2)
	}
	key, err := hex.DecodeString(raw)
	if err != nil || len(key) != securityKeyLen {
		return nil, fmt.Errorf("must be exactly %d bytes hex-encoded (%d hex characters)", securityKeyLen, securityKeyLen*2)
	}
	return key, nil
}

// parseTrustedProxies parses a comma-separated list of IPs/CIDRs, or
// trustNoProxies alone. Any entry that fails to parse fails the whole list
// rather than silently dropping it, per "malformed trusted forwarding data
// is rejected safely".
func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("required: %q when clients connect directly, or the comma-separated addresses/CIDRs of the reverse proxies in front, e.g. \"127.0.0.1\"", trustNoProxies)
	}
	if strings.EqualFold(raw, trustNoProxies) {
		return nil, nil
	}
	var out []netip.Prefix
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		prefix, err := parseAddrOrCIDR(entry)
		if err != nil {
			return nil, fmt.Errorf("invalid entry %q: not an IP address or CIDR", entry)
		}
		out = append(out, prefix)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("lists no address or CIDR")
	}
	return out, nil
}

func parseAddrOrCIDR(s string) (netip.Prefix, error) {
	if prefix, err := netip.ParsePrefix(s); err == nil {
		return prefix, nil
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

// strictTransportSecurity is the Strict-Transport-Security value for cfg's
// origin, or "" when that origin is loopback: HSTS pins a host on every port,
// so https://localhost:8443 sending it would force every other server on
// localhost to HTTPS for a year. flip owns only its own host, so the value
// never adds includeSubDomains or preload.
func (cfg SecurityConfig) strictTransportSecurity() string {
	if IsLoopbackOrigin(cfg.Origin) {
		return ""
	}
	return "max-age=31536000" // one year
}

// applyBrowserHardeningHeaders sets the headers no response goes without. Nothing
// flip serves is meant to be framed: Stripe Checkout and the Customer portal
// are redirects, and the Plugin opens a full browser. A frame is therefore
// only ever a hostile page overlaying flip to steer a click, worst on
// /authorize, whose Approve POST really is same-origin and so passes CSRF.
// X-Frame-Options covers browsers without CSP frame-ancestors. hsts is empty
// for a loopback origin (SecurityConfig.strictTransportSecurity).
func applyBrowserHardeningHeaders(w http.ResponseWriter, hsts string) {
	h := w.Header()
	h.Set("Content-Security-Policy", "frame-ancestors 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	if hsts != "" {
		h.Set("Strict-Transport-Security", hsts)
	}
}

// IsLoopbackOrigin reports whether origin's host names this machine: localhost
// or a name under it, which RFC 6761 reserves for loopback, or a loopback
// address. It is the one loopback rule for FLIP_WEB_ORIGIN: it decides HSTS
// here and which Stripe key mode billing.LoadOptionalConfig accepts. It trims
// origin itself because some callers pass the raw environment value, which
// LoadSecurityConfig would have trimmed.
func IsLoopbackOrigin(origin string) bool {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

// isTrustedPeer reports whether addr matches one of the configured trusted
// proxies.
func (cfg SecurityConfig) isTrustedPeer(addr netip.Addr) bool {
	for _, prefix := range cfg.TrustedProxies {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// canonicalOriginMiddleware rejects any request whose effective
// scheme+host does not match cfg.Origin exactly. It runs before the policy
// check (wrapping it, see SecureHandler) because an origin mismatch is a
// transport-level problem, not an authorization one: every route, public or
// not, is only ever served at the one canonical origin this process was
// configured for.
func (s *Server) canonicalOriginMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, host, ok := s.security.resolveOrigin(r)
		if !ok {
			if s.writeTokenMiddlewareError(w, r, tokenMalformedDetail) {
				return
			}
			writeErrorCode(w, http.StatusBadRequest, "invalid_forwarding",
				"Request forwarding information is malformed.")
			return
		}
		if scheme != s.security.scheme || !strings.EqualFold(host, s.security.host) {
			if s.writeTokenMiddlewareError(w, r, tokenMalformedDetail) {
				return
			}
			writeErrorCode(w, http.StatusBadRequest, "origin_mismatch",
				"Request does not match this deployment's canonical origin.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// resolveOrigin determines the effective scheme+host for r: request-line
// values (r.Host, whether the connection carried TLS) UNLESS the immediate
// TCP peer (r.RemoteAddr) is a trusted proxy, in which case
// X-Forwarded-Proto/X-Forwarded-Host from that trusted hop are used
// instead. An untrusted peer's forwarded headers are ignored outright,
// never partially honored -- direct untrusted headers cannot alter
// authority.
func (cfg SecurityConfig) resolveOrigin(r *http.Request) (scheme, host string, ok bool) {
	peer, peerOK := hostAddr(r.RemoteAddr)
	if !peerOK || !cfg.isTrustedPeer(peer) {
		scheme = "http"
		if r.TLS != nil {
			scheme = "https"
		}
		return scheme, r.Host, true
	}

	scheme = strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if scheme == "" {
		scheme = "http"
		if r.TLS != nil {
			scheme = "https"
		}
	} else if scheme != "http" && scheme != "https" {
		return "", "", false
	}

	host = strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = r.Host
	}
	if host == "" {
		return "", "", false
	}
	return scheme, host, true
}

// resolveClientAddr is the "nearest untrusted hop" client-address
// resolver, exported for the forwarded-header e2e/unit coverage AC5
// requires. It is not currently consulted by any handler in this build
// (rate limiting and abuse logging are later steps), but the algorithm is
// part of the transport boundary this issue establishes, so it is proven
// here rather than deferred.
//
// Algorithm: if the immediate peer (r.RemoteAddr) is untrusted, its address
// IS the client -- forwarded headers from an untrusted peer are never
// consulted. If the peer is trusted, walk X-Forwarded-For from the
// right (nearest to this process) leftward: each trusted entry is another
// hop inside the trusted chain, and the first entry that is NOT trusted is
// the real client, because anything left of it could have been forged by
// that untrusted party. If every entry in the chain claims to be trusted,
// the leftmost (oldest) entry is used. Any unparsable entry anywhere in a
// trusted chain's X-Forwarded-For rejects the whole request rather than
// guessing.
func (cfg SecurityConfig) resolveClientAddr(remoteAddr, xForwardedFor string) (netip.Addr, bool) {
	peer, ok := hostAddr(remoteAddr)
	if !ok {
		return netip.Addr{}, false
	}
	if !cfg.isTrustedPeer(peer) {
		return peer, true
	}
	xForwardedFor = strings.TrimSpace(xForwardedFor)
	if xForwardedFor == "" {
		return peer, true
	}
	parts := strings.Split(xForwardedFor, ",")
	addrs := make([]netip.Addr, len(parts))
	for i, part := range parts {
		addr, err := netip.ParseAddr(strings.TrimSpace(part))
		if err != nil {
			return netip.Addr{}, false
		}
		addrs[i] = addr
	}
	for i := len(addrs) - 1; i >= 0; i-- {
		if !cfg.isTrustedPeer(addrs[i]) {
			return addrs[i], true
		}
	}
	return addrs[0], true
}

// hostAddr strips a "host:port" (or bare host) string down to its
// netip.Addr, as produced by net/http's r.RemoteAddr.
func hostAddr(hostport string) (netip.Addr, bool) {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr, true
}
