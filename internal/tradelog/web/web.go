// Package web serves the flip trade-log SPA and its JSON API over
// journal.db.
//
// Nothing binds it to a port today. Every route here is one Account's
// Portfolio, and this build cannot authenticate the caller of a request, so
// `flip web` refuses to start rather than exposing them -- see
// ErrAuthenticationRequired for the full argument, and cmd/flip/web.go for
// where the refusal is reported. What follows describes the server as it is
// built and tested here, and as it will run once there is an authenticated
// principal to scope a request to; the seams below are all already
// Account-scoped, so what that feature adds is the principal, not a rewrite.
//
// journal.db is the irreplaceable operator record (see internal/journal's
// doc comment), never market.db -- so a Server owns one journal connection
// pool for its whole lifetime and caches its Account-scoped journal handle;
// every endpoint reaches personal tables through that handle's repositories.
// On construction the
// server imports the Flip Copilot RuneLite plugin's own offer-history JSON
// (live + backup) into ge_offers through Account-scoped journal repositories;
// the Refresh button (POST /api/import)
// re-runs the same import on demand. A missing or unreadable plugin file at
// startup is logged and swallowed, not fatal -- the ledger is viewable
// (likely empty) and the operator can fix the path and hit Refresh, which
// surfaces the same failure as a 400 instead.
//
// This package also serves the recommendations the RuneLite plugin polls
// (GET /api/recommendations) -- a different thing from the CLI's own
// journaled shortlist from `flip run`. Running the fetch/evaluate pipeline
// behind those recommendations means talking to the live wiki API, which
// belongs to cmd/flip, not this package -- importing it here would create
// an import cycle. Server instead takes a Hooks value, closing over that
// pipeline, so this package depends on cmd/flip in neither direction --
// which is also why the refusal above cost no rewiring: LiveRemaining is
// handed an already-scoped repository, not a journal and an owner. A Server
// built
// with nil Hooks (a bare offer-ledger viewer, used by tests that have no
// need to talk to the wiki) serves every ledger-derived endpoint normally
// and answers /api/quote and /api/recommendations both with 503.
package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	httpSwagger "github.com/swaggo/http-swagger"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/taxes"
	"github.com/zachjustice/osrs-trader/internal/tradelog/matching"
	"github.com/zachjustice/osrs-trader/internal/tradelog/flipcopilot"
	_ "github.com/zachjustice/osrs-trader/internal/tradelog/web/docs"
)

// Config is everything NewServer needs to build a Server. JournalPath
// defaults to journal.DefaultJournalPath; LivePath/BackupPath default to the
// plugin's own real file locations. Cfg and Hooks are both optional
// (nil is a legal, deliberately degraded mode -- see the package doc
// comment); WebDist defaults to defaultWebDist(), the repo's built SPA
// beside the compiled binary.
type Config struct {
	JournalPath string
	// UserID is the Account every personal read and write this server makes
	// is scoped to. It is required, and there is deliberately no default,
	// no first-account fallback, and no per-request selector: journal.db is
	// shared, and an unauthenticated caller choosing an owner is exactly the
	// thing a shared service must never allow. Until browser authentication
	// lands, `flip web` resolves it once from an explicit --user; every
	// journal-backed endpoint reports a missing one as HTTP 500 rather than
	// serving somebody's data by guess.
	UserID     auth.UserID
	LivePath   string
	BackupPath string
	WebDist    string
	Cfg        *config.Config
	Hooks      Hooks
	Logger     *log.Logger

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
	livePath    string
	backupPath  string
	webDist     string
	cfg         *config.Config
	hooks       Hooks
	logger      *log.Logger
	taxRules    matching.TaxRules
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

// NewServer builds a Server and runs the startup offer import. The journal
// pool is opened lazily and retained for the server's lifetime. This keeps
// non-journal endpoints available when the database is temporarily
// inaccessible; journal-backed endpoints report that failure as HTTP 500.
// The caller must Close the server on shutdown.
func NewServer(cfg Config) *Server {
	journalPath := cfg.JournalPath
	if journalPath == "" {
		journalPath = journal.DefaultJournalPath
	}
	livePath := cfg.LivePath
	if livePath == "" {
		livePath = flipcopilot.DefaultLivePath
	}
	backupPath := cfg.BackupPath
	if backupPath == "" {
		backupPath = flipcopilot.DefaultBackupPath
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
		userID:             cfg.UserID,
		livePath:           livePath,
		backupPath:         backupPath,
		webDist:            webDist,
		cfg:                cfg.Cfg,
		hooks:              cfg.Hooks,
		logger:             logger,
		taxRules:           matching.DefaultTaxRules,
		gitSHA:             gitSHA,
		semantics:          cfg.Semantics,
		liveShortlists:     map[int]liveShortlistState{},
		liveShortlistPicks: map[int][]pickWithEval{},
	}

	if _, err := s.importOffers(); err != nil {
		s.logger.Printf("flip web: startup import failed: %v", err)
	}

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
	j := s.journal
	if j == nil {
		opened, err := journal.Open(s.journalPath)
		if err != nil {
			return nil, err
		}
		j = opened
		s.journal = opened
	}
	u, err := j.ForUser(s.userID)
	if err != nil {
		return nil, err
	}
	s.scoped = u
	return u, nil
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

func (s *Server) routes() {
	s.mux.HandleFunc("GET /api/tax-config", s.handleTaxConfig)
	s.mux.HandleFunc("GET /api/last-buy/{item_id}", s.handleLastBuy)
	s.mux.HandleFunc("GET /api/recommendations", s.handleRecommendations)
	s.mux.HandleFunc("GET /api/quote/{item_id}", s.handleQuote)
	s.mux.HandleFunc("POST /api/import", s.handleImport)
	s.mux.HandleFunc("POST /api/offers", s.handlePushOffers)
	s.mux.HandleFunc("POST /api/offer-observations", s.handleOfferObservations)
	s.mux.HandleFunc("POST /api/decisions", s.handleDecisions)
	s.mux.HandleFunc("GET /api/offers", s.handleGetOffers)
	s.mux.HandleFunc("GET /api/flips", s.handleFlips)
	s.mux.HandleFunc("GET /api/timeseries", s.handleTimeseries)
	s.mux.HandleFunc("GET /api/top-items", s.handleTopItems)
	s.mux.HandleFunc("PUT /api/overrides/{uuid}", s.handleSetOverride)

	// GET /swagger/index.html renders the OpenAPI spec (generated from the
	// @-annotations above each handler by `swag init`, see
	// internal/tradelog/web/docs) as a browsable UI on this same process/
	// port -- no separate viewer or hand-maintained spec file to drift.
	s.mux.HandleFunc("GET /swagger/", httpSwagger.WrapHandler)

	if info, err := os.Stat(s.webDist); err == nil && info.IsDir() {
		s.mux.Handle("/", http.FileServer(http.Dir(s.webDist)))
	} else {
		detail := fmt.Sprintf("Frontend build not found at %s. Run `npm run build` in web/.", s.webDist)
		s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusInternalServerError, detail)
		})
	}
}

