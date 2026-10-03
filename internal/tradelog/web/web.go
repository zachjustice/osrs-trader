// Package web serves the flip trade-log JSON API over journal.db.
//
// Most routes here are one Account's Portfolio, and this build's route
// registry (policy.go) authenticates the caller of only some of them.
// SecureHandler(), the entry point cmd/flip/web.go binds to a real
// listener, serves the PolicyPublic routes (GET /api/tax-config,
// GET /api/auth/csrf, POST /api/auth/login), the Browser identity/session
// routes issues #29 and #30 added, the Browser password-change route issue
// #76 adds, and -- since issue #31 (T4) -- the owned
// Offer ledger in offers_api.go (GET /api/offers,
// GET /api/last-buy/{item_id}, PUT /api/overrides/{uuid}) to a verified
// Browser caller. Issue #75 adds the Account's own email-address change in
// email_change_api.go: POST /api/me/email to a Browser caller (pending
// Accounts included, since an unverified address is exactly what needs
// replacing) and the public POST /api/auth/email/change-confirm, which
// proves possession of the new address with a single-use action token
// instead of a session. Issue #77 adds the public POST /api/auth/register
// (registration_api.go), which creates a pending Account and mails it the
// single-use verification action that will activate it -- no session, and the
// same generic 202 whether or not the submitted address is already
// registered -- together with the public POST /api/auth/email/verification
// (verification_api.go), the standalone resend of that same action, which
// creates nothing and answers with the same generic 202 for every address,
// and the public POST /api/auth/email/verify in the same file, which redeems
// one of those actions to activate the pending Account it belongs to --
// again with no session created, and with every unusable token collapsed
// into one 422. Issue #33 also exposes only the explicit, data-free page
// shells and administrator-only Swagger routes registered in routes. The
// remaining derived-history and Plugin handlers stay compiled, registered,
// and directly tested through the raw s.Handler() (no policy layer) that this
// package's own test suite has always used -- what a later step adds is the
// principal a VerifiedBrowserDeferred or Plugin policy needs to check against,
// plus the handler rewrite that binds it to the caller instead of
// Config.UserID. See policy.go's package doc comment for the full argument,
// and docs/architecture.md for how this replaced the previous blanket
// startup refusal (internal/tradelog/web.ErrAuthenticationRequired, removed
// by issue #28).
//
// journal.db is the irreplaceable operator record (see internal/journal's
// doc comment), never market.db -- so a Server owns one journal connection
// pool for its whole lifetime. There are three ways a handler reaches it,
// and the difference is the ownership boundary: journalForPrincipal scopes
// to the AUTHENTICATED CALLER (every route in offers_api.go); journalHandle
// scopes to the server's own Config.UserID and backs only the not-yet-ported
// handlers and the CLI-driven pipeline tick -- a production server sets no
// Config.UserID at all, so this fails closed there; and rawJournalCtx is
// unscoped to any Account, which is what the identity/session repositories
// issue #29 (T2) added reach for auth.go's login/logout and session_api.go's
// session listing/revocation -- Accounts and Sessions have no single owner
// to bind, unlike a personal row. There is deliberately no production
// startup import of the RuneLite plugin's local Offer History File or
// background scheduler tick -- both require an authenticated owner to scope
// to. The temporary localhost-only adapter in insecure_local.go is the
// explicit exception: process configuration supplies one validated owner
// while issues #6, #9, and #11 remain unfinished.
//
// This package also serves the shortlist quote the RuneLite plugin will
// poll once a caller can be scoped (GET /api/quote/{item_id}) -- a
// distinct from the historical CLI shortlist stored in the journal.
// Running the fetch/evaluate pipeline behind it means talking to the live
// wiki API, which belongs to cmd/flip, not this package -- importing it
// here would create an import cycle. Server instead takes a Hooks value,
// closing over that pipeline, so this package depends on cmd/flip in
// neither direction. A Server built with nil Hooks (a bare offer-ledger
// viewer, used by tests that have no need to talk to the wiki) serves
// every ledger-derived endpoint normally and answers /api/quote with 503.
package web

