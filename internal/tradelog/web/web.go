// Package web serves the flip JSON API and page shells over journal.db.
//
// Two entry points wrap one mux. SecureHandler(), which cmd/flip/web.go binds
// to a real listener, applies the route policy registry (policy.go), the
// canonical-origin and forwarded-header guard, and the shared response
// headers. Handler() is the raw mux with no policy layer: this package's tests
// use it to pin handler correctness, a separate concern from who may reach a
// handler.
//
// A handler reaches journal.db in one of three ways, and the choice is the
// ownership boundary. journalForPrincipal scopes to the authenticated caller
// and backs every personal route SecureHandler serves. journalHandle scopes to
// Config.UserID and backs only the loopback compatibility adapter
// (insecure_local.go); a production server sets no Config.UserID, so it fails
// closed there. rawJournal is unscoped, for the identity and credential
// repositories that resolve an Account rather than belong to one.
//
// The server reads no local Offer History File. Its scheduler scores only
// ownerless Market Snapshots.
//
// Fetching and scoring market data means calling the wiki API, which belongs to
// cmd/flip; importing it here would create a cycle. Server instead takes a
// Market (and, for the loopback adapter, Hooks) that closes over that
// pipeline. A Server built with no Market still serves every ledger-derived
// route and answers /api/quote with 503.
package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alexedwards/scs/v2"
	httpSwagger "github.com/swaggo/http-swagger"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/mail"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
	"github.com/zachjustice/osrs-trader/internal/taxes"
	"github.com/zachjustice/osrs-trader/internal/tradelog/flipcopilot"
	"github.com/zachjustice/osrs-trader/internal/tradelog/matching"
	_ "github.com/zachjustice/osrs-trader/internal/tradelog/web/docs"
)

// Config is everything NewServer needs to build a Server. JournalPath
// defaults to journal.DefaultJournalPath. Cfg and Hooks are both optional
// (nil is a legal, deliberately degraded mode -- see the package doc
// comment).
type Config struct {
	JournalPath string
	// WebDist is the Vite production build directory. Production leaves it
	// empty and NewServer locates web/dist beside bin/flip; tests may point at
	// an isolated build fixture. Only the explicitly registered page and asset
	// handlers below can read it.
	WebDist string
	// UserID is the Account the local compatibility adapter is scoped to --
	// everything that still reaches journalHandle rather than
	// journalForPrincipal. There is deliberately
	// no first-account fallback and no per-request selector: journal.db is
	// shared, and a caller choosing an owner is exactly the thing a shared
	// service must never allow.
	//
	// It is NOT how an authenticated request's owner is chosen. Every
	// personal route SecureHandler exposes scopes to the caller's Principal
	// -- since issue #32 (T5) the derived-history reads too -- so this field
	// has no influence on them at all; a real deployment leaves it unset
	// (cmd/flip/web.go). It stays a Config field -- rather than disappearing
	// -- because the localhost adapter has one, and because this package's
	// own tests seed fixtures for a concrete owner (see
	// web_test.go/mustNewServer).
	UserID auth.UserID
	Cfg    *config.Config
	Hooks  Hooks
	// Market is the shared, Account-free market pass the production
	// scheduler runs (market.go): it publishes the Market Snapshots
	// POST /api/recommendations reads. Nil means no snapshot is ever
	// published, so that route answers 503. Hooks, when also set, takes
	// over the scheduler (the loopback adapter's legacy tick).
	Market Market
	// MarketInterval is the scheduler's tick cadence, and so the age past
	// which a Market Snapshot is stale (snapshot.MaxAgeIntervals of it). Zero
	// selects LiveShortlistIntervalSeconds; only cmd/flip's hermetic e2e seam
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
	// 503 (api.md step 04: "SMTP configuration is mandatory for
	// registration to become available; missing transport gives uniform
	// 503"). A test substitutes a mail.Sink for the transport.
	Mail mail.Service

	// GitSHA is the commit of the running binary -- cmd/flip's own gitSHA()
	// helper (common.go), called once by the `flip web` command and handed
	// in here rather than recomputed by this package. This package cannot
	// import cmd/flip to call that helper itself (see the package doc
	// comment on the import-cycle constraint Hooks exists to avoid), and the
	// value can't change for the life of a `flip web` process anyway, so
	// resolving it once at construction costs nothing. The local adapter
	// stamps its lazy Recommendation with this value. Left "" by
	// callers that never save one (most tests, and any Server
	// built with nil Hooks); NewServer falls back to "(unknown)", matching
	// gitSHA()'s own fallback for a missing/unreadable git repo.
	GitSHA string

	// Semantics is the journal.Suggestion column-meaning version
	// the local adapter stamps on every Recommendation it saves -- the SAME
	// value cmd/flip's `scoringSemantics` constant defines for journaled
	// scoring rows, threaded in here at construction so the adapter stamps
	// rows with the correct semantics stratum
	// (see internal/grade's package doc comment on why grading must never
	// blend two different semantics versions). Zero is not a valid "unset,
	// use a sane default" state here -- there's no default this package
	// could safely guess -- so a caller that wants local Recommendations
	// must set this explicitly. POST /api/recommendations does not
	// read it: a served Recommendation always carries
	// journal.SemanticsServedRecommendation.
	Semantics int64
}

