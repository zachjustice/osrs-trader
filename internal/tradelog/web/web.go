// Package web serves the flip trade-log JSON API over journal.db.
//
// Every route here is one Account's Portfolio, and this build's route
// registry (policy.go) still cannot authenticate the caller of most of
// them -- browser login is a later step (plans/userlogin/README.md step
// 03's T2). So SecureHandler(), the entry point cmd/flip/web.go binds to a
// real listener, denies everything except the routes explicitly classified
// PolicyPublic in routes(): GET /api/tax-config and GET /api/auth/csrf.
// Every other handler below stays compiled, registered, and directly
// tested through the raw s.Handler() (no policy layer) that this package's
// own test suite has always used -- what a later step adds is the
// principal a Browser/VerifiedBrowser/Plugin/Admin policy needs to check
// against, not a rewrite of these handlers. See policy.go's package doc
// comment for the full argument, and docs/architecture.md for how this
// replaced the previous blanket startup refusal
// (internal/tradelog/web.ErrAuthenticationRequired, removed by issue #28).
//
// journal.db is the irreplaceable operator record (see internal/journal's
// doc comment), never market.db -- so a Server owns one journal connection
// pool for its whole lifetime and caches its Account-scoped journal handle;
// every endpoint reaches personal tables through that handle's
// repositories. A production SecureHandler() server never opens it at all
// in this build: no publicly-reachable route touches the journal, and
// there is deliberately no startup import of the RuneLite plugin's local
// Offer History File or background scheduler tick -- both require an
// authenticated owner to scope to, which this build cannot supply (see
// issue #28's acceptance criteria on removing implicit single-user
// startup behavior).
//
// This package also serves the shortlist quote the RuneLite plugin will
// poll once a caller can be scoped (GET /api/quote/{item_id}) -- a
// different thing from the CLI's own journaled shortlist from `flip run`.
// Running the fetch/evaluate pipeline behind it means talking to the live
// wiki API, which belongs to cmd/flip, not this package -- importing it
// here would create an import cycle. Server instead takes a Hooks value,
// closing over that pipeline, so this package depends on cmd/flip in
// neither direction. A Server built with nil Hooks (a bare offer-ledger
// viewer, used by tests that have no need to talk to the wiki) serves
// every ledger-derived endpoint normally and answers /api/quote with 503.
package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/alexedwards/scs/v2"
	httpSwagger "github.com/swaggo/http-swagger"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/journal"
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
	// UserID is the Account every personal read and write this server makes
	// is scoped to. There is deliberately no first-account fallback and no
	// per-request selector: journal.db is shared, and an unauthenticated
	// caller choosing an owner is exactly the thing a shared service must
	// never allow. It stays a Config field -- rather than disappearing --
	// because this package's own handler-correctness tests need a concrete
	// owner to scope fixtures to (see web_test.go/mustNewServer); a real
	// SecureHandler() deployment in this build never sets it, because no
	// route it actually exposes touches the journal (see the package doc
	// comment). Every journal-backed endpoint reports a missing owner as
	// HTTP 500 rather than serving somebody's data by guess.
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
	// value cmd/flip's `cliSemantics` constant gives `flip run`'s own
	// RecordRun call, threaded in here at construction so both paths stamp
	// identical rows with identical meaning under one semantics stratum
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
	userID      auth.UserID
	journalMu   sync.Mutex
	journal     *journal.Journal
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
	csrf     func(http.Handler) http.Handler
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
// rawJournal), so a `flip web` process actually serving login opens journal.db
// from its first such request -- there is still no startup-time open. The
// caller must Close the server on shutdown.
func NewServer(cfg Config) *Server {
	journalPath := cfg.JournalPath
	if journalPath == "" {
		journalPath = journal.DefaultJournalPath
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
	opened, err := journal.Open(s.journalPath)
	if err != nil {
		return nil, err
	}
	s.journal = opened
	return opened, nil
}

// Close closes the journal connection pool owned by the server. Call it only
// after the HTTP server and background scheduler have stopped.
func (s *Server) Close() error {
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
// GET /api/tax-config and the login/CSRF entry points are PolicyPublic;
// identity and session-management routes are PolicyBrowser. GET / (the
// personal root / future Account navigation shell,
// api.md's common rules) is classified PolicyBrowser and denied until issue
// #33 applies its approved policy; there is deliberately no static-asset or
// SPA-serving fallback registered under it in this build (CLAUDE.md: "web/
// dist is generated and gitignored ... nothing serves it until
// authentication lands").
//
// POST /api/import and GET /api/recommendations are gone outright (issue
// #28's acceptance criteria: "Remove ... including compatibility
// registrations") -- see recommendations.go's removal. Every other
// previously-personal handler (offers, flips, timeseries, top-items,
// last-buy, overrides, decisions, quote, offer-observations, swagger)
// stays registered, at its target policy, so the registry's completeness
// covers them too -- they are simply unreachable through SecureHandler()
// until their owning step (see each policy's doc comment in policy.go)
// gives that policy something to check.
func (s *Server) routes() {
	s.register("GET /api/tax-config", PolicyPublic, s.handleTaxConfig)
	s.register("GET /api/auth/csrf", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleCSRFToken))
	s.register("POST /api/auth/login", PolicyPublic, wrapHandlerFunc(s.csrf, s.handleLogin))
	s.register("POST /api/auth/logout", PolicyBrowser, wrapHandlerFunc(s.csrf, s.handleLogout))
	s.register("GET /api/me", PolicyBrowser, s.handleMe)
	s.register("GET /api/sessions", PolicyBrowser, s.handleSessions)
	s.register("DELETE /api/sessions/{id}", PolicyBrowser, wrapHandlerFunc(s.csrf, s.handleDeleteSession))

	s.register("GET /", PolicyBrowser, s.handleRoot)

	s.register("GET /api/last-buy/{item_id}", PolicyVerifiedBrowser, s.handleLastBuy)
	s.register("GET /api/offers", PolicyVerifiedBrowser, s.handleGetOffers)
	s.register("GET /api/flips", PolicyVerifiedBrowser, s.handleFlips)
	s.register("GET /api/timeseries", PolicyVerifiedBrowser, s.handleTimeseries)
	s.register("GET /api/top-items", PolicyVerifiedBrowser, s.handleTopItems)
	s.register("PUT /api/overrides/{uuid}", PolicyVerifiedBrowser, s.handleSetOverride)

	// PolicyVerifiedUnavailable: a verified Browser caller (or, once issue #6
	// lands, a scoped Plugin bearer caller) is answered by a safe 503, never
	// by these patterns' registered handler -- see policy.go's
	// PolicyVerifiedUnavailable and dispatchUnavailable doc comments.
	// handleQuote/handleDecisions stay registered here, unchanged, because
	// this package's own raw-Handler() regression suite (web_test.go,
	// horizon_test.go) still exercises their real behavior directly.
	s.register("GET /api/quote/{item_id}", PolicyVerifiedUnavailable, s.handleQuote)
	s.register("POST /api/decisions", PolicyVerifiedUnavailable, s.handleDecisions)
	s.register("POST /api/recommendations", PolicyVerifiedUnavailable, s.recommendationsUnavailable)

	// POST /api/offers and POST /api/offer-observations stay PolicyPlugin,
	// unlike quote/decisions/recommendations above -- see
	// PolicyVerifiedUnavailable's doc comment for why: api.md scopes both to
	// Plugin bearer credentials only, and no verifier exists until issue #6.
	s.register("POST /api/offers", PolicyPlugin, s.handlePushOffers)
	s.register("POST /api/offer-observations", PolicyPlugin, s.handleOfferObservations)

	// GET /swagger/index.html renders the OpenAPI spec (generated from the
	// @-annotations above each handler by `swag init`, see
	// internal/tradelog/web/docs) as a browsable UI on this same process/
	// port -- no separate viewer or hand-maintained spec file to drift.
	// PolicyAdmin: issue #28's acceptance criteria keep Swagger denied
	// until its owning slice (issue #33) implements administrator
	// authorization.
	s.register("GET /swagger/", PolicyAdmin, httpSwagger.WrapHandler)
}

// handleRoot is the personal root's placeholder handler: directly testable
// through the raw Handler() (see TestRootPathIsNotFound), and never reached
// through SecureHandler() in this build because GET / is PolicyBrowser,
// which denies unconditionally (policy.go). It answers 404, not 500 or a
// filesystem listing, so a raw-Handler() caller learns nothing about the
// host filesystem either way.
func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, "not found")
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

