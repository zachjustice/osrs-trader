// Package web serves the flip JSON API and page shells over journal.db.
//
// Two entry points wrap one mux. SecureHandler(), which cmd/flip/web.go binds
// to a real listener, applies the route policy registry (policy.go), the
// canonical-origin and forwarded-header guard, and the shared response
// headers. Handler() is the raw mux with no policy layer: this package's tests
// use it to pin handler correctness, a separate concern from who may reach a
// handler.
//
// A handler reaches journal.db in one of two ways, and the choice is the
// ownership boundary. journalForPrincipal scopes to the authenticated caller
// and backs every personal route SecureHandler serves; no server-wide owner
// exists, and no request input selects one. rawJournal is unscoped, for the
// identity and credential repositories that resolve an Account rather than
// belong to one.
//
// The server reads no local Offer History File, and scores no market: it
// installs the ownerless generations flip scorer publishes (generations.go).
//
// An on-demand Quote still fetches and scores one item, which means calling
// the wiki API that belongs to cmd/flip; importing it here would create a
// cycle. Server instead takes a Market that closes over that one-item path. A
// Server built with no Market still serves every ledger-derived route and
// answers an on-demand Quote with 503, and one built with no generation
// directory answers every market read 503.
package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alexedwards/scs/v2"
	httpSwagger "github.com/swaggo/http-swagger"

	"github.com/zachjustice/osrs-trader/internal/billing"
	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/mail"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
	"github.com/zachjustice/osrs-trader/internal/taxes"
	"github.com/zachjustice/osrs-trader/internal/tradelog/matching"
	_ "github.com/zachjustice/osrs-trader/internal/tradelog/web/docs"
)

// Config is everything NewServer needs to build a Server. JournalPath
// defaults to journal.DefaultJournalPath. Cfg, Market and GenerationDir are
// all optional
// (nil is a legal, deliberately degraded mode -- see the package doc
// comment).
type Config struct {
	JournalPath string
	// WebDist is the Vite production build directory. Production leaves it
	// empty and NewServer locates web/dist beside bin/flip; tests may point at
	// an isolated build fixture. Only the explicitly registered page and asset
	// handlers below can read it.
	WebDist string
	Cfg     *config.Config
	// Market is the on-demand item path an outside-Snapshot Quote takes
	// (market.go). Nil answers those Quotes 503.
	Market Market
	// GenerationDir is the directory flip scorer publishes generations into
	// (FLIP_GENERATION_DIR); StartGenerationLoader installs them. Empty means
	// no generation is ever installed, so every market read answers 503.
	GenerationDir string
	// MarketInterval is the scorer's cycle cadence, and so the age past
	// which a Market Snapshot is stale (snapshot.MaxAgeIntervals of it). Zero
	// selects MarketSnapshotIntervalSeconds; only cmd/flip's hermetic e2e seam
	// (FLIP_MARKET_TICK_SECONDS) sets anything else.
	MarketInterval time.Duration
	Logger         *log.Logger

	// Security is the deployment/transport configuration SecureHandler()
	// enforces: canonical origin, CSRF/cookie keys, trusted proxies (see
	// security.go). The zero value is safe -- every check it drives fails
	// closed on an empty setting -- but only a Server never asked to serve
	// SecureHandler() (i.e. every test using the raw Handler()) should
	// leave it unset; cmd/flip/web.go always resolves a real one via
	// LoadSecurityConfig before constructing a Server.
	Security SecurityConfig

	// Mail is the Account-lifecycle delivery boundary (internal/mail): the
	// transport, the canonical link builder, and the send limiters, all
	// derived from one FLIP_MAIL_* configuration.
	//
	// Its zero value means this deployment has no mail configured, which is
	// a legitimate state rather than a startup failure: `flip web` serves
	// its whole existing surface without ever sending a message, and only
	// the lifecycle routes that must prove something through email answer
	// a uniform 503. A test substitutes a mail.Sink for the transport.
	Mail mail.Service

	// GitSHA is the commit of the running binary -- cmd/flip's own gitSHA()
	// helper (common.go), called once by the `flip web` command and handed
	// in here rather than recomputed by this package. This package cannot
	// import cmd/flip to call that helper itself (see the package doc
	// comment on the import-cycle constraint Market exists to avoid), and the
	// value can't change for the life of a `flip web` process anyway, so
	// resolving it once at construction costs nothing. POST
	// /api/recommendations stamps each Recommendation it saves with this
	// value. Left "" by callers that never save one (most tests);
	// NewServer falls back to "(unknown)", matching gitSHA()'s own fallback
	// for a missing/unreadable git repo.
	GitSHA string

	// ErrorReports receives validated browser failure reports (ADR 0014).
	// Nil means this deployment has no hosted reporting: reports are still
	// validated, then discarded.
	ErrorReports ErrorReports
	Billing      *billing.Client
}