// Server is one running (or not-yet-started) `flip web` instance. Every
// exported method is safe for concurrent use: net/http serves each request
// on its own goroutine. Scheduler generations are guarded by mu, and lazy
// local Recommendation identities are guarded by localRunMu.
type Server struct {
	journalPath string
	webDist     string
	userID      auth.UserID
	journalMu   sync.Mutex
	journal     *journal.Journal
	// openErr and openErrAt remember a failed lazy Open so a request storm
	// does not retry it, and so repeat an upgrade's backup, on every request.
	openErr      error
	openErrAt    time.Time
	openFailures int
	scoped       *journal.UserJournal
	cfg          *config.Config
	hooks        Hooks
	market       Market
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
	// sessions/limiters back issue #29's Browser login (sessions.go,
	// limits.go): the SCS session manager over browser_sessions, and the
	// bounded login/Account-mutation rate-limiter registries. Both are
	// constructed once in NewServer and live for the server's lifetime,
	// like csrf above.
	sessions *scs.SessionManager
	limits   *limiters
	// gitSHA/semantics are what the local adapter stamps on each lazy run;
	// see Config.GitSHA/Config.Semantics for where they come
	// from and why they're resolved once at construction rather than per
	// tick.
	gitSHA    string
	semantics int64

	mu sync.Mutex
	// tickGen orders full market ticks; only the newest result is published.
	tickGen uint64
	// localRunMu serializes lazy Recommendation creation by the loopback adapter.
	localRunMu  sync.Mutex
	localRunGen uint64
	localRuns   map[int]*int64

	// snapshots holds the shared Market Snapshots RunMarketTick (or, in
	// the loopback adapter, RunPipelineTick) publishes, one generation per
	// tick for every configured tier. POST /api/recommendations and the local
	// adapter read it through the Store's atomic View.
	snapshots *snapshot.Store
	// quoteEvals is GET /api/quote/{item_id}'s bounded, coalescing,
	// per-generation cache of on-demand Market.EvaluateItem results
	// (quote_evaluations.go). RunMarketTick rotates it; Close shuts it down.
	quoteEvals *quoteEvaluations
	// recommendationKeys serializes POST /api/recommendations requests
	// sharing one Account's Idempotency-Key (recommendations_api.go).
	recommendationKeys requestKeyLocks
	// recommendationAbsent is a test seam called only after the journal's
	// locked key check finds no committed response.
	recommendationAbsent func()

	mux *http.ServeMux
}

