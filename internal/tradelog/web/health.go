package web

// health.go answers GET /health for operators and uptime monitors. A probe
// reads only state the server already holds -- the open journal pool, the
// newest installed generation and its Market Snapshots -- so a monitor
// polling it can never fetch the market, score, read a generation file,
// write, or open journal.db.

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/snapshot"
)

const healthPath = "/health"

// healthJournalTimeout bounds the journal read. A locked or wedged journal
// must answer the monitor as unhealthy, not hold its connection open.
const healthJournalTimeout = time.Second

const (
	healthOK          = "ok"
	healthUnavailable = "unavailable"
)

// Scheduler states in the administrator detail, which keep the name they
// had when flip web ran its own scheduler: they now describe the
// generations it installs from flip scorer. Only schedulerOK is ready.
const (
	schedulerOK       = "ok"
	schedulerDisabled = "disabled" // no generation directory or configuration: nothing is ever installed
	schedulerStarting = "starting" // no generation has loaded since startup
	schedulerFailing  = "failing"  // the newest generation is a failed cycle
	schedulerPartial  = "partial"  // the newest generation is a partial cycle
	schedulerStalled  = "stalled"  // no generation installed within two intervals
)

// marketDisabled is the market state of a server with no configured tiers.
const marketDisabled = "disabled"

type healthResponse struct {
	HTTP  string       `json:"http"`
	DB    string       `json:"db"`
	Admin *healthAdmin `json:"admin,omitempty"`
}

type healthAdmin struct {
	Scheduler         string `json:"scheduler"`
	Market            string `json:"market"`
	LastScoredAtMs    *int64 `json:"last_scored_at_ms"`
	TickStartedAtMs   *int64 `json:"tick_started_at_ms"`
	TickCompletedAtMs *int64 `json:"tick_completed_at_ms"`
	LatestMarketAtMs  *int64 `json:"latest_market_at_ms"`
	MailConfigured    bool   `json:"mail_configured"`
}

// generationRecord is the newest installed generation, as the Store
// installed it. The usable score times survive a later partial or failed
// generation, so an administrator still sees when the market was last
// scored into Snapshots the Store would serve.
type generationRecord struct {
	gen           uint64
	doneAtMs      int64
	startedAtMs   int64
	completedAtMs int64
	outcome       snapshot.Outcome
	scoredAtMs    int64
	observedAtMs  int64
}

// recordGeneration notes the outcome of v's generation, which the caller has
// just installed, and when it was installed, unless a newer generation's
// install already did.
func (s *Server) recordGeneration(v snapshot.View) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordGenerationLocked(v)
}

// recordGenerationLocked updates the record while installation holds s.mu.
func (s *Server) recordGenerationLocked(v snapshot.View) {
	if v.Generation() <= s.lastGeneration.gen {
		return
	}
	rec := s.lastGeneration
	rec.gen, rec.doneAtMs, rec.outcome = v.Generation(), snapshotClockMs(), v.Outcome()
	rec.startedAtMs, rec.completedAtMs = v.CycleTimes()
	if rec.outcome == snapshot.OutcomeScored {
		rec.scoredAtMs, rec.observedAtMs = v.ScoredAtMs(), v.LatestObservedAtMs()
	}
	s.lastGeneration = rec
}

// @Summary      Report server health
// @Description  Public and read-only. Anyone receives http and db; admin appears only for a verified, active Browser session whose Account currently holds the administrator role, reread on every probe. A pending or non-administrator Browser, an anonymous caller, and any request carrying an Authorization header (even beside an administrator cookie) receive the public body. db is ok only when the server's already-open journal answers a read at this build's schema version within one second; a journal the server has not opened, or one that is locked, slow or unusable, is unavailable. The status is 503 when the journal is unavailable, when the scheduler is unhealthy (no market generation from the scorer has been installed within two Market Snapshot intervals, the newest installed generation is a failed or partial cycle, or none has loaded since startup; an unreadable generation installs nothing), or when any configured tier's Market Snapshot is unusable by the same rule Recommendations apply; the public body does not say which. Unconfigured mail never changes the status. The probe never fetches the market, scores, writes or opens a database or generation file. Times are Unix milliseconds, null when unknown; last_scored_at_ms and latest_market_at_ms come from the newest installed generation whose Market Snapshots were served (a complete cycle) and are not advanced by a partial or failed one; tick_started_at_ms and tick_completed_at_ms use the scorer's wall time to measure the cycle that produced the newest installed generation, including a cache-served one. Any query parameter or body is 422. Every response is Cache-Control: no-store.
// @Tags         health
// @Produce      json
// @Success      200  {object}  HealthDoc
// @Failure      422  {object}  errorBody
// @Failure      503  {object}  HealthDoc  "the journal, the scorer's generations or the Market Snapshots are unhealthy; an administrator's admin detail names which"
// @Router       /health [get]
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if rejectQueryAndBody(w, r, "GET /health") {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), healthJournalTimeout)
	defer cancel()
	resp := healthResponse{HTTP: healthOK, DB: s.journalHealth(ctx)}
	rec, view := s.healthGeneration()
	scheduler, market := s.schedulerHealthFor(rec), s.marketHealthFor(view)
	ready := resp.DB == healthOK && scheduler == schedulerOK && market == healthOK
	if s.healthAdministrator(ctx, r) {
		resp.Admin = &healthAdmin{
			Scheduler:         scheduler,
			Market:            market,
			LastScoredAtMs:    nonZeroMs(rec.scoredAtMs),
			TickStartedAtMs:   nonZeroMs(rec.startedAtMs),
			TickCompletedAtMs: nonZeroMs(rec.completedAtMs),
			LatestMarketAtMs:  nonZeroMs(rec.observedAtMs),
			MailConfigured:    s.mail.Configured(),
		}
	}
	status := http.StatusOK
	if !ready {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, resp)
}