import (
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
	"runtime/debug"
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
	// UserID is the Account the NOT-YET-PORTED personal handlers and the
	// pipeline tick are scoped to -- everything that still reaches
	// journalHandle rather than journalForPrincipal. There is deliberately
	// no first-account fallback and no per-request selector: journal.db is
	// shared, and a caller choosing an owner is exactly the thing a shared
	// service must never allow.
	//
	// It is NOT how an authenticated request's owner is chosen. Since issue
	// #31 the routes SecureHandler actually exposes (offers_api.go) scope to
	// the caller's Principal, so this field has no influence on them at all;
	// a real deployment leaves it unset (cmd/flip/web.go), and the remaining
	// journalHandle-backed endpoints therefore fail closed with HTTP 500
	// rather than serving somebody's data by guess. It stays a Config field
	// -- rather than disappearing -- because this package's own
	// handler-correctness tests need a concrete owner to scope fixtures to
	// (see web_test.go/mustNewServer), and because the localhost scheduler tick genuinely has one. Issue #32 (T5) removes the last handler that
	// reads it.
	UserID auth.UserID
	Cfg    *config.Config
	Hooks  Hooks
	Logger *log.Logger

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
	// resolving it once at construction costs nothing. RunPipelineTick
	// stamps every `runs` row it journals with this value. Left "" by
	// callers that never journal from a tick (most tests, and any Server
	// built with nil Hooks); NewServer falls back to "(unknown)", matching
	// gitSHA()'s own fallback for a missing/unreadable git repo.
	GitSHA string

	// Semantics is the journal.Suggestion column-meaning version
	// RunPipelineTick stamps on every `runs` row it journals -- the SAME
	// value cmd/flip's `scoringSemantics` constant defines for journaled
	// scoring rows, threaded in here at construction so the scheduler stamps
	// rows with the correct semantics stratum
	// (see internal/grade's package doc comment on why grading must never
	// blend two different semantics versions). Zero is not a valid "unset,
	// use a sane default" state here -- there's no default this package
	// could safely guess -- so a caller that wants the live scheduler to
	// journal must set this explicitly.
	Semantics int64
}

// Server is one running (or not-yet-started) `flip web` instance. Every
// exported method is safe for concurrent use: net/http serves each request
// on its own goroutine, so any mutable field the request handlers touch --
// the cached live shortlist, the plugin's last-reported gold figure -- is
// guarded by mu.
type Server struct {
	journalPath string
	webDist     string
	userID      auth.UserID
	journalMu   sync.Mutex
	journal     *journal.Journal
	// opening is non-nil while a request is opening the journal outside
	// journalMu (it is closed when that open ends); closed is set by Close.
	// See openedJournal.
	opening chan struct{}
	closed  bool
	// openFailure remembers a failed lazy Open; see openBackoff.
	openFailure openBackoff
	// openJournal opens journal.db; see openServerJournal.
	openJournal func(path string) (*journal.Journal, error)
	scoped      *journal.UserJournal
	cfg         *config.Config
	hooks       Hooks
	logger      *log.Logger
	taxRules    matching.TaxRules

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
	// recommendationsUnavailable/decisionsUnavailable/quoteUnavailable are
	// the precomputed safe-503 responders policy.go's PolicyVerifiedUnavailable
	// case dispatches to for a verified caller -- precomputed once here
	// (the CSRF-wrapped ones cannot be built per-request without repeatedly
	// re-wrapping s.csrf) rather than reached through s.mux, so a verified
	// caller for these three routes NEVER invokes the legacy handler that
	// pattern is ALSO registered to for this package's own raw-Handler()
	// regression suite (see policy.go's PolicyVerifiedUnavailable doc
	// comment for why the two must stay separate).
	recommendationsUnavailable http.HandlerFunc
	decisionsUnavailable       http.HandlerFunc
	quoteUnavailable           http.HandlerFunc
	// gitSHA/semantics are what RunPipelineTick stamps on every `runs` row
	// it journals -- see Config.GitSHA/Config.Semantics for where they come
	// from and why they're resolved once at construction rather than per
	// tick.
	gitSHA    string
	semantics int64

	mu sync.Mutex
	// liveShortlists/liveShortlistPicks are keyed by trade-horizon tier
	// (minutes). One scheduler tick fetches once and scores every
	// configured tier off that snapshot, publishing all of them under one
	// acquisition of mu, so a request can never read one tier from this
	// tick and another from the last. A tier absent from the map has simply
	// not been ticked yet -- handlers serve the zero liveShortlistState for
	// it, exactly as they served the pre-first-tick zero value before.
	liveShortlists     map[int]liveShortlistState
	liveShortlistPicks map[int][]pickWithEval
	// tickGen counts full pipeline ticks, incremented under mu when
	// RunPipelineTick STARTS. Both publishers capture it before their slow
	// work and re-check it before writing, so neither can publish over a
	// newer tick's state -- see refreshLiveBudget's doc comment.
	tickGen uint64

	// refreshMu serializes refreshLiveBudget's body. It is never held
	// while mu is, and mu is never held across a Hooks call.
	refreshMu sync.Mutex

	mux *http.ServeMux
}