// Server is one running (or not-yet-started) `flip web` instance. Every
// exported method is safe for concurrent use: net/http serves each request
// on its own goroutine. The installed generation's record is guarded by mu.
type Server struct {
	journalPath string
	webDist     string
	journalMu   sync.Mutex
	journal     *journal.Journal
	// openJournal mirrors journal for GET /health, which must not wait on
	// journalMu while an Open or upgrade holds it.
	openJournal atomic.Pointer[journal.Journal]
	// Concurrent health callers wait on the same bounded journal read.
	journalProbeMu   sync.Mutex
	journalProbe     *healthJournalRead
	journalReadiness func(context.Context, *journal.Journal) error
	// openErr and openErrAt remember a failed lazy Open so a request storm
	// does not retry it, and so repeat an upgrade's backup, on every request.
	openErr      error
	openErrAt    time.Time
	openFailures int
	cfg          *config.Config
	market       Market
	generations  *generationLoader
	interval     time.Duration
	logger       *log.Logger
	taxRules     matching.TaxRules

	// security/policies/csrf back SecureHandler() (policy.go, security.go,
	// csrf.go): the deployment origin/keys/trusted-proxy configuration, the
	// per-pattern policy table register() builds, and the constructed
	// gorilla/csrf middleware. Unused by the raw Handler() this package's
	// own behavioral tests exercise.
	security SecurityConfig
	policies map[string]RoutePolicy
	// pluginScopes is registerPluginScope's per-pattern record of the one
	// canonical Plugin scope (journal.PluginScope*) a bearer request must
	// carry to reach that route -- authorizePlugin's 403 check.
	pluginScopes map[string]string
	csrf         func(http.Handler) http.Handler
	// mail is the lifecycle delivery boundary (Config.Mail). Its zero value
	// is "not configured", which email_change_api.go answers with a uniform
	// 503 rather than a half-performed operation whose proof cannot be
	// delivered.
	mail mail.Service
	// sessions/limiters back the Browser login (sessions.go,
	// limits.go): the SCS session manager over browser_sessions, and the
	// bounded login/Account-mutation rate-limiter registries. Both are
	// constructed once in NewServer and live for the server's lifetime,
	// like csrf above.
	sessions *scs.SessionManager
	limits   *limiters
	// gitSHA is what POST /api/recommendations stamps on each saved
	// Recommendation; see Config.GitSHA for why it is resolved once at
	// construction.
	gitSHA string
	// errorReports is Config.ErrorReports; pages is every registered page
	// shell path, the route identifiers a browser failure report may name.
	errorReports ErrorReports
	billing      *billing.Client
	pages        map[string]bool

	mu sync.Mutex
	// lastGeneration is the newest installed generation, for GET /health.
	lastGeneration generationRecord

	// snapshots holds the installed generation's shared Market Snapshots,
	// one per configured tier. POST /api/recommendations reads it through
	// the Store's atomic View.
	snapshots *snapshot.Store
	// quoteEvals is GET /api/quote/{item_id}'s bounded, coalescing,
	// per-generation cache of on-demand Market.EvaluateItem results
	// (quote_evaluations.go). LoadGeneration rotates it; Close shuts it down.
	quoteEvals *quoteEvaluations
	// inFlight bounds the requests SecureHandler works on at once
	// (in_flight.go).
	inFlight                *inFlightBound
	recommendationPreflight *inFlightBound
	// responseDeadline is how long SecureHandler gives a request to begin
	// its response before answering it busy (response_deadline.go).
	responseDeadline time.Duration
	// recommendationKeys serializes POST /api/recommendations requests
	// sharing one Account's Idempotency-Key (recommendations_api.go).
	recommendationKeys requestKeyLocks
	renewalLocks       requestKeyLocks
	// recommendationAbsent is a test seam called each time a Recommendation
	// is built for a key the journal found uncommitted, outside its write
	// lock.
	recommendationAbsent func()
	// quoteAfterServe lets tests place an Offer upload after the Quote's
	// journal transaction commits and before its final access check.
	quoteAfterServe func()

	mux *http.ServeMux
}

// NewServer builds a Server. The journal pool is opened lazily and retained
// for the server's lifetime, on first use by a handler that needs it. This
// keeps non-journal endpoints available when the database is temporarily
// inaccessible, and -- deliberately -- means a Server whose SecureHandler()
// never routes a request to a journal-backed handler never opens journal.db
// at all: no startup import and no journaling background work, so startup
// and background work never read the local Offer History File or create
// personal Recommendations without an authenticated owner. (The generation
// loader, StartGenerationLoader, installs shared Market Snapshots and
// touches no journal row.) Login, identity and session routes reach the
// unscoped identity/session tables (see rawJournal), so a `flip web`
// process serving login opens journal.db on its first such request.
// `flip web` additionally calls OpenJournal at startup, because GET /health
// reports only a pool that already exists and never opens one itself. The
// caller must Close the server on shutdown.
func NewServer(cfg Config) *Server {
	journalPath := cfg.JournalPath
	if journalPath == "" {
		journalPath = journal.DefaultJournalPath
	}
	webDist := cfg.WebDist
	if webDist == "" {
		webDist = defaultWebDist()
	}
	logger := cfg.Logger
	if logger == nil {
		logger = log.Default()
	}
	gitSHA := cfg.GitSHA
	if gitSHA == "" {
		gitSHA = "(unknown)"
	}
	interval := cfg.MarketInterval
	if interval <= 0 {
		interval = MarketSnapshotIntervalSeconds * time.Second
	}
	s := &Server{
		journalPath:             journalPath,
		webDist:                 webDist,
		cfg:                     cfg.Cfg,
		market:                  cfg.Market,
		generations:             newGenerationLoader(cfg.GenerationDir, interval),
		interval:                interval,
		logger:                  logger,
		taxRules:                matching.DefaultTaxRules,
		gitSHA:                  gitSHA,
		security:                cfg.Security,
		mail:                    cfg.Mail,
		csrf:                    newCSRFMiddleware(cfg.Security.CSRFKey),
		limits:                  newLimiters(cfg.Security.CookieHashKey),
		errorReports:            cfg.ErrorReports,
		billing:                 cfg.Billing,
		pages:                   map[string]bool{},
		inFlight:                newInFlightBound(inFlightRequests, inFlightQueue, inFlightWait),
		recommendationPreflight: newInFlightBound(recommendationPreflightRequests, recommendationPreflightQueue, inFlightWait),
		responseDeadline:        defaultResponseDeadline,
	}
	var tiers []int
	if cfg.Cfg != nil {
		tiers = cfg.Cfg.TradeHorizonMinutes
	}
	s.snapshots = snapshot.NewStore(tiers, interval, snapshotClockMs)
	s.quoteEvals = newQuoteEvaluations(func(ctx context.Context, itemID int64, tier int) (*ItemScore, error) {
		return s.market.EvaluateItem(ctx, itemID, tier)
	}, quoteEvaluationConcurrency, quoteCacheMaxEntries)
	s.sessions = newSessionManager(newSessionStore(s))

	s.mux = http.NewServeMux()
	s.routes()
	return s
}

