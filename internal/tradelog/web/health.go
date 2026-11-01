package web

// health.go answers GET /health for operators and uptime monitors. A probe
// reads only state the server already holds -- the open journal pool, the
// scheduler's last tick and the published Market Snapshots -- so a monitor
// polling it can never fetch the market, score, write, or open journal.db.

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

const healthPath = "/health"

// healthJournalTimeout bounds the journal read. A locked or wedged journal
// must answer the monitor as unhealthy, not hold its connection open.
const healthJournalTimeout = time.Second

const (
	healthOK          = "ok"
	healthUnavailable = "unavailable"
)

// Scheduler states in the administrator detail. Only schedulerOK is ready.
const (
	schedulerOK       = "ok"
	schedulerDisabled = "disabled" // no Market or configuration: nothing ever ticks
	schedulerStarting = "starting" // no tick has completed since startup
	schedulerFailing  = "failing"  // the newest tick failed before scoring
	schedulerStalled  = "stalled"  // the newest tick completed too long ago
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

// tickRecord is the newest completed scheduler tick. The score times survive
// a later failed tick, so an administrator still sees when the market was
// last scored.
type tickRecord struct {
	gen           uint64
	doneAtMs      int64
	startedAtMs   int64
	completedAtMs int64
	failed        bool
	scoredAtMs    int64
	observedAtMs  int64
}

// recordTick notes installed generation g's outcome unless a newer
// generation's install already did.
func (s *Server) recordTick(g snapshot.Generation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g.Number <= s.lastTick.gen {
		return
	}
	rec := s.lastTick
	rec.gen, rec.doneAtMs, rec.failed = g.Number, snapshotClockMs(), g.Err != nil
	rec.startedAtMs, rec.completedAtMs = g.StartedAtMs, g.CompletedAtMs
	if g.Err == nil {
		rec.observedAtMs = 0
		for _, snap := range g.Snapshots {
			if snap == nil {
				continue
			}
			rec.scoredAtMs = max(rec.scoredAtMs, snap.GeneratedAtMs())
			rec.observedAtMs = max(rec.observedAtMs, snap.LatestObservedAtMs())
		}
	}
	s.lastTick = rec
}

// @Summary      Report server health
// @Description  Public and read-only. Anyone receives http and db; admin appears only for a verified, active Browser session whose Account currently holds the administrator role, reread on every probe. A pending or non-administrator Browser, an anonymous caller, and any request carrying an Authorization header (even beside an administrator cookie) receive the public body. db is ok only when the server's already-open journal answers a read at this build's schema version within one second; a journal the server has not opened, or one that is locked, slow or unusable, is unavailable. The status is 503 when the journal is unavailable, when the scheduler has not completed a tick within two Market Snapshot intervals (or its newest tick failed, or none has completed since startup), or when any configured tier's Market Snapshot is unusable by the same rule Recommendations apply; the public body does not say which. Unconfigured mail never changes the status. The probe never fetches the market, scores, writes or opens a database file. Times are Unix milliseconds, null when unknown; tick_started_at_ms and tick_completed_at_ms use wall time to measure the newest completed cycle, including a cache-served one. Any query parameter or body is 422. Every response is Cache-Control: no-store.
// @Tags         health
// @Produce      json
// @Success      200  {object}  HealthDoc
// @Failure      422  {object}  errorBody
// @Failure      503  {object}  HealthDoc  "the journal, scheduler or Market Snapshots are unhealthy; an administrator's admin detail names which"
// @Router       /health [get]
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if rejectQueryAndBody(w, r, "GET /health") {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), healthJournalTimeout)
	defer cancel()
	resp := healthResponse{HTTP: healthOK, DB: s.journalHealth(ctx)}
	scheduler, market := s.schedulerHealth(), s.marketHealth()
	ready := resp.DB == healthOK && scheduler == schedulerOK && market == healthOK
	if s.healthAdministrator(ctx, r) {
		s.mu.Lock()
		rec := s.lastTick
		s.mu.Unlock()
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

func (s *Server) schedulerHealth() string {
	if s.market == nil || s.cfg == nil {
		return schedulerDisabled
	}
	s.mu.Lock()
	rec := s.lastTick
	s.mu.Unlock()
	switch {
	case rec.gen == 0:
		return schedulerStarting
	case rec.failed:
		return schedulerFailing
	case snapshotClockMs()-rec.doneAtMs > snapshot.MaxAgeIntervals*s.interval.Milliseconds():
		return schedulerStalled
	}
	return schedulerOK
}

// marketHealth is ok only when every configured tier's Snapshot is usable
// now, read through one View exactly as Recommendations read it; otherwise
// it names the first tier's snapshot.Reason.
func (s *Server) marketHealth() string {
	if s.cfg == nil || len(s.cfg.TradeHorizonMinutes) == 0 {
		return marketDisabled
	}
	view := s.snapshots.View()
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
	u, err := j.Accounts().LookupUserContext(ctx, auth.UserID(id))
	return err == nil && u != nil && isVerifiedActive(u) && u.Role == auth.RoleAdmin
}

func nonZeroMs(ms int64) *int64 {
	if ms == 0 {
		return nil
	}
	return &ms
}