// NewServer builds a Server. The journal pool is opened lazily and retained
// for the server's lifetime, on first use by a handler that needs it. This
// keeps non-journal endpoints available when the database is temporarily
// inaccessible, and -- deliberately -- means a Server whose SecureHandler()
// never routes a request to a journal-backed handler never opens journal.db
// at all: no startup import and no journaling scheduler tick, matching issue
// #28's acceptance criteria that web startup and background work never read
// the local Offer History File or create personal Recommendations without an
// authenticated owner. (The production scheduler, StartScheduler over a
// Market, publishes shared Market Snapshots and touches no journal row.) Issue #29 (T2) is the first feature that changes this
// for a real deployment: GET /api/auth/csrf, POST /api/auth/login,
// GET /api/me, POST /api/auth/logout, GET /api/sessions, and DELETE
// /api/sessions/{id} all reach the unscoped identity/session tables (see
// rawJournal), so a `flip web` process actually serving login opens journal.db
// from its first such request -- there is still no production startup-time
// open. InsecureLocalHandler's caller deliberately starts the scheduler and
// opens the configured Account's journal. The caller must Close the server
// on shutdown.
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
		interval = LiveShortlistIntervalSeconds * time.Second
	}
	s := &Server{
		journalPath: journalPath,
		webDist:     webDist,
		userID:      cfg.UserID,
		cfg:         cfg.Cfg,
		hooks:       cfg.Hooks,
		market:      cfg.Market,
		interval:    interval,
		logger:      logger,
		taxRules:    matching.DefaultTaxRules,
		gitSHA:      gitSHA,
		semantics:   cfg.Semantics,
		localRuns:   map[int]*int64{},
		security:    cfg.Security,
		mail:        cfg.Mail,
		csrf:        newCSRFMiddleware(cfg.Security.CSRFKey),
		limits:      newLimiters(cfg.Security.CookieHashKey),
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

// journalHandle returns the server's one retained journal pool, scoped to
// the Account this server serves, opening it on first use. A failed open is
// not cached, so a temporary startup failure can recover on a later request
// without creating parallel pools.
//
// It returns the SCOPED repository, not the pool, so no handler in this
// package can reach a personal row without an owner. A server built without
// one fails here -- loudly, per request -- rather than degrading into
// serving whatever the journal happens to contain.
func (s *Server) journalHandle() (*journal.UserJournal, error) {
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	if s.scoped != nil {
		return s.scoped, nil
	}
	j, err := s.openJournalLocked()
	if err != nil {
		return nil, err
	}
	u, err := j.ForUser(s.userID)
	if err != nil {
		return nil, err
	}
	s.scoped = u
	return u, nil
}

// journalForPrincipal returns the Account-scoped repository for the CALLER
// of this request -- the Principal policy.go attached to the context after
// authorizing the request -- not for the server's configured Config.UserID.
//
// That distinction is the whole of issue #31's ownership contract. A `flip
// web` process serves every Account from one journal.db and is started with
// no --user at all (normal cmd/flip/web.go sets no Config.UserID), so a personal
// handler that reached journalHandle() in production would fail with
// ErrNoOwner -- and one that reached it in a test would quietly serve the
// test server's own owner to whoever asked. Resolving the owner here, from
// an already-authenticated Principal, means HTTP input never selects an
// owner: there is no path from a query parameter, header, body field or
// path segment to the identity this scopes to.
//
// The handle is built per request rather than cached like journalHandle's:
// ForUser is a pure constructor over the shared pool (no round trip, see
// journal.Journal.ForUser), and a per-request value cannot outlive the
// request that authorized it.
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
// unscoped to any Account. It is what issue #29's login/session/identity
// code reaches: Accounts and Sessions have no single owner to bind, unlike
// every personal repository journalHandle hands out. Both methods share the
// same lazily-opened pool (openJournalLocked) and the same journalMu, so a
// server never opens journal.db twice regardless of which one a handler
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
// HTTP server and background scheduler have stopped.
func (s *Server) Close() error {
	s.quoteEvals.close()
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	if s.journal == nil {
		return nil
	}
	err := s.journal.Close()
	s.journal = nil
	s.scoped = nil
	return err
}

// Handler returns the Server's http.Handler, for use with httptest or a
// real http.Server.
func (s *Server) Handler() http.Handler { return s.mux }

// routes is the ONE centralized route registry issue #28 requires: every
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
// POST /api/import and GET /api/recommendations are gone outright (issue
// #28's acceptance criteria: "Remove ... including compatibility
// registrations") -- see recommendations.go's removal.
//
// The owned Offer ledger (GET /api/offers, GET /api/last-buy/{item_id},
// PUT /api/overrides/{uuid}) is the first group of personal routes issue
// #31 made genuinely reachable: PolicyVerifiedBrowser authenticates the
// caller and their handlers scope to that Principal (offers_api.go); issue
// #32 did the same for the derived history (flips.go). Every route carries
// the policy that actually authorizes it, and a path matching none of them
// is denied (see each policy's doc comment in policy.go).
func (s *Server) routes() {
	s.register("GET /api/tax-config", PolicyPublic, s.handleTaxConfig)
	s.register("GET /api/auth/csrf", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleCSRFToken))
	s.register("POST /api/auth/login", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleLogin))
	// Issue #89's loopback PKCE authorization entry point
	// (authorize_api.go). PolicyPublic and unconditionally so -- it is
	// opened by the RuneLite Plugin's external browser before anybody is
	// necessarily signed in, never consults a Browser session, and creates
	// only an unowned pending request. A plain GET, no CSRF: it takes no
	// cookie-authenticated action to protect.
	s.register("GET /api/auth/authorize", PolicyPublic, s.handleAuthorize)
	// Issue #90's read-only preview of that same pending request
	// (preview_api.go). PolicyVerifiedBrowser -- unlike the entry point
	// above, deciding what a caller may learn about a pending request
	// requires knowing who they are and that their Account clears the same
	// bar as every other verified personal route; a pending or unverified
	// Account gets the ordinary email_verification_required denial rather
	// than a preview.
	s.register("GET /api/auth/authorize/preview", PolicyVerifiedBrowser, s.handlePreviewAuthorization)
	s.register("POST /api/auth/authorize/approve", PolicyVerifiedBrowser, wrapHandlerFunc(limitBodyBeforeCSRF(maxAuthorizationDecisionBodyBytes), wrapHandlerFunc(s.csrf, s.handleApproveAuthorization)))
	s.register("POST /api/auth/authorize/deny", PolicyVerifiedBrowser, wrapHandlerFunc(limitBodyBeforeCSRF(maxAuthorizationDecisionBodyBytes), wrapHandlerFunc(s.csrf, s.handleDenyAuthorization)))
	// Issue #92's code exchange (token_api.go). PolicyPublic, and with no
	// CSRF wrapper -- deliberately, in both cases. The credential this route
	// requires is the authorization code itself plus the PKCE verifier it was
	// bound to, which is exactly why it cannot be Browser-authenticated: the
	// caller is the Plugin's own HTTP client, which holds no cookie and never
	// will. It REFUSES a cookie (and any Authorization header) rather than
	// ignoring one, so "does not use cookie identity" is a check, not an
	// omission -- and with no cookie-authenticated action to protect, a CSRF
	// token would guard nothing (api.md: "Token acquisition endpoints using
	// form-encoded public-client grants do not accept browser cookies and do
	// not use cookie identity").
	s.register("POST /api/auth/token", PolicyPublic, s.handleTokenExchange)
	// Issue #236's refresh-credential logout (token_revoke_api.go). Public and
	// without CSRF for the same reasons: the refresh credential in the body is
	// the only credential, a cookie or Authorization header is refused, and it
	// can end only the family that credential belongs to.
	s.register("POST /api/auth/revoke", PolicyPublic, s.handleTokenRevoke)
	// Issue #77's registration (registration_api.go). PolicyPublic because
	// nobody is signed in yet by definition, and CSRF-protected like every
	// other public mutation: the handler infers no account identity from the
	// request beyond the address it is asked to mail, and creates no session.
	s.register("POST /api/auth/register", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleRegister))
	// Issue #77's standalone resend (verification_api.go), public for the
	// same reason and with the same CSRF requirement: it names an address
	// rather than a caller, and the only thing it can produce is a message to
	// the address a pending Account already holds.
	s.register("POST /api/auth/email/verification", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleRequestVerification))
	// Issue #77's redemption (verification_api.go). PolicyPublic like the
	// change-confirmation below and for the same reason: whoever opened the
	// link out of a mailbox is not signed in as anyone, and the redeemed
	// token -- not a session, a header, or a body field -- is what names the
	// Account it activates. It creates no session either, so a caller that
	// DOES hold one is neither required to nor affected by it.
	s.register("POST /api/auth/email/verify", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleVerifyEmail))
	// Issue #95's bearer authentication: POST /api/auth/logout additionally
	// accepts a Plugin bearer token (PolicyBrowserOrPlugin, any scope --
	// ending one's own session, like GET /api/me's identity lookup, is not a
	// capability), and takes no CSRF token on that branch at all
	// (csrfUnlessPlugin) since a bearer request carries no cookie to protect.
	s.register("POST /api/auth/logout", PolicyBrowserOrPlugin, s.csrfUnlessPlugin(s.handleLogout))
	// Issue #93's bearer authentication: GET /api/me additionally accepts a
	// Plugin bearer token, any scope (PolicyBrowserOrPlugin) -- api.md:
	// "GET /api/me | Browser; later Plugin". Every other Browser route above
	// and below stays PolicyBrowser/PolicyVerifiedBrowser: a Plugin
	// credential is an alternative to a Browser session only on the routes
	// that explicitly name it.
	s.register("GET /api/me", PolicyBrowserOrPlugin, s.handleMe)
	s.register("PUT /api/me/profile", PolicyBrowser, wrapHandlerFunc(s.csrf, s.handleUpdateProfile))
	// Issue #75's email change (email_change_api.go). The request is
	// PolicyBrowser -- a pending Account may correct the address it is
	// waiting on a verification link at -- while the confirmation is
	// PolicyPublic, because whoever follows a link out of a mailbox is not
	// signed in as anyone: the redeemed token, not a session, is what names
	// the Account. Both are CSRF-protected.
	s.register("POST /api/me/email", PolicyBrowser, wrapHandlerFunc(s.csrf, s.handleRequestEmailChange))
	s.register("POST /api/auth/email/change-confirm", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleConfirmEmailChange))
	// Issue #76's password change (password_api.go), PolicyBrowser for the same
	// reason as the profile route above: a pending Account must be able to
	// replace a password it suspects is compromised without first completing a
	// mail round trip. The handler proves the current password itself.
	s.register("PUT /api/me/password", PolicyBrowser, wrapHandlerFunc(s.csrf, s.handleChangePassword))
	// Issue #78's forgotten-password recovery (password_reset_api.go), both
	// PolicyPublic for the same reason the email-change confirmation is:
	// nobody requesting or redeeming a reset link is signed in as anyone,
	// and the redeemed token -- not a session -- names the Account.
	s.register("POST /api/auth/password/reset-request", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleRequestPasswordReset))
	s.register("POST /api/auth/password/reset", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleResetPassword))
	s.register("GET /api/sessions", PolicyBrowser, s.handleSessions)
	s.register("DELETE /api/sessions/{id}", PolicyBrowser, wrapHandlerFunc(s.csrf, s.handleDeleteSession))
	// Issue #95's Linked-device visibility and revocation: GET /api/devices
	// is Browser-only (pending Accounts included, matching every other
	// session-management route), and DELETE /api/devices/{id} additionally
	// requires CSRF, since -- unlike a Plugin session -- a device has no
	// bearer-authenticated caller of its own that could revoke it.
	s.register("GET /api/devices", PolicyBrowser, s.handleListDevices)
	s.register("DELETE /api/devices/{id}", PolicyBrowser, wrapHandlerFunc(s.csrf, s.handleDeleteDevice))

	// Issue #33's intentionally small page map. There is no catch-all SPA
	// route: a future page must be registered and classified here before the
	// build can serve it. Likewise, only Vite's /assets subtree and favicon
	// are public; source files and arbitrary web/dist paths are unreachable.
	// A browser navigating to an unregistered page path receives the same
	// data-free shell as a 404 (serveNotFoundShell, issue #184) so the client
	// renders its not-found view; that reaches no handler and never answers
	// an /api path.
	s.register("GET /login", PolicyPublic, s.handlePageShell)
	s.register("GET /register", PolicyPublic, s.handlePageShell)
	s.register("GET /verify-email", PolicyPublic, s.handlePageShell)
	// The path the email-change confirmation mail links to (issue #191). Its
	// token rides in the fragment, which the page strips; the no-referrer
	// policy in handlePageShell keeps it from any outbound request too.
	s.register("GET /change-email/confirm", PolicyPublic, s.handlePageShell)
	// Issue #193's recovery pages. /reset-password is where the emailed link
	// lands; /reactivate is static and nothing links to it.
	s.register("GET /forgot-password", PolicyPublic, s.handlePageShell)
	s.register("GET /reset-password", PolicyPublic, s.handlePageShell)
	s.register("GET /reactivate", PolicyPublic, s.handlePageShell)
	s.register("GET /authorize", PolicyBrowserPage, s.handlePageShell)
	s.register("GET /assets/{path...}", PolicyPublic, s.handleAsset)
	s.register("GET /favicon.svg", PolicyPublic, s.handleFavicon)
	// The workspace shell admits a pending Account so the client can render
	// its verification guidance. Its personal data APIs remain verified-only.
	s.register("GET /{$}", PolicyBrowserPage, s.handlePageShell)
	s.register("GET /account", PolicyBrowserPage, s.handlePageShell)
	s.register("GET /account/sessions", PolicyBrowserPage, s.handlePageShell)
	s.register("GET /account/devices", PolicyBrowserPage, s.handlePageShell)
	// Issue #191: one page per credential form, so a form's typed state is
	// never remounted by a navigation to a sibling. A pending Account may use
	// all three, like the APIs behind them.
	s.register("GET /account/profile", PolicyBrowserPage, s.handlePageShell)
	s.register("GET /account/password", PolicyBrowserPage, s.handlePageShell)
	s.register("GET /account/email", PolicyBrowserPage, s.handlePageShell)
	// Issue #188's Offer ledger page admits a pending Account for the same
	// reason the workspace does: the client renders its verification
	// guidance, while GET /api/offers and the override write stay
	// verified-only.
	s.register("GET /history", PolicyBrowserPage, s.handlePageShell)
	// The Personal preferences page (issue #190). Like the workspace, its
	// shell admits a pending Account, which the client shows verification
	// guidance; GET and PUT /api/preferences stay verified-only.
	s.register("GET /settings", PolicyBrowserPage, s.handlePageShell)

	// The owned Offer ledger (issue #31/T4, offers_api.go): a verified
	// Browser caller reaches these three through SecureHandler, and each
	// reads or writes ONLY the Portfolio of the Principal that policy layer
	// authorized. The override write is CSRF-protected here, innermost of
	// the policy middleware, so authentication and current Account
	// eligibility are checked before the token is (see csrf.go).
	// Issue #195: a Plugin holding trades:read reads its own last-buy price and
	// Flips too; both handlers bind to the Principal either credential resolved.
	s.registerBrowserOrPluginScope("GET /api/last-buy/{item_id}", journal.PluginScopeTradesRead, s.handleLastBuy)
	s.register("GET /api/offers", PolicyVerifiedBrowser, s.handleGetOffers)
	// Issue #139: the read side of Personal preferences; issue #140's PUT
	// replaces the record behind the verified-Browser policy plus CSRF, with
	// no Plugin alternative. Issue #141 lets a Plugin holding
	// recommendations:read read it too; the handler binds to the Principal
	// either credential resolved.
	s.registerBrowserOrPluginScope("GET /api/preferences", journal.PluginScopeRecommendationsRead, s.handlePreferences)
	s.register("PUT /api/preferences", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handlePutPreferences))
	s.register("PUT /api/overrides/{uuid}", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handleSetOverride))

	// The derived history (issue #32/T5, flips.go): realized Flips, daily
	// cashflow and the item ranking, each FIFO-matched from ONLY the
	// Portfolio of the Principal this policy authorized. Reads, so no CSRF.
	s.registerBrowserOrPluginScope("GET /api/flips", journal.PluginScopeTradesRead, s.handleFlips)
	s.register("GET /api/timeseries", PolicyVerifiedBrowser, s.handleTimeseries)
	s.register("GET /api/top-items", PolicyVerifiedBrowser, s.handleTopItems)

	// Issue #161: the caller's personal Quote for one item (quote_api.go),
	// for a verified Browser or a Plugin holding recommendations:read. A
	// read, so neither credential carries a CSRF token.
	s.registerBrowserOrPluginScope("GET /api/quote/{item_id}", journal.PluginScopeRecommendationsRead, s.handleQuote)
	// Issue #163: owned, idempotent Decisions (decisions.go), for a verified
	// Browser plus CSRF or a Plugin holding decisions:write (no cookie, so no
	// CSRF). recommendations:read alone does not reach it. The body cap is
	// applied before CSRF, like the other bounded Browser writes.
	s.registerBrowserOrPluginScope("POST /api/decisions", journal.PluginScopeDecisionsWrite,
		wrapHandlerFunc(limitBodyBeforeCSRF(maxDecisionsBodyBytes), s.csrfUnlessPlugin(s.handleDecisions)))
	// Issue #158: personal Recommendations (recommendations_api.go), for a
	// verified Browser plus CSRF or a Plugin holding recommendations:read
	// (which carries no cookie, so no CSRF). The body cap is applied before
	// CSRF, like the other bounded Browser writes.
	s.registerBrowserOrPluginScope("POST /api/recommendations", journal.PluginScopeRecommendationsRead,
		wrapHandlerFunc(limitBodyBeforeCSRF(maxRecommendationsBodyBytes), s.csrfUnlessPlugin(s.handleRecommendations)))

	// POST /api/offers and POST /api/offer-observations stay PolicyPlugin,
	// unlike quote/decisions/recommendations above: api.md scopes both to
	// Plugin bearer credentials only. Issue #93 makes that check real and
	// requires the fixed offers:write scope; both handlers now read and
	// write through the CALLER's Principal (journalForPrincipal), never
	// Config.UserID -- see offers_api.go's ownedJournal.
	s.registerPluginScope("POST /api/offers", journal.PluginScopeOffersWrite, s.handlePushOffers)
	s.registerPluginScope("POST /api/offer-observations", journal.PluginScopeOffersWrite, s.handleOfferObservations)
	s.registerPluginScope("GET /api/slots", journal.PluginScopeTradesRead, s.handleGetSlots)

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