// journalForPrincipal returns the Account-scoped repository for the CALLER
// of this request -- the Principal policy.go attached to the context after
// authorizing the request.
//
// That is the whole of the ownership contract. A `flip web` process
// serves every Account from one journal.db and is started with no --user at
// all, so the owner is resolved here, from an already-authenticated
// Principal: there is no path from a query parameter, header, body field or
// path segment to the identity this scopes to.
//
// The handle is built per request: ForUser is a pure constructor over the
// shared pool (no round trip, see journal.Journal.ForUser), and a
// per-request value cannot outlive the request that authorized it.
func (s *Server) journalForPrincipal(ctx context.Context) (*journal.UserJournal, error) {
	u := principalFromContext(ctx)
	if u == nil {
		return nil, errNoPrincipal
	}
	j, err := s.rawJournal()
	if err != nil {
		return nil, err
	}
	return j.ForUser(u.UserID)
}

// errNoPrincipal is journalForPrincipal's refusal when nothing authorized
// the request. Through SecureHandler this is unreachable (the policy layer
// answers first), but the raw, policy-free Handler() this package's own
// regression suite uses has no such layer, so a personal handler must fail
// closed rather than dereference a nil Principal or fall back to an owner.
var errNoPrincipal = errors.New("web: this request has no authenticated Account")

// rawJournal opens (if needed) and returns the server's raw *journal.Journal,
// unscoped to any Account. It is what the login/session/identity
// code reaches: Accounts and Sessions have no single owner to bind, unlike
// every personal repository journalForPrincipal hands out. Both methods share
// the same lazily-opened pool (openJournalLocked) and the same journalMu, so
// a server never opens journal.db twice regardless of which one a handler
// calls first.
func (s *Server) rawJournal() (*journal.Journal, error) {
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	return s.openJournalLocked()
}

// openJournalLocked opens the pool on first use and caches it on s.journal.
// Callers must hold s.journalMu.
func (s *Server) openJournalLocked() (*journal.Journal, error) {
	if s.journal != nil {
		return s.journal, nil
	}
	if s.openErr != nil && time.Since(s.openErrAt) < openRetryCooldown(s.openFailures) {
		return nil, s.openErr
	}
	// The operator configuration is the Personal preferences template every
	// Account registered here (or upgraded on this open) copies; without one
	// the journal uses the code defaults. cmd/flip refuses at startup a
	// configuration that cannot seed a record.
	var opts []journal.Option
	if s.cfg != nil {
		opts = append(opts, journal.WithOperatorConfig(s.cfg))
	}
	opened, err := journal.Open(s.journalPath, opts...)
	if err != nil {
		// Opening an older journal writes a full backup before it upgrades,
		// so an upgrade that keeps failing must not be retried by every
		// (possibly unauthenticated) request that reaches the journal.
		s.openErr, s.openErrAt = err, time.Now()
		s.openFailures++
		return nil, err
	}
	s.openErr, s.openFailures = nil, 0
	s.journal = opened
	s.openJournal.Store(opened)
	return opened, nil
}

// openRetryCooldown is how long a failed lazy journal Open is remembered
// before the next request may try again: 5 seconds after the first failure,
// doubling with each consecutive one up to 5 minutes, so a persistently failing
// upgrade writes a backup every few minutes rather than every few seconds.
func openRetryCooldown(failures int) time.Duration {
	d := 5 * time.Second
	for i := 1; i < failures && d < 5*time.Minute; i++ {
		d *= 2
	}
	return min(d, 5*time.Minute)
}

// Close shuts down on-demand Quote evaluation -- canceling every in-flight
// evaluation and waiting until each has released its waiters -- and closes
// the journal connection pool owned by the server. Call it only after the
// HTTP server and the generation loader have stopped.
func (s *Server) Close() error {
	s.quoteEvals.close()
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	if s.journal == nil {
		return nil
	}
	s.openJournal.Store(nil)
	err := s.journal.Close()
	s.journal = nil
	return err
}

// OpenJournal opens the journal pool now rather than on the first request
// that needs it, so GET /health has a pool to read from the moment the
// server starts serving. A failure is remembered like any lazy Open's, and
// the next request that needs the journal retries it after the cooldown.
func (s *Server) OpenJournal() error {
	_, err := s.rawJournal()
	return err
}

// Handler returns the Server's http.Handler, for use with httptest or a
// real http.Server.
func (s *Server) Handler() http.Handler { return s.mux }