// defaultWebDist locates the built SPA beside the compiled binary:
// <repo>/bin/flip -> <repo>/web/dist (see "Build with `go build -o
// bin/flip ./cmd/flip`" in plans/done/2026_08_22-go-migration.md). os.Executable() gives
// the path to where this code physically lives, not the caller's current
// working directory (which, under the e2e harness, is a throwaway
// per-test sandbox that never contains a web/ directory at all) -- get this
// relative path wrong and every request to `/` silently 500s.
func defaultWebDist() string {
	exe, err := os.Executable()
	if err != nil {
		return filepath.Join("web", "dist")
	}
	return filepath.Join(filepath.Dir(exe), "..", "web", "dist")
}

// -- small response helpers --------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError mirrors FastAPI's HTTPException JSON body: {"detail": "..."}.
func writeError(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}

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

// -- import / offer ledger --------------------------------------------------

// importOffers imports the plugin's live+backup JSON into journal.db, then
// re-fits the cached live shortlist to whatever gold/slots that leaves
// right now: a world hop, a manual Refresh, or the plugin catching up
// after a crash can all change which offers are open.
func (s *Server) importOffers() (journal.ImportResult, error) {
	j, err := s.journalHandle()
	if err != nil {
		return journal.ImportResult{}, fmt.Errorf("Import failed: %w", err)
	}
	result, err := flipcopilot.ImportOffers(j.Offers(), s.livePath, s.backupPath, nil)
	if err != nil {
		if _, ok := err.(*flipcopilot.ImportError); ok {
			return journal.ImportResult{}, err
		}
		return journal.ImportResult{}, fmt.Errorf("Import failed: %w", err)
	}
	s.refreshLiveBudget()
	return result, nil
}

// handleImport splits the two ways an import can fail, because they ask
// the operator for opposite things. A *flipcopilot.ImportError means the
// plugin file itself is missing, unreadable, or not JSON -- the operator's
// own path/config to fix, so 400. Anything else is this server failing:
// an unwritable journal.db, or a *journal.SchemaVersionError from a
// journal stamped by a newer binary. Reporting those as 400 tells the
// operator to go fix a plugin file that is perfectly fine.
//
// @Summary      Re-import the Flip Copilot plugin's offer-history file
// @Description  Backs the Refresh button. Re-runs the plugin offer-history import (live + backup JSON) into journal.db. No request body.
// @Tags         offers
// @Produce      json
// @Success      200  {object}  journal.ImportResult
// @Failure      400  {object}  ErrorDetail  "plugin file missing, unreadable, or not JSON"
// @Failure      500  {object}  ErrorDetail
// @Router       /api/import [post]
func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	result, err := s.importOffers()
	if err != nil {
		status := http.StatusInternalServerError
		var importErr *flipcopilot.ImportError
		if errors.As(err, &importErr) {
			status = http.StatusBadRequest
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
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
		writeError(w, http.StatusUnprocessableEntity, "body must be a JSON array")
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
		writeError(w, http.StatusUnprocessableEntity, "body must be a JSON observation batch object")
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
		writeError(w, http.StatusUnprocessableEntity, "Body must include 'override'")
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