// handlePageShell serves one data-free Vite shell for every explicitly
// registered page. The shell contains no Account/session state; React resolves
// authorization previews through authenticated APIs after the page loads.
// An unsafe return_to is stripped before the login shell is served so client
// code can never accidentally consume an attacker-controlled destination.
// Every page but /authorize is served under no-referrer (web/README.md's
// referrer policy; web/src/referrerPolicy.js is the client's copy).
func (s *Server) handlePageShell(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/authorize" {
		s.serveAuthorizeShell(w, r)
		return
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.URL.Path == "/login" {
		values, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(values["return_to"]) > 1 ||
			(len(values["return_to"]) == 1 && !safeReturnDestination(values["return_to"][0])) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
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

// maxRequestBody caps every write endpoint's body. Generous on purpose --
// the largest legitimate body here is one POST /api/offers batch, which is
// a handful of GE offers, so 8 MiB is orders of magnitude of headroom and
// nothing well-behaved will ever approach it. The cap exists because
// handlePushOffers decodes into []any, so without it a buggy plugin build
// looping on a push could make the server allocate without bound. Over the
// cap, Decode returns an error and the handler's existing 422 path
// answers.
const maxRequestBody = 8 << 20

// limitBody caps r.Body in place, for handlers that decode a request body.
func limitBody(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
}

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

// -- POST /api/offers ---------------------------------------------------------

// handleLegacyPushOffers is the shipped RuneLite Plugin's `[{id,name,offer}]`
// upload, kept only for the loopback compatibility adapter (see
// insecure_local.go and handlePushOffers). It has no Swagger annotation on
// purpose: it is not part of the target API.
func (s *Server) handleLegacyPushOffers(w http.ResponseWriter, r *http.Request) {
	j, ok := s.ownedJournal(w, r, "could not store offers")
	if !ok {
		return
	}
	limitBody(w, r)
	var payload []any
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		status, detail := decodeErrorResponse(err, "body must be a JSON array")
		writeError(w, status, detail)
		return
	}
	var records []journal.OfferRecord
	for _, ev := range payload {
		entry, ok := ev.(map[string]any)
		if !ok {
			continue
		}
		offerMap, ok := entry["offer"].(map[string]any)
		if !ok {
			continue
		}
		name, _ := entry["name"].(string)
		rec, ok := flipcopilot.FlattenOfferRecord(entry["id"], name, offerMap)
		if !ok {
			continue
		}
		records = append(records, *rec)
	}

	offersRepo := j.Offers()
	accepted, err := offersRepo.UpsertOffers(records, nowMS())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.backfillDecisionOfferUUIDs(j, records)
	writeJSON(w, http.StatusOK, map[string]any{"accepted": accepted})
}

// -- POST /api/offer-observations -------------------------------------------

// offerObservationBatchRequest and offerObservationBatchResponse are the
// shipped Plugin's batch grammar, served only by the loopback adapter.
type offerObservationBatchRequest struct {
	BatchID      string                 `json:"batch_id"`
	SentAtMs     *int64                 `json:"sent_at_ms"`
	Offers       *[]journal.OfferRecord `json:"offers"`
	Observations *[]json.RawMessage     `json:"observations"`
}

type offerObservationBatchResponse struct {
	BatchID              string                  `json:"batch_id"`
	AcknowledgedEventIDs []string                `json:"acknowledged_event_ids"`
	RejectedEvents       []journal.RejectedEvent `json:"rejected_events"`
}

// handleLegacyOfferObservations is the shipped RuneLite Plugin's observation
// batch, kept only for the loopback compatibility adapter (see
// insecure_local.go and handleOfferObservations in observations_upload.go):
// abbreviated Parents without origin, upserted through the pre-#120 monotonic
// upsert, and observations with no Linked device. It still acknowledges only
// after UpsertObservationBatch commits, so the shipped durable outbox can
// remove what it is told. It has no Swagger annotation on purpose: it is not
// part of the target API.
func (s *Server) handleLegacyOfferObservations(w http.ResponseWriter, r *http.Request) {
	j, ok := s.ownedJournal(w, r, "could not store offer observations")
	if !ok {
		return
	}
	limitBody(w, r)
	var payload offerObservationBatchRequest
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&payload); err != nil {
		status, detail := decodeErrorResponse(err, "body must be a JSON observation batch object")
		writeError(w, status, detail)
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusUnprocessableEntity, "body must contain exactly one JSON observation batch object")
		return
	}
	if strings.TrimSpace(payload.BatchID) == "" {
		writeError(w, http.StatusUnprocessableEntity, "batch_id is required")
		return
	}
	if payload.SentAtMs == nil {
		writeError(w, http.StatusUnprocessableEntity, "sent_at_ms is required")
		return
	}
	if *payload.SentAtMs < 0 {
		writeError(w, http.StatusUnprocessableEntity, "sent_at_ms must be non-negative")
		return
	}
	if payload.Offers == nil || payload.Observations == nil {
		writeError(w, http.StatusUnprocessableEntity, "offers and observations arrays are required")
		return
	}
	for _, parent := range *payload.Offers {
		if strings.TrimSpace(parent.UUID) == "" {
			writeError(w, http.StatusUnprocessableEntity, "every parent offer requires uuid")
			return
		}
		if parent.QtyFilled < 0 || parent.QtyTotal < 0 || parent.QtyFilled > parent.QtyTotal {
			writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf(
				"parent offer %q requires 0 <= qty_filled <= qty_total", parent.UUID,
			))
			return
		}
	}
	observations := make([]journal.ObservationRecord, 0, len(*payload.Observations))
	decodeRejected := make([]journal.RejectedEvent, 0)
	seenEventIDs := make(map[string]struct{}, len(*payload.Observations))
	for _, raw := range *payload.Observations {
		var identity struct {
			EventID string `json:"event_id"`
		}
		_ = json.Unmarshal(raw, &identity)
		if strings.TrimSpace(identity.EventID) != "" {
			if _, seen := seenEventIDs[identity.EventID]; seen {
				continue
			}
			seenEventIDs[identity.EventID] = struct{}{}
		}
		var observation journal.ObservationRecord
		if err := json.Unmarshal(raw, &observation); err != nil {
			decodeRejected = append(decodeRejected, journal.RejectedEvent{
				EventID: identity.EventID,
				Reason:  "observation must use the normalized JSON field types",
			})
			continue
		}
		observations = append(observations, observation)
	}

	offersRepo := j.Offers()
	result, err := offersRepo.UpsertObservationBatch(*payload.Offers, observations, nowMS())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.backfillDecisionOfferUUIDs(j, *payload.Offers)
	writeJSON(w, http.StatusOK, offerObservationBatchResponse{
		BatchID:              payload.BatchID,
		AcknowledgedEventIDs: result.AcknowledgedEventIDs,
		RejectedEvents:       append(decodeRejected, result.RejectedEvents...),
	})
}