// routes is the ONE centralized route registry: every
// pattern below is classified through register() (policy.go) with an
// explicit RoutePolicy, and there is no other call to s.mux.HandleFunc/
// s.mux.Handle anywhere in this package. See policy.go's package doc
// comment for how SecureHandler() enforces these policies and why the raw
// Handler() this package's tests use does not.
//
// GET /api/tax-config, the login/CSRF entry points, /login and the Vite
// assets are PolicyPublic. The approved page shells use page-specific
// policies so missing authentication redirects only browser navigation;
// API routes continue to return JSON errors regardless of Accept headers.
//
// POST /api/import and GET /api/recommendations are gone outright, with no
// compatibility registration.
//
// Every Portfolio route resolves the path's Character inside the caller's
// Account before it reads or writes trading records. A path matching no
// registered route is denied (see each policy's doc comment in policy.go).
func (s *Server) routes() {
	s.register("GET /api/tax-config", PolicyPublic, s.handleTaxConfig)
	// Public so an uptime monitor needs no credential; the handler itself
	// decides whether the caller also gets administrator detail (health.go).
	s.register("GET "+healthPath, PolicyPublic, s.handleHealth)
	s.register("GET /api/auth/csrf", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleCSRFToken))
	s.register("POST /api/auth/login", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleLogin))
	// The loopback PKCE authorization entry point
	// (authorize_api.go). PolicyPublic and unconditionally so -- it is
	// opened by the RuneLite Plugin's external browser before anybody is
	// necessarily signed in, never consults a Browser session, and creates
	// only an unowned pending request. A plain GET, no CSRF: it takes no
	// cookie-authenticated action to protect.
	s.register("GET /api/auth/authorize", PolicyPublic, s.handleAuthorize)
	// The read-only preview of that same pending request
	// (preview_api.go). PolicyVerifiedBrowser -- unlike the entry point
	// above, deciding what a caller may learn about a pending request
	// requires knowing who they are and that their Account clears the same
	// bar as every other verified personal route; a pending or unverified
	// Account gets the ordinary email_verification_required denial rather
	// than a preview.
	s.register("GET /api/auth/authorize/preview", PolicyVerifiedBrowser, s.handlePreviewAuthorization)
	s.register("POST /api/auth/authorize/approve", PolicyVerifiedBrowser, wrapHandlerFunc(limitBodyBeforeCSRF(maxAuthorizationDecisionBodyBytes), wrapHandlerFunc(s.csrf, s.handleApproveAuthorization)))
	s.register("POST /api/auth/authorize/deny", PolicyVerifiedBrowser, wrapHandlerFunc(limitBodyBeforeCSRF(maxAuthorizationDecisionBodyBytes), wrapHandlerFunc(s.csrf, s.handleDenyAuthorization)))
	// The code exchange (token_api.go). PolicyPublic, and with no
	// CSRF wrapper -- deliberately, in both cases. The credential this route
	// requires is the authorization code itself plus the PKCE verifier it was
	// bound to, which is exactly why it cannot be Browser-authenticated: the
	// caller is the Plugin's own HTTP client, which holds no cookie and never
	// will. It REFUSES a cookie (and any Authorization header) rather than
	// ignoring one, so "does not use cookie identity" is a check, not an
	// omission -- and with no cookie-authenticated action to protect, a CSRF
	// token would guard nothing.
	s.register("POST /api/auth/token", PolicyPublic, s.handleTokenExchange)
	// The refresh-credential logout (token_revoke_api.go). Public and
	// without CSRF for the same reasons: the refresh credential in the body is
	// the only credential, a cookie or Authorization header is refused, and it
	// can end only the family that credential belongs to.
	s.register("POST /api/auth/revoke", PolicyPublic, s.handleTokenRevoke)
	// ADR 0014's relay to hosted error reporting (client_errors_api.go).
	// Public and without CSRF so a failing page can still report; it refuses
	// credentials, and its own per-address budget bounds what an anonymous
	// caller can forward.
	s.register("POST /api/client-errors", PolicyPublic, s.handleClientError)
	// The registration (registration_api.go). PolicyPublic because
	// nobody is signed in yet by definition, and CSRF-protected like every
	// other public mutation: the handler infers no account identity from the
	// request beyond the address it is asked to mail, and creates no session.
	s.register("POST /api/auth/register", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleRegister))
	// The standalone resend (verification_api.go), public for the
	// same reason and with the same CSRF requirement: it names an address
	// rather than a caller, and the only thing it can produce is a message to
	// the address a pending Account already holds.
	s.register("POST /api/auth/email/verification", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleRequestVerification))
	// The redemption (verification_api.go). PolicyPublic like the
	// change-confirmation below and for the same reason: whoever opened the
	// link out of a mailbox is not signed in as anyone, and the redeemed
	// token -- not a session, a header, or a body field -- is what names the
	// Account it activates. It creates no session either, so a caller that
	// DOES hold one is neither required to nor affected by it.
	s.register("POST /api/auth/email/verify", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleVerifyEmail))
	// The bearer authentication: POST /api/auth/logout additionally
	// accepts a Plugin bearer token (PolicyBrowserOrPlugin, any scope --
	// ending one's own session, like GET /api/me's identity lookup, is not a
	// capability), and takes no CSRF token on that branch at all
	// (csrfUnlessPlugin) since a bearer request carries no cookie to protect.
	s.register("POST /api/auth/logout", PolicyBrowserOrPlugin, s.csrfUnlessPlugin(s.handleLogout))
	// The bearer authentication: GET /api/me additionally accepts a Plugin
	// bearer token, any scope (PolicyBrowserOrPlugin). Every other Browser
	// route above and below stays PolicyBrowser/PolicyVerifiedBrowser: a
	// Plugin credential is an alternative to a Browser session only on the
	// routes that explicitly name it.
	s.register("GET /api/me", PolicyBrowserOrPlugin, s.handleMe)
	s.register("PUT /api/me/profile", PolicyBrowser, wrapHandlerFunc(s.csrf, s.handleUpdateProfile))
	// The email change (email_change_api.go). The request is
	// PolicyBrowser -- a pending Account may correct the address it is
	// waiting on a verification link at -- while the confirmation is
	// PolicyPublic, because whoever follows a link out of a mailbox is not
	// signed in as anyone: the redeemed token, not a session, is what names
	// the Account. Both are CSRF-protected.
	s.register("POST /api/me/email", PolicyBrowser, wrapHandlerFunc(s.csrf, s.handleRequestEmailChange))
	s.register("POST /api/auth/email/change-confirm", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleConfirmEmailChange))
	// The password change (password_api.go), PolicyBrowser for the same
	// reason as the profile route above: a pending Account must be able to
	// replace a password it suspects is compromised without first completing a
	// mail round trip. The handler proves the current password itself.
	s.register("PUT /api/me/password", PolicyBrowser, wrapHandlerFunc(s.csrf, s.handleChangePassword))
	// A pending Account can evict sessions it does not control.
	s.register("POST /api/me/sign-out-everywhere", PolicyBrowser, wrapHandlerFunc(s.csrf, s.handleSignOutEverywhere))
	// The forgotten-password recovery (password_reset_api.go), both
	// PolicyPublic for the same reason the email-change confirmation is:
	// nobody requesting or redeeming a reset link is signed in as anyone,
	// and the redeemed token -- not a session -- names the Account.
	s.register("POST /api/auth/password/reset-request", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleRequestPasswordReset))
	s.register("POST /api/auth/password/reset", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleResetPassword))
	s.register("GET /api/sessions", PolicyBrowser, s.handleSessions)
	s.register("DELETE /api/sessions/{id}", PolicyBrowser, wrapHandlerFunc(s.csrf, s.handleDeleteSession))
	// The Linked-device visibility and revocation: GET /api/devices
	// is Browser-only (pending Accounts included, matching every other
	// session-management route), and DELETE /api/devices/{id} additionally
	// requires CSRF, since -- unlike a Plugin session -- a device has no
	// bearer-authenticated caller of its own that could revoke it.
	s.register("GET /api/devices", PolicyBrowser, s.handleListDevices)
	s.register("DELETE /api/devices/{id}", PolicyBrowser, wrapHandlerFunc(s.csrf, s.handleDeleteDevice))

	// The intentionally small page map. There is no catch-all SPA
	// route: a future page must be registered and classified here before the
	// build can serve it. Likewise, only Vite's /assets subtree and favicon
	// are public; source files and arbitrary web/dist paths are unreachable.
	// A browser navigating to an unregistered page path receives the same
	// data-free shell as a 404 (serveNotFoundShell) so the client
	// renders its not-found view; that reaches no handler and never answers
	// an /api path.
	s.registerPage("/login", PolicyPublic)
	s.registerPage("/register", PolicyPublic)
	s.registerPage("/verify-email", PolicyPublic)
	// The path the email-change confirmation mail links to. Its
	// token rides in the fragment, which the page strips; the no-referrer
	// policy in handlePageShell keeps it from any outbound request too.
	s.registerPage("/change-email/confirm", PolicyPublic)
	// The recovery pages. /reset-password is where the emailed link
	// lands; /reactivate is static and nothing links to it.
	s.registerPage("/forgot-password", PolicyPublic)
	s.registerPage("/reset-password", PolicyPublic)
	s.registerPage("/reactivate", PolicyPublic)
	s.registerPage("/authorize", PolicyBrowserPage)
	s.register("GET /assets/{path...}", PolicyPublic, s.handleAsset)
	s.register("GET /favicon.svg", PolicyPublic, s.handleFavicon)
	// Home is a public, data-free shell. Personal APIs remain verified-only.
	s.registerPage("/", PolicyPublic)
	s.registerPage("/account", PolicyBrowserPage)
	s.registerPage("/account/identity", PolicyBrowserPage)
	s.registerPage("/account/sessions", PolicyBrowserPage)
	s.registerPage("/account/devices", PolicyBrowserPage)
	// Legacy Account URLs reach the matching inline section. A pending
	// Account may use all three, like the APIs behind them.
	s.registerPage("/account/profile", PolicyBrowserPage)
	s.registerPage("/account/password", PolicyBrowserPage)
	s.registerPage("/account/email", PolicyBrowserPage)
	// The History page admits a pending Account so it can render verification
	// guidance. Character Portfolio reads and writes still require verification.
	s.registerPage("/history", PolicyBrowserPage)
	// Where the Plugin sends the Account holder to confirm a detected
	// Character. Like /history it admits a pending Account for verification
	// guidance; the connection routes behind it are verified-only.
	s.registerPage("/characters/confirm", PolicyBrowserPage)
	// The Personal preferences page. Like the workspace, its
	// shell admits a pending Account, which the client shows verification
	// guidance; GET and PUT /api/preferences stay verified-only.
	s.registerPage("/settings", PolicyBrowserPage)
	// The billing destination the Plugin opens for the Free allowance. Its
	// shell admits a pending Account like /settings; GET /api/billing stays
	// verified-only.
	s.registerPage("/billing", PolicyPublic)

	// The read side of Personal preferences; the PUT replaces the record
	// behind the verified-Browser policy plus CSRF, with no Plugin
	// alternative. A Plugin holding recommendations:read may read it too;
	// the handler binds to the Principal either credential resolved.
	// Preferences are the Account's, shared by its Characters.
	s.registerBrowserOrPluginScope("GET /api/preferences", journal.PluginScopeRecommendationsRead, s.handlePreferences)
	s.register("PUT /api/preferences", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handlePutPreferences))

	// Every Portfolio route is served under the Character it belongs to,
	// resolved as Principal -> Account -> owned Character -> Portfolio
	// (ownedPortfolio). Reaching a Character never stands in for a
	// credential: each route keeps the policy, scope and CSRF handling it
	// had before Characters existed.
	const prefix = "/api/characters/{character_id}"
	// The owned Offer ledger (offers_api.go): a verified Browser caller reaches
	// these three through SecureHandler, and each reads or writes ONLY the
	// Portfolio of the Principal that policy layer authorized. The override
	// write is CSRF-protected here, innermost of the policy middleware, so
	// authentication and current Account eligibility are checked before the
	// token is (see csrf.go). A Plugin holding trades:read reads its own
	// last-buy price and Flips too; both handlers bind to the Principal either
	// credential resolved.
	s.registerBrowserOrPluginScope("GET "+prefix+"/last-buy/{item_id}", journal.PluginScopeTradesRead, s.handleLastBuy)
	s.register("GET "+prefix+"/offers", PolicyVerifiedBrowser, s.handleGetOffers)
	s.register("PUT "+prefix+"/overrides/{uuid}", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handleSetOverride))

	// The derived history (flips.go): realized Flips, daily
	// cashflow and the item ranking, each FIFO-matched from ONLY the
	// Portfolio of the Principal this policy authorized. Reads, so no CSRF.
	s.registerBrowserOrPluginScope("GET "+prefix+"/flips", journal.PluginScopeTradesRead, s.handleFlips)
	s.register("GET "+prefix+"/timeseries", PolicyVerifiedBrowser, s.handleTimeseries)
	s.register("GET "+prefix+"/history", PolicyVerifiedBrowser, s.handleHistory)
	s.register("GET "+prefix+"/top-items", PolicyVerifiedBrowser, s.handleTopItems)

	// The caller's personal Quote for one item (quote_api.go),
	// for a verified Browser or a Plugin holding recommendations:read. A
	// read, so neither credential carries a CSRF token.
	s.registerBrowserOrPluginScope("GET "+prefix+"/quote/{item_id}", journal.PluginScopeRecommendationsRead, s.handleQuote)
	// Owned, idempotent Decisions (decisions.go), for a verified
	// Browser plus CSRF or a Plugin holding decisions:write (no cookie, so no
	// CSRF). recommendations:read alone does not reach it. The Character
	// is resolved before the body cap, then CSRF runs before the handler.
	s.registerBrowserOrPluginScope("POST "+prefix+"/decisions", journal.PluginScopeDecisionsWrite,
		s.withResolvedPortfolio("could not record decision",
			wrapHandlerFunc(limitBodyBeforeCSRF(maxDecisionsBodyBytes), s.csrfUnlessPlugin(s.handleDecisions))))
	// Personal Recommendations (recommendations_api.go), for a
	// verified Browser plus CSRF or a Plugin holding recommendations:read
	// (which carries no cookie, so no CSRF). The Character is resolved
	// before the body cap, then CSRF runs before the handler.
	s.registerBrowserOrPluginScope("POST "+prefix+"/recommendations", journal.PluginScopeRecommendationsRead,
		s.withResolvedPortfolio("could not create recommendations",
			wrapHandlerFunc(limitBodyBeforeCSRF(maxRecommendationsBodyBytes), s.csrfUnlessPlugin(s.handleRecommendations))))

	// The offer uploads stay PolicyPlugin, unlike quote/decisions/
	// recommendations above: both accept Plugin bearer credentials only,
	// with the fixed offers:write scope.
	s.registerPluginScope("POST "+prefix+"/offers", journal.PluginScopeOffersWrite, withPluginPrincipal(s.handleMergeParents))
	s.registerPluginScope("POST "+prefix+"/offer-observations", journal.PluginScopeOffersWrite, withPluginPrincipal(s.handleMergeObservations))
	s.registerPluginScope("GET "+prefix+"/slots", journal.PluginScopeTradesRead, s.handleGetSlots)
	// The Plugin's upgrade and fix-payment actions (billing_plugin_context.go)
	// store an opaque purchase context for the Character first, so the
	// Browser reaches billing with that Character in context without ever
	// holding the bearer. A Plugin that may ask for advice may ask for it.
	s.registerPluginScope("POST "+prefix+"/billing-contexts", journal.PluginScopeRecommendationsRead,
		withPluginPrincipal(s.handlePluginBillingContext))

	// The old unscoped Portfolio paths answer only "client update required".
	// A client that still calls them predates Characters, and serving it any
	// one Character's Portfolio -- even the Primary character's -- would
	// write evidence or show advice under a Character it never named. The
	// answer is public and carries no data, so it says nothing about the
	// caller or any Account.
	for _, pattern := range legacyPortfolioRoutes {
		s.register(pattern, PolicyPublic, handleClientUpdateRequired)
	}

	// Detection resolves the calling Plugin's logged-in Character inside its
	// Account; like GET /api/me it is identity, not a capability, so it needs
	// a live Plugin session and no scope.
	s.register("POST /api/character-detections", PolicyPluginSession, withPluginPrincipal(s.handleCharacterDetection))

	// The Account's linked Characters (characters_api.go): a verified Browser
	// reads only the Characters of its own Account, so a read needs no CSRF.
	s.register("GET /api/characters", PolicyVerifiedBrowser, s.handleListCharacters)

	// The billing summary (billing_api.go) is the Account's own, read by its
	// verified Browser alone; a read needs no CSRF.
	s.register("GET /api/billing", PolicyVerifiedBrowser, s.handleBilling)
	s.register("POST /api/billing/preview", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handleBillingPreview))
	s.register("POST /api/billing/contexts", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleCreateBillingContext))
	s.register("GET /api/billing/contexts/{handle}", PolicyVerifiedBrowser, s.handleGetBillingContext)
	s.register("POST /api/billing/checkout", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handleBillingCheckout))
	s.register("POST /api/billing/increases/preview", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handleIncreasePreview))
	s.register("POST /api/billing/increases", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handleIncrease))
	s.register("POST /api/billing/reductions/preview", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handleReductionPreview))
	s.register("POST /api/billing/reductions", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handleReduction))
	s.register("POST /api/billing/renewal/preview", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handleRenewalPreview))
	s.register("POST /api/billing/renewal", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handleRenewal))
	s.register("GET /api/billing/purchases/{id}", PolicyVerifiedBrowser, s.handleBillingPurchase)
	s.register("POST /api/billing/purchases/{id}/reconcile", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handleBillingReconcile))
	s.register("POST /api/billing/portal", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handleBillingPortal))
	s.register("POST /api/billing/stripe-webhook", PolicyStripeSignature, s.handleStripeWebhook)

	// A pending connection (character_connections_api.go) is read and
	// confirmed only by the verified Browser of the Account whose Plugin
	// detected it; the handle is resolved inside that Account. Confirming
	// links and may assign a slot, so it takes CSRF.
	s.register("GET /api/character-connections/{handle}", PolicyVerifiedBrowser, s.handleCharacterConnection)
	s.register("POST /api/character-connections/{handle}/confirm", PolicyVerifiedBrowser,
		wrapHandlerFunc(limitBodyBeforeCSRF(maxAssignmentBodyBytes), wrapHandlerFunc(s.csrf, s.handleConfirmCharacterConnection)))

	// Assignment and Primary changes (character_assignment_api.go) belong to
	// the Account holder's verified Browser alone, each CSRF-protected. The
	// assignment routes resolve the Character before the body cap and CSRF,
	// so an unknown or foreign Character answers 404 whatever else was sent.
	s.register("PUT "+prefix+"/assignment", PolicyVerifiedBrowser,
		s.withResolvedPortfolio("could not change the assignment",
			wrapHandlerFunc(limitBodyBeforeCSRF(maxAssignmentBodyBytes), wrapHandlerFunc(s.csrf, s.handlePutAssignment))))
	s.register("DELETE "+prefix+"/assignment", PolicyVerifiedBrowser,
		s.withResolvedPortfolio("could not release the assignment", wrapHandlerFunc(s.csrf, s.handleDeleteAssignment)))
	s.register("PUT /api/me/primary-character", PolicyVerifiedBrowser,
		wrapHandlerFunc(limitBodyBeforeCSRF(maxAssignmentBodyBytes), wrapHandlerFunc(s.csrf, s.handlePutPrimaryCharacter)))

	// Swagger is operational administration data, not a public API catalog.
	// The UI entry points use page navigation semantics, while doc.json is a
	// data request and therefore always receives JSON 401/403 errors. The
	// subtree registration protects the UI's own assets and any alternate
	// path the upstream handler recognizes; exact entries make the two public
	// contract paths independently auditable in the policy inventory.
	s.register("GET /swagger/doc.json", PolicyAdmin, httpSwagger.WrapHandler)
	s.register("GET /swagger/index.html", PolicyAdminPage, httpSwagger.WrapHandler)
	s.register("GET /swagger/", PolicyAdminPage, httpSwagger.WrapHandler)
}