// -- /api/last-buy/{item_id} ----------------------------------------------

// @Summary      Get the last recorded buy price for an item
// @Tags         offers
// @Produce      json
// @Param        item_id  path      int  true  "Item id"
// @Success      200      {object}  LastBuyDoc
// @Failure      422      {object}  ErrorDetail
// @Failure      500      {object}  ErrorDetail
// @Router       /api/last-buy/{item_id} [get]
func (s *Server) handleLastBuy(w http.ResponseWriter, r *http.Request) {
	itemID, ok := parseIntPathParam(r, "item_id")
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "item_id must be an integer")
		return
	}
	j, err := s.journalHandle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	offersRepo := j.Offers()
	price, err := offersRepo.LastBuyPrice(itemID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item_id": itemID, "last_buy_price": price})
}

// -- POST /api/offers ---------------------------------------------------------

// @Summary      Upsert raw GE offer records
// @Description  Malformed array entries (not an object, missing an "offer" object, or a flatten failure) are silently dropped rather than failing the whole request.
// @Tags         offers
// @Accept       json
// @Produce      json
// @Param        body  body      []map[string]interface{}  true  "Array of {id, name, offer} records"
// @Success      200   {object}  PushOffersResultDoc
// @Failure      422   {object}  ErrorDetail  "body must be a JSON array"
// @Failure      500   {object}  ErrorDetail
// @Router       /api/offers [post]
func (s *Server) handlePushOffers(w http.ResponseWriter, r *http.Request) {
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

	j, err := s.journalHandle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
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
	s.backfillDecisionOfferUUIDs(records)
	writeJSON(w, http.StatusOK, map[string]any{"accepted": accepted})
}