// backfillDecisionOfferUUIDs is Change 7's second step
// (plans/done/2026_08_22-recommendation-query-layer.md): the plugin doesn't know an offer's
// uuid at the moment of the operator's accept click, only once OfferTracker
// assigns one and the offer is pushed here -- so every BUY record in this
// push is a candidate to fill journal.Decision.OfferUUID for the accept
// that produced it. See journal.Journal.BackfillDecisionOfferUUID's doc
// comment for the exact match rule (newest unmatched accept row for that
// item_id).
//
// Restricted to IsBuy records: an "accept" decision always names placing a
// BUY offer for the recommended item, so matching against a SELL record in
// the same batch (e.g. the operator offloading unrelated stock of the same
// item) could otherwise consume the accept row's placeholder with the wrong
// offer's uuid.
//
// Best-effort and non-fatal, same as journalScoreRun: a failure here is
// logged and never turns a successful offer push into a failed response --
// the operator's offer is already recorded in ge_offers by the time this
// runs, and losing one decision's uuid link costs the improvement loop a
// join, never the ledger itself.
//
// j is the CALLER's own Principal-scoped journal handle, the same one
// handlePushOffers/handleOfferObservations already resolved through
// ownedJournal -- never journalHandle's Config.UserID -- so a backfill can
// only ever touch the Account that pushed the offer.
func (s *Server) backfillDecisionOfferUUIDs(j *journal.UserJournal, records []journal.OfferRecord) {
	var buys []journal.OfferRecord
	for _, rec := range records {
		if rec.IsBuy {
			buys = append(buys, rec)
		}
	}
	for _, rec := range buys {
		if _, err := j.BackfillDecisionOfferUUID(rec.ItemID, rec.UUID); err != nil {
			s.logger.Printf("flip web: backfill decision offer_uuid item_id=%d uuid=%s: %v", rec.ItemID, rec.UUID, err)
		}
	}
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