// registerPage registers one page shell and records its path as a route a
// browser failure report may name. "/" is the exact-match home pattern.
func (s *Server) registerPage(path string, policy RoutePolicy) {
	pattern := "GET " + path
	if path == "/" {
		pattern = "GET /{$}"
	}
	s.pages[path] = true
	s.register(pattern, policy, s.handlePageShell)
}

// handlePageShell serves one data-free Vite shell for every explicitly
// registered page. The shell contains no Account/session state; React resolves
// authorization previews through authenticated APIs after the page loads.
// An unsafe return_to is stripped before the login shell, or the registration
// and recovery shells that carry it onward to login, is served so client code
// can never accidentally consume an attacker-controlled destination.
// Every page but /authorize is served under no-referrer (web/README.md's
// referrer policy; web/src/infrastructure/referrer-policy.ts is the client's copy).
func (s *Server) handlePageShell(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/authorize" {
		s.serveAuthorizeShell(w, r)
		return
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.URL.Path == "/login" || r.URL.Path == "/register" || r.URL.Path == "/forgot-password" {
		values, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(values["return_to"]) > 1 ||
			(len(values["return_to"]) == 1 && !safeReturnDestination(values["return_to"][0])) {
			http.Redirect(w, r, r.URL.Path, http.StatusSeeOther)
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	http.ServeFile(w, r, filepath.Join(s.webDist, "index.html"))
}

// serveAuthorizeShell serves the page shell for /authorize under
// Referrer-Policy: same-origin instead of no-referrer. Its Approve and Deny
// buttons are plain form POSTs, and under no-referrer a browser sends such a
// POST with "Origin: null" and no Referer, which gorilla/csrf rejects as a
// foreign origin. same-origin keeps the real Origin on those POSTs and still
// sends nothing to another origin; the decision's 303 to the loopback callback
// sets its own no-referrer. The shell's meta tag overrides the header, so it
// is rewritten too, and a shell that cannot be rewritten is not served.
func (s *Server) serveAuthorizeShell(w http.ResponseWriter, r *http.Request) {
	shell, err := os.ReadFile(filepath.Join(s.webDist, "index.html"))
	if err != nil {
		writeError(w, http.StatusNotFound, "This page does not exist.")
		return
	}
	shell, err = authorizeShell(shell)
	if err != nil {
		s.logger.Printf("flip web: /authorize shell: %v", err)
		writeError(w, http.StatusInternalServerError, "This page is unavailable.")
		return
	}
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method != http.MethodHead {
		_, _ = w.Write(shell)
	}
}

// The built shell's one policy statement, as web/index.html writes it and
// Vite keeps it, and its /authorize replacement.
var (
	shellNoReferrerMeta = []byte(`<meta name="referrer" content="no-referrer" />`)
	shellSameOriginMeta = []byte(`<meta name="referrer" content="same-origin" />`)
	shellResourceTags   = []string{"<script", "<link", "<style", "<img", "<iframe", "<object", "<embed", "<base"}
)

// authorizeShell rewrites the shell's referrer meta to same-origin. It fails
// unless the shell names a referrer policy exactly once, as no-referrer, and
// states it before any element that loads a resource: otherwise the header
// and meta would contradict each other, or a resource would load under the
// wrong policy.
func authorizeShell(shell []byte) ([]byte, error) {
	lower := bytes.ToLower(shell)
	// The tag says "referrer" twice; any other mention, in any case, could be
	// a second policy.
	if bytes.Count(lower, []byte("referrer")) != 2 || bytes.Count(shell, shellNoReferrerMeta) != 1 {
		return nil, errors.New("the shell does not state no-referrer exactly once")
	}
	at := bytes.Index(shell, shellNoReferrerMeta)
	for _, tag := range shellResourceTags {
		if i := bytes.Index(lower, []byte(tag)); i >= 0 && i < at {
			return nil, fmt.Errorf("the shell's %s precedes its referrer policy", tag)
		}
	}
	return bytes.Replace(shell, shellNoReferrerMeta, shellSameOriginMeta, 1), nil
}

// serveNotFoundShell answers an unknown page navigation (policy.go's
// isUnknownPageNavigation) with the same data-free shell as a registered page,
// but as a 404: the client router renders its not-found view, and nothing
// that caches or indexes by status mistakes the path for a real page.
func (s *Server) serveNotFoundShell(w http.ResponseWriter, r *http.Request) {
	shell, err := os.ReadFile(filepath.Join(s.webDist, "index.html"))
	if err != nil {
		writeError(w, http.StatusNotFound, "This page does not exist.")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusNotFound)
	if r.Method != http.MethodHead {
		_, _ = w.Write(shell)
	}
}

func (s *Server) handleAsset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("path")
	clean := filepath.Clean(filepath.FromSlash(name))
	if name == "" || clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		http.NotFound(w, r)
		return
	}
	// Source maps are built for upload to the error reporting provider
	// (ADR 0014), not for the public.
	if strings.EqualFold(filepath.Ext(clean), ".map") {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, filepath.Join(s.webDist, "assets", clean))
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	http.ServeFile(w, r, filepath.Join(s.webDist, "favicon.svg"))
}