// upgradeLockWait is how long this server's lazy journal open waits for another
// process to finish upgrading the journal. The open runs outside the lock that
// journal-backed requests take (see openedJournal) and the other requests wait for
// it for at most openWait, so this is half of that: long enough that the usual
// outcome is finding the journal upgraded, and short enough that when it is not,
// the open fails -- and is recorded -- while the requests waiting on it are still
// waiting, so they see that failure rather than a bare timeout of their own.
const upgradeLockWait = openWait / 2

// openServerJournal is how the server opens journal.db, except in tests.
func openServerJournal(path string) (*journal.Journal, error) {
	return journal.OpenWith(path, journal.Options{UpgradeLockWait: upgradeLockWait})
}

// NewServer builds a Server. The journal pool is opened lazily and retained
// for the server's lifetime, on first use by a handler that needs it. This
// keeps non-journal endpoints available when the database is temporarily
// inaccessible, and -- deliberately -- means a Server whose SecureHandler()
// never routes a request to a journal-backed handler never opens journal.db
// at all: no startup import, no background scheduler tick, matching issue
// #28's acceptance criteria that web startup and background work never read
// the local Offer History File or create personal runs without an
// authenticated owner. Issue #29 (T2) is the first feature that changes this
// for a real deployment: GET /api/auth/csrf, POST /api/auth/login,
// GET /api/me, POST /api/auth/logout, GET /api/sessions, and DELETE
// /api/sessions/{id} all reach the unscoped identity/session tables (see
// rawJournalCtx), so a `flip web` process actually serving login opens journal.db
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
	s := &Server{
		journalPath:        journalPath,
		openJournal:        openServerJournal,
		webDist:            webDist,
		userID:             cfg.UserID,
		cfg:                cfg.Cfg,
		hooks:              cfg.Hooks,
		logger:             logger,
		taxRules:           matching.DefaultTaxRules,
		gitSHA:             gitSHA,
		semantics:          cfg.Semantics,
		liveShortlists:     map[int]liveShortlistState{},
		liveShortlistPicks: map[int][]pickWithEval{},
		security:           cfg.Security,
		mail:               cfg.Mail,
		csrf:               newCSRFMiddleware(cfg.Security.CSRFKey),
		limits:             newLimiters(cfg.Security.CookieHashKey),
	}
	s.sessions = newSessionManager(newSessionStore(s))
	s.recommendationsUnavailable = wrapHandlerFunc(s.csrf, handleUnavailable(
		"Recommendation creation is not implemented in this build."))
	s.decisionsUnavailable = wrapHandlerFunc(s.csrf, handleUnavailable(
		"Decision recording is not implemented in this build."))
	s.quoteUnavailable = handleUnavailable("On-demand quotes are not implemented in this build.")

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
func (s *Server) journalHandle(ctx context.Context) (*journal.UserJournal, error) {
	if strings.TrimSpace(string(s.userID)) == "" {
		// No configured owner (a production server): fail closed without opening,
		// or waiting on an open, for a handle that could never be scoped.
		return nil, journal.ErrNoOwner
	}
	s.journalMu.Lock()
	scoped := s.scoped
	s.journalMu.Unlock()
	if scoped != nil {
		return scoped, nil
	}
	j, err := s.openedJournal(ctx)
	if err != nil {
		return nil, err
	}
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	if s.scoped != nil {
		return s.scoped, nil
	}
	if s.journal != j {
		markJournalUnavailable(ctx, openBaseCooldown)
		return nil, errServerClosed // closed between opening and scoping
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
	j, err := s.rawJournalCtx(ctx)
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

// rawJournalCtx opens (if needed) and returns the server's raw *journal.Journal,
// unscoped to any Account. It is what issue #29's login/session/identity
// code reaches: Accounts and Sessions have no single owner to bind, unlike
// every personal repository journalHandle hands out. Both methods share the
// same lazily-opened pool (openedJournal), so a server never opens journal.db
// twice regardless of which one a handler calls first. If the journal is still
// being opened by another request, waiting for it ends when ctx does.
func (s *Server) rawJournalCtx(ctx context.Context) (*journal.Journal, error) {
	return s.openedJournal(ctx)
}

// errJournalOpening is what a request gets when the journal is still being
// opened, after waiting openWait for that to finish.
var errJournalOpening = errors.New("web: the journal is still being opened or upgraded by another request; try again shortly")

// openWait is how long a request waits for another request's in-flight open of
// the journal before giving up. An ordinary open takes milliseconds and is simply
// waited for; one that is backing up and upgrading an older journal can take far
// longer, and the requests behind it give up rather than pile up indefinitely.
const openWait = 10 * time.Second

// openedJournal returns the server's journal pool, opening it on first use.
//
// The open can be long -- opening an older journal backs it up and upgrades it --
// so it does not run under journalMu, which every journal-backed request takes
// briefly, and it does not run on any request's goroutine either. The first
// request to find the journal closed starts it in a goroutine of its own (runOpen),
// and every request that needs the journal, that first one included, waits for it
// the same way: until it finishes, until the request's own context ends, or for at
// most openWait. So a client that disconnects is released at once, a long upgrade
// does not pile requests up, and the open itself runs to completion either way. A
// failed open is remembered (see openBackoff) so a request storm does not repeat
// it.
func (s *Server) openedJournal(ctx context.Context) (*journal.Journal, error) {
	var waitUntil time.Time // set once, the first time this request has to wait
	for {
		s.journalMu.Lock()
		if s.journal != nil {
			j := s.journal
			s.journalMu.Unlock()
			clearJournalUnavailable(ctx) // an earlier wait of this request is over
			return j, nil
		}
		if s.closed {
			s.journalMu.Unlock()
			markJournalUnavailable(ctx, openBaseCooldown)
			return nil, errServerClosed
		}
		if err := s.openFailure.blocked(time.Now()); err != nil {
			retryIn := time.Until(s.openFailure.until)
			s.journalMu.Unlock()
			if errors.Is(err, journal.ErrUpgradeLocked) {
				markJournalUnavailable(ctx, retryIn) // another process is upgrading: retryable
			}
			return nil, &openError{cause: err}
		}
		inflight := s.opening
		if inflight == nil {
			inflight = make(chan struct{})
			s.opening = inflight
			go s.runOpen(inflight)
		}
		s.journalMu.Unlock()

		if waitUntil.IsZero() {
			waitUntil = time.Now().Add(openWait)
		}
		t := time.NewTimer(time.Until(waitUntil))
		select {
		case <-inflight: // finished, one way or the other: look again
			t.Stop()
		case <-ctx.Done():
			t.Stop()
			markJournalUnavailable(ctx, openBaseCooldown) // a proxy's deadline or a client that left, not a fault
			return nil, ctx.Err()
		case <-t.C:
			// The wait is up. If the open finished at the same instant, say so
			// rather than failing a request whose journal is ready.
			select {
			case <-inflight:
			default:
				markJournalUnavailable(ctx, openBaseCooldown)
				return nil, errJournalOpening
			}
		}
	}
}

// runOpen opens the journal and publishes the result: the pool, or a remembered
// failure. It runs in its own goroutine, so a panic in the open (a driver bug, a
// bad upgrade step) is recorded and logged -- never allowed to take the process
// down or to leave the open marked as running, which would make every later
// request wait out openWait for a journal that can never open.
//
// It deliberately takes no context: it is shared by every request waiting on it,
// and an upgrade interrupted by one client's disconnect would only be rolled back
// and redone by the next request. Waiters leave on their own context; the open
// finishes.
func (s *Server) runOpen(done chan struct{}) {
	var (
		opened *journal.Journal
		err    error
	)
	settled := false
	// One deferred function both classifies how the open ended and publishes the
	// result, so it runs however the goroutine exits: a return, a panic, or
	// runtime.Goexit (which skips everything after a closure but not defers).
	defer func() {
		if !settled {
			if r := recover(); r != nil {
				err = fmt.Errorf("%w: %v", errOpenPanicked, r)
				s.logger.Printf("flip web: opening the journal panicked: %v\n%s", r, debug.Stack())
			} else {
				err = errOpenAbandoned // the goroutine exited without a panic (runtime.Goexit)
			}
		}
		if err != nil {
			// Logged before the result is published, so a request woken by it
			// never answers ahead of the log line that explains its error.
			s.logger.Printf("flip web: open journal: %v", err)
		}
		s.journalMu.Lock()
		s.opening = nil
		close(done)
		switch {
		case err != nil:
			s.openFailure.record(err, time.Now())
			s.journalMu.Unlock()
		case s.closed:
			// The server was closed while this open ran: do not keep its pool. It is
			// closed before the lock is released, so a Close that was waiting on this
			// open cannot return while the pool is still open.
			_ = opened.Close()
			s.journalMu.Unlock()
		default:
			s.openFailure.clear()
			s.journal = opened
			s.journalMu.Unlock()
		}
	}()
	opened, err = s.openJournal(s.journalPath)
	settled = true
}

// errOpenPanicked is what the open backoff remembers when opening the journal
// panicked.
var errOpenPanicked = errors.New("web: opening the journal panicked")

// errOpenAbandoned is what the open backoff remembers when the request opening
// the journal exited without finishing and without panicking.
var errOpenAbandoned = errors.New("web: the request opening the journal exited before it finished")

// openError is what a request is told when the journal could not be opened. The
// cause -- paths, a panic value -- is logged where it happens and kept for
// errors.Is/As, but its text never reaches a client: handlers answer with
// err.Error().
type openError struct{ cause error }

func (e *openError) Error() string {
	return "web: the journal could not be opened; the server log has the details"
}

func (e *openError) Unwrap() error { return e.cause }

// errServerClosed is what a request gets for the journal after the server closed.
var errServerClosed = errors.New("web: the server is closed")

// Close closes the journal connection pool owned by the server. Call it only
// after the HTTP server and background scheduler have stopped. A journal open
// still running when Close is called is waited for, briefly; if it outlasts that
// it closes its own pool when it finishes (see openedJournal). Close is final: a
// closed Server opens no journal again, and its journal-backed routes answer
// errServerClosed.
func (s *Server) Close() error {
	s.journalMu.Lock()
	s.closed = true
	inflight := s.opening
	s.journalMu.Unlock()
	if inflight != nil {
		// Give an open still running a bounded time to finish: it closes its own
		// pool when it sees the server closed, and Close should not report the
		// server's pools closed while one is still being opened.
		t := time.NewTimer(closeWaitForOpen)
		select {
		case <-inflight:
		case <-t.C:
		}
		t.Stop()
	}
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

// closeWaitForOpen is how long Close waits for a journal open that is still
// running (an upgrade can take far longer; Close does not wait for all of it).
const closeWaitForOpen = 5 * time.Second

// Handler returns the Server's http.Handler, for use with httptest or a
// real http.Server.
func (s *Server) Handler() http.Handler { return journalUnavailableMiddleware(s.mux) }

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
// caller and their handlers scope to that Principal (offers_api.go). Every
// OTHER previously-personal handler (flips, timeseries, top-items,
// decisions, quote, offer-observations, swagger) stays registered, at the
// policy that still denies it, so the registry's completeness covers them
// too -- they are simply unreachable through SecureHandler() until their
// owning step (see each policy's doc comment in policy.go) gives that
// policy something to check.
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
	s.register("GET /login", PolicyPublic, s.handlePageShell)
	s.register("GET /register", PolicyPublic, s.handlePageShell)
	s.register("GET /verify-email", PolicyPublic, s.handlePageShell)
	s.register("GET /authorize", PolicyBrowserPage, s.handlePageShell)
	s.register("GET /assets/{path...}", PolicyPublic, s.handleAsset)
	s.register("GET /favicon.svg", PolicyPublic, s.handleFavicon)
	s.register("GET /{$}", PolicyVerifiedBrowserPage, s.handlePageShell)
	s.register("GET /account", PolicyBrowserPage, s.handlePageShell)
	s.register("GET /account/sessions", PolicyBrowserPage, s.handlePageShell)

	// The owned Offer ledger (issue #31/T4, offers_api.go): a verified
	// Browser caller reaches these three through SecureHandler, and each
	// reads or writes ONLY the Portfolio of the Principal that policy layer
	// authorized. The override write is CSRF-protected here, innermost of
	// the policy middleware, so authentication and current Account
	// eligibility are checked before the token is (see csrf.go).
	s.register("GET /api/last-buy/{item_id}", PolicyVerifiedBrowser, s.handleLastBuy)
	s.register("GET /api/offers", PolicyVerifiedBrowser, s.handleGetOffers)
	s.register("PUT /api/overrides/{uuid}", PolicyVerifiedBrowser, wrapHandlerFunc(s.csrf, s.handleSetOverride))

	// The derived-history reads stay denied: their handlers still read
	// through Config.UserID, and issue #32 (T5) is the slice that ports them
	// to the caller's Principal -- see PolicyVerifiedBrowserDeferred in policy.go.
	s.register("GET /api/flips", PolicyVerifiedBrowserDeferred, s.handleFlips)
	s.register("GET /api/timeseries", PolicyVerifiedBrowserDeferred, s.handleTimeseries)
	s.register("GET /api/top-items", PolicyVerifiedBrowserDeferred, s.handleTopItems)

	// PolicyVerifiedUnavailable: a verified Browser caller is answered by a
	// safe 503, never by these patterns' registered handler -- see policy.go's
	// PolicyVerifiedUnavailable and dispatchUnavailable doc comments. Issue
	// #93 gave this package a real Plugin bearer verifier, but these three
	// routes do not carry a Plugin policy yet: recommendations:read scopes
	// the recommendation/quote reads and decisions:write scopes overrides
	// "as their owning issues define" (issue #93's acceptance criteria), so
	// wiring a scoped Plugin caller into THESE patterns is still each
	// route's own owning slice to do, exactly like PolicyVerifiedBrowserDeferred
	// above.
	// handleQuote/handleDecisions stay registered here, unchanged, because
	// this package's own raw-Handler() regression suite (web_test.go,
	// horizon_test.go) still exercises their real behavior directly.
	s.register("GET /api/quote/{item_id}", PolicyVerifiedUnavailable, s.handleQuote)
	s.register("POST /api/decisions", PolicyVerifiedUnavailable, s.handleDecisions)
	s.register("POST /api/recommendations", PolicyVerifiedUnavailable, s.recommendationsUnavailable)

	// POST /api/offers and POST /api/offer-observations stay PolicyPlugin,
	// unlike quote/decisions/recommendations above -- see
	// PolicyVerifiedUnavailable's doc comment for why: api.md scopes both to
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
func (s *Server) handlePageShell(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/login" || r.URL.Path == "/register" ||
		r.URL.Path == "/verify-email" || r.URL.Path == "/authorize" {
		w.Header().Set("Referrer-Policy", "no-referrer")
	}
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
	if accepted > 0 {
		s.refreshLiveBudget()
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

	if len(*payload.Offers) > 0 {
		s.refreshLiveBudget()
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