// journalHealth reads the schema stamp through the pool the server already
// holds. It never opens one: a server that has not opened its journal reports
// it unavailable. Overlapping callers share one bounded read.
type healthJournalRead struct {
	done    chan struct{}
	err     error
	waiters int // guarded by Server.journalProbeMu
}

func (s *Server) journalHealth(ctx context.Context) string {
	j := s.openJournal.Load()
	if j == nil {
		return healthUnavailable
	}
	s.journalProbeMu.Lock()
	read := s.journalProbe
	if read == nil {
		read = &healthJournalRead{done: make(chan struct{})}
		s.journalProbe = read
		go func() {
			probeCtx, cancel := context.WithTimeout(context.Background(), healthJournalTimeout)
			defer cancel()
			check := s.journalReadiness
			if check == nil {
				check = func(ctx context.Context, j *journal.Journal) error { return j.CheckReady(ctx) }
			}
			read.err = check(probeCtx, j)
			close(read.done)
			s.journalProbeMu.Lock()
			if s.journalProbe == read {
				s.journalProbe = nil
			}
			s.journalProbeMu.Unlock()
		}()
	}
	read.waiters++
	s.journalProbeMu.Unlock()
	select {
	case <-read.done:
		if read.err != nil {
			return healthUnavailable
		}
		return healthOK
	case <-ctx.Done():
		return healthUnavailable
	}
}

func (s *Server) healthGeneration() (generationRecord, snapshot.View) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastGeneration, s.snapshots.View()
}

func (s *Server) schedulerHealth() string {
	rec, _ := s.healthGeneration()
	return s.schedulerHealthFor(rec)
}

func (s *Server) schedulerHealthFor(rec generationRecord) string {
	if s.generations == nil || s.cfg == nil {
		return schedulerDisabled
	}
	switch {
	case rec.gen == 0:
		return schedulerStarting
	case rec.outcome == snapshot.OutcomeFailed:
		return schedulerFailing
	case rec.outcome == snapshot.OutcomePartial:
		return schedulerPartial
	case snapshotClockMs()-rec.doneAtMs > snapshot.MaxAgeIntervals*s.interval.Milliseconds():
		return schedulerStalled
	}
	return schedulerOK
}

// marketHealth is ok only when every configured tier's Snapshot is usable
// now, read through one View exactly as Recommendations read it; otherwise
// it names the first tier's snapshot.Reason.
func (s *Server) marketHealthFor(view snapshot.View) string {
	if s.cfg == nil || len(s.cfg.TradeHorizonMinutes) == 0 {
		return marketDisabled
	}
	for _, tier := range s.cfg.TradeHorizonMinutes {
		if _, err := view.Lookup(tier); err != nil {
			var unavailable *snapshot.UnavailableError
			if errors.As(err, &unavailable) {
				return string(unavailable.Reason)
			}
			return healthUnavailable
		}
	}
	return healthOK
}

// healthAdministrator reports whether the caller is a current administrator
// Browser. Any Authorization header rules the cookie out rather than
// conflicting with it (credentialConflictMiddleware exempts this path), so a
// Plugin request never sees administrator detail. A failed lookup is simply
// not an administrator: the public body is always safe to answer.
func (s *Server) healthAdministrator(ctx context.Context, r *http.Request) bool {
	if _, present, _ := authorizationHeader(r); present {
		return false
	}
	cookie, err := r.Cookie(browserSessionCookieName)
	if err != nil || cookie.Value == "" {
		return false
	}
	j := s.openJournal.Load()
	if j == nil {
		return false
	}
	// SCS still validates the presented session; this store is pinned to the
	// already-open pool so a health request cannot open or upgrade the file.
	sessions := newSessionManager(&sessionStore{journal: func() (*journal.Journal, error) { return j, nil }})
	loaded, err := sessions.Load(ctx, cookie.Value)
	if err != nil {
		return false
	}
	id := sessions.GetString(loaded, sessionValueUserID)
	if id == "" {
		return false
	}
	u, err := j.Sessions().LookupBrowserUser(ctx, auth.UserID(id), sessionTokenHash(sessions.Token(loaded)), nowMS())
	return err == nil && u != nil && isVerifiedActive(u) && u.Role == auth.RoleAdmin
}

func nonZeroMs(ms int64) *int64 {
	if ms == 0 {
		return nil
	}
	return &ms
}