// defaultWebDist locates Vite's generated build beside the compiled binary:
// <repo>/bin/flip -> <repo>/web/dist. This is deliberately based on the
// executable rather than the process working directory; compiled-server e2e
// runs from an isolated workdir.
func defaultWebDist() string {
	exe, err := os.Executable()
	if err != nil {
		return filepath.Join("web", "dist")
	}
	return filepath.Join(filepath.Dir(exe), "..", "web", "dist")
}

// wrapHandlerFunc composes an http.HandlerFunc through a
// func(http.Handler) http.Handler middleware (gorilla/csrf's shape) and
// returns the result as an http.HandlerFunc, so it can pass through
// register() like every other route.
func wrapHandlerFunc(mw func(http.Handler) http.Handler, h http.HandlerFunc) http.HandlerFunc {
	wrapped := mw(h)
	return func(w http.ResponseWriter, r *http.Request) { wrapped.ServeHTTP(w, r) }
}

// -- small response helpers --------------------------------------------------
// writeJSON/writeError/writeErrorCode live in errors.go.

// -- /api/tax-config -----------------------------------------------------

// handleTaxConfig serves internal/taxes's constants unmodified: the
// RuneLite plugin ports the break-even arithmetic into Java from this
// response, so a drift here is a silent gameplay-affecting bug, not just a
// test nit.
//
// @Summary      Get GE tax configuration
// @Tags         config
// @Produce      json
// @Success      200  {object}  TaxConfigDoc
// @Router       /api/tax-config [get]
func (s *Server) handleTaxConfig(w http.ResponseWriter, r *http.Request) {
	ids := make([]int, 0, len(taxes.DefaultExemptIDs))
	for id := range taxes.DefaultExemptIDs {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	writeJSON(w, http.StatusOK, map[string]any{
		"tax_rate":         taxes.TaxRate,
		"tax_cap_per_item": taxes.TaxCapPerItem,
		"tax_min_price":    taxes.TaxMinPrice,
		"exempt_item_ids":  ids,
	})
}

// -- helpers ------------------------------------------------------------------

// nowMS is the wall clock in Unix milliseconds, through internal/clock's
// FLIP_NOW seam. Every time column in the owned journal schema is
// milliseconds, so seconds never reach a write path from here.
func nowMS() int64 {
	return int64(clock.Now() * 1000)
}

func parseIntPathParam(r *http.Request, name string) (int64, bool) {
	raw := r.PathValue(name)
	var n int64
	_, err := fmt.Sscanf(raw, "%d", &n)
	if err != nil {
		return 0, false
	}
	// Sscanf accepts a leading integer out of a longer string (e.g.
	// "123abc" -> 123); guard against that so a genuinely non-integer path
	// segment 422s instead of silently truncating.
	if fmt.Sprintf("%d", n) != raw {
		return 0, false
	}
	return n, true
}