// -- POST /api/offer-observations -------------------------------------------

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

// @Summary      Store a batch of raw GE offer observations
// @Description  Upserts normalized parent offers, then appends every valid observation in one transaction. Already-present event IDs are acknowledged without rewriting history; permanently invalid events are returned in rejected_events while valid events commit.
// @Tags         offers
// @Accept       json
// @Produce      json
// @Param        body  body      OfferObservationBatchRequestDoc  true  "Cross-offer observation batch"
// @Success      200   {object}  OfferObservationBatchResponseDoc
// @Failure      422   {object}  ErrorDetail  "unparseable or invalid batch envelope"
// @Failure      500   {object}  ErrorDetail
// @Router       /api/offer-observations [post]
func (s *Server) handleOfferObservations(w http.ResponseWriter, r *http.Request) {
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

	j, err := s.journalHandle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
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
	s.backfillDecisionOfferUUIDs(*payload.Offers)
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
func (s *Server) backfillDecisionOfferUUIDs(records []journal.OfferRecord) {
	var buys []journal.OfferRecord
	for _, rec := range records {
		if rec.IsBuy {
			buys = append(buys, rec)
		}
	}
	if len(buys) == 0 {
		return
	}
	j, err := s.journalHandle()
	if err != nil {
		s.logger.Printf("flip web: open journal for decision offer_uuid backfill: %v", err)
		return
	}
	for _, rec := range buys {
		if _, err := j.BackfillDecisionOfferUUID(rec.ItemID, rec.UUID); err != nil {
			s.logger.Printf("flip web: backfill decision offer_uuid item_id=%d uuid=%s: %v", rec.ItemID, rec.UUID, err)
		}
	}
}

// -- GET /api/offers ----------------------------------------------------------

// offerJSON is one GET /api/offers row: an OfferRow flattened with its
// current override (nil if none).
type offerJSON struct {
	UUID          string  `json:"uuid"`
	ItemID        int64   `json:"item_id"`
	ItemName      string  `json:"item_name"`
	IsBuy         bool    `json:"is_buy"`
	Price         int64   `json:"price"`
	QtyFilled     int64   `json:"qty_filled"`
	QtyTotal      int64   `json:"qty_total"`
	Slot          *int64  `json:"slot"`
	State         string  `json:"state"`
	CompletedAtMs *int64  `json:"completed_at_ms"`
	PostedAtMs    *int64  `json:"posted_at_ms"`
	ImportedAtMs  int64   `json:"imported_at_ms"`
	Override      *string `json:"override"`
}

// @Summary      List all imported GE offers
// @Tags         offers
// @Produce      json
// @Success      200  {array}   offerJSON
// @Failure      500  {object}  ErrorDetail
// @Router       /api/offers [get]
func (s *Server) handleGetOffers(w http.ResponseWriter, r *http.Request) {
	j, err := s.journalHandle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	offersRepo := j.Offers()
	rows, err := offersRepo.AllOffers()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	overridesRepo := j.Overrides()
	overrideMap, err := overridesRepo.AllOverrides()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	out := make([]offerJSON, 0, len(rows))
	for _, o := range rows {
		var override *string
		if v, ok := overrideMap[o.UUID]; ok {
			override = &v
		}
		out = append(out, offerJSON{
			UUID: o.UUID, ItemID: o.ItemID, ItemName: o.ItemName, IsBuy: o.IsBuy,
			Price: o.Price, QtyFilled: o.QtyFilled, QtyTotal: o.QtyTotal, Slot: o.Slot,
			State: o.State, CompletedAtMs: o.CompletedAtMs, PostedAtMs: o.PostedAtMs,
			ImportedAtMs: o.ImportedAtMs, Override: override,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// -- PUT /api/overrides/{uuid} ------------------------------------------------

// @Summary      Set or clear a manual flip-classification override on an offer
// @Tags         offers
// @Accept       json
// @Produce      json
// @Param        uuid  path      string                  true  "Offer uuid"
// @Param        body  body      SetOverrideRequestDoc    true  "override: \"not_flip\" | \"force_flip\" | null"
// @Success      200   {object}  SetOverrideResultDoc
// @Failure      404   {object}  ErrorDetail  "unknown offer uuid"
// @Failure      422   {object}  ErrorDetail  "missing/invalid override field"
// @Failure      500   {object}  ErrorDetail
// @Router       /api/overrides/{uuid} [put]
func (s *Server) handleSetOverride(w http.ResponseWriter, r *http.Request) {
	uuid := r.PathValue("uuid")
	limitBody(w, r)

	var payload map[string]any
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		status, detail := decodeErrorResponse(err, "Body must include 'override'")
		writeError(w, status, detail)
		return
	}
	raw, present := payload["override"]
	if !present {
		writeError(w, http.StatusUnprocessableEntity, "Body must include 'override'")
		return
	}
	var override *string
	if raw != nil {
		str, ok := raw.(string)
		if !ok || !isValidOverrideValue(str) {
			writeError(w, http.StatusUnprocessableEntity,
				fmt.Sprintf("Invalid override %v; expected one of %v or null", raw, journal.ValidOverrides))
			return
		}
		override = &str
	}

	j, err := s.journalHandle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	offersRepo := j.Offers()
	exists, err := offersRepo.OfferExists(uuid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !exists {
		writeError(w, http.StatusNotFound, fmt.Sprintf("Unknown offer uuid: %s", uuid))
		return
	}

	overridesRepo := j.Overrides()
	if err := overridesRepo.SetOverride(uuid, override, nowMS()); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"uuid": uuid, "override": override})
}

func isValidOverrideValue(v string) bool {
	for _, o := range journal.ValidOverrides {
		if v == o {
			return true
		}
	}
	return false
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
