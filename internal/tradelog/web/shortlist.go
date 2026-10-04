package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

// LiveRemainingSummary is the caller-visible half of cmd/flip's
// liveRemaining: the trailing-4h buy-limit consumption per item, plus the
// count of GE offers currently open. Server never needs
// liveRemaining's committed-gold/remaining-gold/remaining-slots return
// values directly (Hooks.LiveRemaining returns those as its own first two
// results instead), only what's needed to reproduce /api/quote's own JSON
// shape.
type LiveRemainingSummary struct {
	RecentBuys map[int64]int64
	OpenOffers int
}

// Hooks is the fetch/evaluate pipeline surface Server needs but must not
// import directly -- see the package doc comment for why (avoiding an
// import cycle with cmd/flip, which is what implements this interface in
// production). A nil Hooks is a legal, deliberately degraded mode: the
// background scheduler never starts, and /api/quote always 503s.
type Hooks interface {
	// RunPipelineTiers runs ONE full fetch/prefilter pass and scores it at
	// every tier in tiers (trade-horizon deadlines in minutes), sized in
	// session mode against remainingGold/remainingSlots/recentBuys
	// (evaluate.AllocateLive), with the horizon-independent fetch half
	// shared across the tiers (see cmd/flip's fetchStage/scoreTiers).
	//
	// The result is keyed by tier and must contain an entry for every
	// requested tier. Each entry carries every evaluated item
	// (evaluate()-cleared or not -- kept so RefreshLiveBudget can
	// re-rank/re-size the passing subset later without re-fetching), the
	// ranked (Evaluation, Quote) picks that survived allocation AT THAT
	// TIER, and that tier's shared Market Snapshot, scored in the same
	// single model pass per item.
	RunPipelineTiers(ctx context.Context, remainingGold int64, remainingSlots int, recentBuys map[int64]int64, tiers []int) (map[int]TierScored, error)

	// LiveRemaining resolves the operator's real, current remaining
	// gold/slots from the GE offers currently open in the Account's
	// journal. It reads no server-local file: the Offer History File is
	// carried in once by a throwaway script, and live state arrives through
	// uploads. u is the server-owned journal pool already scoped to the
	// Account being served; implementations must borrow, not close, it, and
	// must not reach past it for another owner's Portfolio.
	LiveRemaining(ctx context.Context, u *journal.UserJournal) (remainingGold int64, remainingSlots int, summary LiveRemainingSummary, err error)

	// EvaluateItem resolves an item by name-or-id query string and runs
	// the SAME Evaluate() path `flip explain` uses, so
	// /api/quote's numbers always match what the CLI would say, priced at
	// the horizonMinutes tier. Returns (nil, nil) for a query that doesn't
	// resolve to a known item -- the 404 case, not an error.
	EvaluateItem(ctx context.Context, query string, horizonMinutes int) (*evaluate.Evaluation, error)
}

// TierScored is one trade-horizon tier's share of a single scored market
// snapshot: the whole evaluated set plus the picks that survived
// allocation, both priced at that tier's window, and the shared Market
// Snapshot they were derived from.
//
// Snapshot is scored under the global admission profile and holds no
// Account data; RunPipelineTick publishes every tier's Snapshot together
// (see Server.snapshots). A nil Snapshot for any requested tier makes the
// tick partial, and no tier of it is published -- the live shortlist above
// is unaffected either way.
type TierScored struct {
	Evaluated []evaluate.Evaluation
	Picks     []evaluate.Pick
	Snapshot  *snapshot.Snapshot
}

// parseHorizonQuery resolves the `horizon` query parameter to a configured
// trade-horizon tier in minutes. An absent parameter is a failure --
// /api/quote prices a single item on demand, and a quote priced under an
// unasked-for window is indistinguishable from a correct one at the call
// site, so there is no default to fall back to. A value that is not a
// configured tier ALWAYS fails -- it is never snapped to the nearest one,
// because the caller would then silently receive data priced under a
// window it did not ask for. This mirrors parseGoldQuery, which likewise
// never guesses.
func (s *Server) parseHorizonQuery(raw string) (int, bool) {
	if raw == "" {
		return 0, false
	}
	n, err := strconv.Atoi(raw)
	if err != nil || !s.cfg.HasTier(n) {
		return 0, false
	}
	return n, true
}

// horizonErrorMessage is the single 422 body both handlers use for a bad
// `horizon`, naming the tiers this server actually has -- drift between the
// plugin's compiled-in constants and the operator's config surfaces here
// rather than as a silently mispriced quote.
func (s *Server) horizonErrorMessage() string {
	return "horizon must be one of " + config.FormatTiers(s.cfg.TradeHorizonMinutes) + " (minutes)"
}

// pickWithEval is what Server keeps between scheduler ticks to support a
// budget-only refresh (RefreshLiveBudget): the full evaluated set, filtered
// down to the items that themselves cleared every evaluate() gate --
// exactly evaluate.Pick's own (Evaluation, Quote) pairing, kept under a
// distinct name so a future field added to Pick for allocation-only
// bookkeeping doesn't leak into this cache by accident.
type pickWithEval = evaluate.Pick

// shortlistItem is one row of the live shortlist's "items" array (the
// cached shape RunPipelineTick/refreshLiveBudget maintain -- see
// liveShortlistState -- for whichever future caller polls it):
// insta_buy/insta_sell are the wiki's own last-trade prices
// (Evaluation.LatestHigh/LatestLow), not the fitted buy/sell suggestion;
// last_buy_price/last_sell_price are the operator's own most recent offers
// for the item, pre-tax, from the offer ledger. full_qty/remaining_buy_limit
// mirror /api/quote's own fields of the same name: full_qty is the uncapped
// quote size (Eval.Best.Qty, before budget/slot/buy-limit capping down to
// Qty), remaining_buy_limit is the item's buy limit minus what's already
// been bought in the trailing 4h window.
type shortlistItem struct {
	ItemID            int64   `json:"item_id"`
	Name              string  `json:"name"`
	Buy               int     `json:"buy"`
	Sell              int     `json:"sell"`
	Qty               int     `json:"qty"`
	NetUnit           float64 `json:"net_unit"`
	EProfit           float64 `json:"e_profit"`
	Score             float64 `json:"score"`
	InstaBuy          *int64  `json:"insta_buy"`
	InstaSell         *int64  `json:"insta_sell"`
	LastBuyPrice      *int64  `json:"last_buy_price"`
	LastSellPrice     *int64  `json:"last_sell_price"`
	FullQty           *int64  `json:"full_qty"`
	RemainingBuyLimit int64   `json:"remaining_buy_limit"`
}

// liveShortlistState is what Server.liveShortlists caches per trade-horizon
// tier between scheduler ticks (RunPipelineTick/refreshLiveBudget): the
// tier's current scored set, plus the Recommendation/budget bookkeeping a future
// caller (the RuneLite plugin, once it can be authenticated -- see
// PolicyPlugin in policy.go) would need alongside it. RecommendationID/GeneratedAt are
// null until the scheduler's first tick lands (or forever, for a Server
// built with nil Hooks -- see Hooks's own doc comment) -- Items is always a
// non-nil (possibly empty) slice so a future JSON consumer never sees a
// null there.
type liveShortlistState struct {
	// RecommendationID is opaque identity: the integer the database allocated for the
	// `recommendations` row these scores were journaled under. It carries no time
	// meaning and must never be read as one -- generated_at is the time.
	RecommendationID *int64 `json:"run_id"`
	// GeneratedAt is when the scores in items were computed, in Unix
	// seconds. It is the only staleness signal on this response.
	GeneratedAt    *float64        `json:"generated_at"`
	Items          []shortlistItem `json:"items"`
	RemainingGold  *int64          `json:"remaining_gold"`
	RemainingSlots *int            `json:"remaining_slots"`
	OpenOffers     *int            `json:"open_offers"`
}

// serializeShortlist mirrors _serialize_shortlist: picks -> JSON-able
// rows, with last_buy_price/last_sell_price pulled from the offer ledger.
// recentBuys is the same trailing-4h buy-limit map LiveRemaining/handleQuote
// use, so remaining_buy_limit here matches /api/quote's own figure for the
// same item.
func serializeShortlist(picks []evaluate.Pick, offersRepo *journal.Offers, recentBuys map[int64]int64) ([]shortlistItem, error) {
	out := make([]shortlistItem, 0, len(picks))
	for _, p := range picks {
		var lastBuy, lastSell *int64
		if offersRepo != nil {
			var err error
			lastBuy, err = offersRepo.LastBuyPrice(p.Eval.Item.ID)
			if err != nil {
				return nil, err
			}
			lastSell, err = offersRepo.LastSellPrice(p.Eval.Item.ID)
			if err != nil {
				return nil, err
			}
		}
		var fullQty *int64
		if p.Eval.Best != nil {
			fq := int64(p.Eval.Best.Qty)
			fullQty = &fq
		}
		remainingBuyLimit := p.Eval.Item.Limit - recentBuys[p.Eval.Item.ID]
		if remainingBuyLimit < 0 {
			remainingBuyLimit = 0
		}
		out = append(out, shortlistItem{
			ItemID: p.Eval.Item.ID, Name: p.Eval.Item.Name,
			Buy: p.Quote.Buy, Sell: p.Quote.Sell, Qty: p.Quote.Qty,
			NetUnit: p.Quote.NetUnit, EProfit: p.Quote.EProfit(), Score: p.Quote.Score(),
			InstaBuy: p.Eval.LatestHigh, InstaSell: p.Eval.LatestLow,
			LastBuyPrice: lastBuy, LastSellPrice: lastSell,
			FullQty: fullQty, RemainingBuyLimit: remainingBuyLimit,
		})
	}
	return out, nil
}

// RefreshLiveBudget re-fits the last full pipeline's passing items against
// a FRESH remaining_gold/remaining_slots/recent_buys, without re-fetching
// or re-evaluating anything -- cheap enough to call the instant an offer
// is pushed or imported (POST /api/offers), instead of
// waiting for the next scheduler tick to notice a trade completed or an
// open offer committed more of the config-derived gold ceiling.
//
// A no-op before the scheduler's first tick has populated the cached
// passing set, and always a no-op when Server was built with nil Hooks.
// run_id/generated_at are deliberately left untouched -- the RuneLite
// plugin resets its skip pointer on a new run_id, and a budget-only
// refresh must not trigger that, since the item scores/prices are still
// from the last full pipeline evaluation and only qty/e_profit/score/remaining_*
// can have changed.
//
// Ordering against a concurrent RunPipelineTick is guarded, not assumed.
// A refresh reads the cached picks, then spends a LiveRemaining call and
// a serialize pass outside any lock; a tick that starts in that window
// republishes everything from a NEWER evaluated set. Without a guard the
// refresh could land last and pair the tick's fresh run_id/generated_at
// with items re-fitted from the PREVIOUS pipeline evaluation -- and since the
// plugin resets its skip pointer on a run_id change, it would reset onto
// stale rows. The window is not narrow: RunPipeline does a full wiki
// fetch inside a 300s tick, and the plugin pushes offers throughout.
//
// So the refresh captures tickGen up front and discards its own result if
// a tick has started since. refreshMu serializes refreshes against each
// other for the same reason, so the last one to run is the one whose
// LiveRemaining answer was freshest.
func (s *Server) refreshLiveBudget() {
	if s.hooks == nil {
		return
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()

	s.mu.Lock()
	passedByTier := make(map[int][]pickWithEval, len(s.liveShortlistPicks))
	total := 0
	for tier, p := range s.liveShortlistPicks {
		passedByTier[tier] = p
		total += len(p)
	}
	startGen := s.tickGen
	s.mu.Unlock()
	if total == 0 {
		return
	}

	// Not the request context: a budget refresh is triggered by a write
	// that has already landed, and must finish even if the client that
	// triggered it hangs up. Bounded so a wedged Hooks call can't pin
	// refreshMu forever.
	ctx, cancel := context.WithTimeout(context.Background(), budgetRefreshTimeout)
	defer cancel()
	j, err := s.journalHandle()
	if err != nil {
		s.logger.Printf("flip web: open journal during budget refresh: %v", err)
		return
	}
	remainingGold, remainingSlots, summary, err := s.hooks.LiveRemaining(ctx, j)
	if err != nil {
		s.logger.Printf("flip web: live-remaining lookup failed during budget refresh: %v", err)
		return
	}

	offersRepo := j.Offers()

	// EVERY tier is re-allocated, not just the default one: each tier has
	// its own cached passing set and its own answer to "what fits in what
	// is left", and a plugin polling a non-default tier must not be served
	// sizes computed against a budget two offers ago.
	itemsByTier := make(map[int][]shortlistItem, len(passedByTier))
	for tier, passed := range passedByTier {
		tierCfg, err := s.cfg.TierConfig(tier)
		if err != nil {
			s.logger.Printf("flip web: budget refresh for tier %d: %v", tier, err)
			return
		}
		evals := make([]evaluate.Evaluation, len(passed))
		for i, p := range passed {
			evals[i] = p.Eval
		}
		picks := evaluate.AllocateLive(evals, tierCfg, evaluate.ConfigProfile(tierCfg), remainingGold, remainingSlots, summary.RecentBuys)
		items, err := serializeShortlist(picks, offersRepo, summary.RecentBuys)
		if err != nil {
			s.logger.Printf("flip web: serialize shortlist during budget refresh: %v", err)
			return
		}
		itemsByTier[tier] = items
	}

	openOffers := summary.OpenOffers
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tickGen != startGen {
		// A full tick started while this refresh was computing; its state
		// is strictly fresher than ours, so drop this result rather than
		// half-overwrite it.
		return
	}
	for tier, items := range itemsByTier {
		st := s.liveShortlists[tier]
		st.Items = items
		st.RemainingGold = &remainingGold
		st.RemainingSlots = &remainingSlots
		st.OpenOffers = &openOffers
		s.liveShortlists[tier] = st
	}
}

// RunPipelineTick runs one full fetch/evaluate pass and republishes the
// live shortlist -- the scheduler's own unit of work (see StartScheduler),
// exported so a caller (cmd/flip, or a test) can drive a tick directly
// without waiting on the interval timer.
//
// Claims a tickGen up front, which both invalidates any budget refresh
// already in flight (see refreshLiveBudget) and lets this tick detect that
// a LATER tick overtook it, in which case it discards its own result
// rather than publishing an older evaluated set over a newer one.
func (s *Server) RunPipelineTick(ctx context.Context) error {
	if s.hooks == nil {
		return nil
	}
	s.mu.Lock()
	s.tickGen++
	startGen := s.tickGen
	s.mu.Unlock()

	j, err := s.journalHandle()
	if err != nil {
		s.snapshots.Fail(startGen, err)
		return err
	}
	remainingGold, remainingSlots, summary, err := s.hooks.LiveRemaining(ctx, j)
	if err != nil {
		s.snapshots.Fail(startGen, err)
		return err
	}

	tiers := s.cfg.TradeHorizonMinutes
	scored, err := s.hooks.RunPipelineTiers(ctx, remainingGold, remainingSlots, summary.RecentBuys, tiers)
	if err != nil {
		s.snapshots.Fail(startGen, err)
		return err
	}
	s.publishSnapshots(startGen, tiers, scored)

	offersRepo := j.Offers()
	itemsByTier := make(map[int][]shortlistItem, len(tiers))
	passedByTier := make(map[int][]pickWithEval, len(tiers))
	for _, tier := range tiers {
		ts, ok := scored[tier]
		if !ok {
			return fmt.Errorf("pipeline returned no result for trade-horizon tier %d", tier)
		}
		items, err := serializeShortlist(ts.Picks, offersRepo, summary.RecentBuys)
		if err != nil {
			return err
		}
		itemsByTier[tier] = items
		var passed []evaluate.Pick
		for _, e := range ts.Evaluated {
			if e.Rejected() == nil {
				passed = append(passed, evaluate.Pick{Eval: e})
			}
		}
		passedByTier[tier] = passed
	}
	generatedAt := clock.Now()
	tickMS := int64(generatedAt * 1000)
	openOffers := summary.OpenOffers

	// One `recommendations` row per tier, and every one of them at the SAME
	// created_at_ms -- this tick's moment. That used to be impossible: Recommendation
	// ids were unix seconds and doubled as the primary key, so four tiers
	// scored off one snapshot had to be nudged to four different seconds to
	// avoid colliding, which made their stored "time" a small lie. Database-
	// allocated identity separates them now, so the tick can record what
	// actually happened: one snapshot, four scorings, one timestamp.
	//
	// Journaling therefore happens BEFORE publication, because the id a
	// caller is handed is the one the database chose. A tier whose journal
	// write fails still publishes, with a nil legacy run_id (see journalScoreRun),
	// so the operator's shortlist is still never held up by, or lost to, a
	// journal failure.
	//
	// The staleness guard is checked twice around that write, and neither
	// check holds mu across it (RecordRecommendation is a SQLite write, and mu must
	// never guard a slow call -- see the Server doc comment). The first
	// check is what keeps a tick that was overtaken during its own fetch --
	// the case this race actually takes -- from journaling an evaluated set
	// nobody will trade from. A tick overtaken during the write itself does
	// leave its rows behind; they are a true record of scores it really
	// computed, and the alternative is holding the lock across a write.
	s.mu.Lock()
	superseded := s.tickGen != startGen
	s.mu.Unlock()
	if superseded {
		return nil
	}

	runIDByTier := make(map[int]*int64, len(tiers))
	for _, tier := range tiers {
		runIDByTier[tier] = s.journalScoreRun(j, tickMS, tier, passedByTier[tier])
	}

	s.mu.Lock()
	if s.tickGen != startGen {
		// A newer tick started while this one was journaling; its evaluated
		// set supersedes ours, so don't publish stale scores over it.
		s.mu.Unlock()
		return nil
	}
	// Every tier is published under the one lock, so a request can never
	// read one tier from this tick and another from the last.
	s.liveShortlistPicks = passedByTier
	s.liveShortlists = make(map[int]liveShortlistState, len(tiers))
	for _, tier := range tiers {
		s.liveShortlists[tier] = liveShortlistState{
			RecommendationID: runIDByTier[tier], GeneratedAt: &generatedAt, Items: itemsByTier[tier],
			RemainingGold: &remainingGold, RemainingSlots: &remainingSlots, OpenOffers: &openOffers,
		}
	}
	s.mu.Unlock()
	return nil
}

// publishSnapshots publishes this tick's shared Market Snapshots, every
// configured tier as one generation numbered by the tick's own tickGen
// claim. The Store, not tickGen's superseded checks, decides whether it
// lands: a tick whose generation is not newer than the published one (a
// later tick already published or failed) is discarded there. A tier with
// no Snapshot makes the tick partial (snapshot.Store.Publish). The
// snapshots are published before any journaling: they are market data,
// owned by no Account, and the live shortlist's journal writes below have
// no bearing on them.
func (s *Server) publishSnapshots(gen uint64, tiers []int, scored map[int]TierScored) {
	snaps := make([]*snapshot.Snapshot, len(tiers))
	for i, tier := range tiers {
		snaps[i] = scored[tier].Snapshot
	}
	s.snapshots.Publish(gen, snaps)
}

// journalScoreRun records this tick's SCORE -- not the size any particular
// caller's allocation would give it -- as one journal.db `recommendations` row plus one
// `suggestions` row per item in passed (every item that cleared every
// evaluate() gate this tick). The allocated Recommendation id is what RunPipelineTick
// then publishes as s.liveShortlist.RecommendationID.
//
// This deliberately runs BEFORE allocation ever touches the evaluated set.
// evaluate.AllocateLive sizes qty against ONE caller's remaining gold/slots,
// and a single score evaluation is meant to answer many callers, each polling with
// its own gold figure -- there is no single "the size" a tick could
// journal, only a score. So every row here is built from p.Eval.Best: the
// buy-limit-bound
// but budget-UNCAPPED best Quote evaluate() itself picked for the item --
// the same quantity /api/quote calls "full_qty" before CapQuoteToBudget
// ever touches it -- never from an allocated Pick.Quote. These rows retain
// the journal.Suggestion field meanings of historical CLI Recommendations; their
// source Quote stays budget-uncapped.
//
// Callers must invoke this with mu already released -- RecordRecommendation is a
// SQLite write, and mu never guards a slow call in this package.
//
// It RETURNS the Recommendation id the database allocated, because under the owned
// schema a Recommendation's identity is not something a caller can compute. That
// inverts the old order: the tick used to publish a clock-derived id and
// journal it afterwards. A failure here is still logged and swallowed, and
// the tick still publishes -- with a nil legacy run_id, which the shortlist shape
// already allows (it is nil before the first tick) and which the plugin
// already treats as "no decisions to report against yet". A lost journal
// row costs the improvement loop one data point, never the operator's own
// advice.
func (s *Server) journalScoreRun(u *journal.UserJournal, createdAtMs int64, tier int, passed []evaluate.Pick) *int64 {
	if len(passed) == 0 {
		return nil
	}
	// The Recommendation's config_json must record the tier these rows were priced
	// under, not the server's default tier -- `flip grade` reads
	// horizon_hours out of config_json for decision calibration, and a
	// four-tier tick would otherwise stamp four different scorings with one
	// window.
	tierCfg, err := s.cfg.TierConfig(tier)
	if err != nil {
		s.logger.Printf("flip web: journal scheduler tick tier=%d: %v", tier, err)
		return nil
	}
	rows := make([]journal.Suggestion, 0, len(passed))
	for _, p := range passed {
		b := p.Eval.Best
		if b == nil {
			// Every item in passed cleared every evaluate() check,
			// including positive_net's own "best != nil" requirement, so
			// this is unreachable in practice. Skip defensively rather than
			// journal a nonsensical zero-value row.
			continue
		}
		sw := tierCfg.SellWindowHours
		pBuyLCB := b.PBuy.LCB()
		pSellLCB := b.RT.Est.LCB()
		essBuy := b.PBuy.NEff
		essSell := b.RT.Est.NEff
		rows = append(rows, journal.Suggestion{
			ItemID: p.Eval.Item.ID, Name: p.Eval.Item.Name,
			BuyPrice: int64(b.Buy), SellPrice: int64(b.Sell), Qty: int64(b.Qty),
			NetUnit: b.NetUnit, EProfit: b.EProfit(),
			PBuy: b.PBuy.P, PSell: b.RT.Est.P,
			PBuyLCB: &pBuyLCB, PSellLCB: &pSellLCB,
			EssBuy: &essBuy, EssSell: &essSell,
			Q: b.Q, HorizonHours: tierCfg.HorizonHours,
			SellWindowHours: &sw, ExpectedHoldH: b.RT.HoldH,
			ExpectedBuyWaitH: b.BuyWaitH,
		})
	}
	if len(rows) == 0 {
		return nil
	}

	runID, err := u.RecordRecommendation(journal.RecommendationRecord{
		CreatedAtMs: createdAtMs,
		// The scheduler scores from a snapshot it took itself, and here the
		// request time and that snapshot are the same moment -- so both
		// stamps are real, rather than one being inferred from the other.
		ScoreGeneratedAtMs: &createdAtMs,
		Source:             journal.SourceRecommendation,
		GitSHA:             s.gitSHA,
		Semantics:          s.semantics,
		Config:             config.ToJSONMap(tierCfg),
	}, rows)
	if err != nil {
		s.logger.Printf("flip web: journal scheduler tick tier=%d: %v", tier, err)
		return nil
	}
	return &runID
}

// -- GET /api/quote/{item_id} -----------------------------------------------

// @Summary      Evaluate a single item on demand
// @Description  item_id must be numeric per the handler's own pre-check, but is resolved downstream as a general name-or-id query by EvaluateItem.
// @Tags         shortlist
// @Produce      json
// @Param        item_id  path      int  true   "Item id"
// @Param        horizon  query     int  true   "Trade-horizon tier in minutes, covering both legs (config's trade_horizon_minutes; shipped list 30, 60, 240, 480). Required -- never defaulted, so a caller can never receive numbers priced under a window it did not ask for." Enums(30, 60, 240, 480)
// @Success      200  {object}  QuoteDoc
// @Failure      404  {object}  ErrorDetail  "unknown item id"
// @Failure      422  {object}  ErrorDetail
// @Failure      500  {object}  ErrorDetail
// @Failure      503  {object}  ErrorDetail  "no evaluate() pipeline available"
// @Router       /api/quote/{item_id} [get]
func (s *Server) handleQuote(w http.ResponseWriter, r *http.Request) {
	if s.hooks == nil {
		writeError(w, http.StatusServiceUnavailable, "Server started without a config; no evaluate() pipeline available")
		return
	}
	if _, ok := parseIntPathParam(r, "item_id"); !ok {
		writeError(w, http.StatusUnprocessableEntity, "item_id must be an integer")
		return
	}
	tier, ok := s.parseHorizonQuery(r.URL.Query().Get("horizon"))
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, s.horizonErrorMessage())
		return
	}
	ctx := r.Context()
	ev, err := s.hooks.EvaluateItem(ctx, r.PathValue("item_id"), tier)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if ev == nil {
		writeError(w, http.StatusNotFound, "Unknown item id: "+r.PathValue("item_id"))
		return
	}

	j, err := s.journalHandle()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	remainingGold, remainingSlots, summary, err := s.hooks.LiveRemaining(ctx, j)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	remainingBuyLimit := ev.Item.Limit - summary.RecentBuys[ev.Item.ID]
	if remainingBuyLimit < 0 {
		remainingBuyLimit = 0
	}

	b := ev.Best
	var buy, sell *int64
	var netUnit *float64
	var fullQty, qty *int64
	var eProfit, score *float64
	var liveCapped bool

	if b == nil {
		// qty/e_profit/score/full_qty all stay null: no priced plan at all.
	} else if remainingSlots <= 0 {
		fq := int64(b.Qty)
		fullQty = &fq
		zero64, zeroF := int64(0), 0.0
		qty, eProfit, score = &zero64, &zeroF, &zeroF
		liveCapped = true
	} else {
		fq := int64(b.Qty)
		fullQty = &fq
		tierCfg, err := s.cfg.TierConfig(tier)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, s.horizonErrorMessage())
			return
		}
		capped := evaluate.CapQuoteToBudget(*ev, *b, remainingGold, evaluate.ConfigProfile(tierCfg), &remainingBuyLimit)
		if capped == nil {
			zero64, zeroF := int64(0), 0.0
			qty, eProfit, score = &zero64, &zeroF, &zeroF
		} else {
			q, ep, sc := int64(capped.Qty), capped.EProfit(), capped.Score()
			qty, eProfit, score = &q, &ep, &sc
		}
		liveCapped = *qty != fq
	}
	if b != nil {
		bb, ss, nn := int64(b.Buy), int64(b.Sell), b.NetUnit
		buy, sell, netUnit = &bb, &ss, &nn
	}

	offersRepo := j.Offers()
	lastBuy, err1 := offersRepo.LastBuyPrice(ev.Item.ID)
	lastSell, err2 := offersRepo.LastSellPrice(ev.Item.ID)
	if err1 != nil {
		writeError(w, http.StatusInternalServerError, err1.Error())
		return
	}
	if err2 != nil {
		writeError(w, http.StatusInternalServerError, err2.Error())
		return
	}

	openOffers := summary.OpenOffers

	writeJSON(w, http.StatusOK, map[string]any{
		"item_id":             ev.Item.ID,
		"name":                ev.Item.Name,
		"buy":                 buy,
		"sell":                sell,
		"qty":                 qty,
		"net_unit":            netUnit,
		"e_profit":            eProfit,
		"score":               score,
		"full_qty":            fullQty,
		"live_capped":         liveCapped,
		"rejected":            ev.Rejected(),
		"insta_buy":           ev.LatestHigh,
		"insta_sell":          ev.LatestLow,
		"last_buy_price":      lastBuy,
		"last_sell_price":     lastSell,
		"remaining_gold":      remainingGold,
		"remaining_slots":     remainingSlots,
		"open_offers":         openOffers,
		"remaining_buy_limit": remainingBuyLimit,
	})
}

// -- background scheduler ---------------------------------------------------

// LiveShortlistIntervalSeconds is how often the background scheduler
// reruns the full fetch/evaluate pipeline that backs the live shortlist
// cache (liveShortlistState). `flip collect`'s own cadence is the
// freshness ceiling for market.db, so
// matching it here means the shortlist's ITEM SCORES never refresh faster
// than their own data can move. This does NOT throttle remaining_gold/
// remaining_slots/recent_buys -- those are cheap (no wiki fetch) and are
// re-resolved and reapplied to the last evaluated item set immediately on
// every offer push or import (RefreshLiveBudget), not just on this tick.
const LiveShortlistIntervalSeconds = 300

// snapshotClockMs is the clock Market Snapshot freshness is judged by, in
// Unix milliseconds: clock.Now, the same FLIP_NOW-controlled clock every
// other scheduler time comes from.
func snapshotClockMs() int64 { return int64(clock.Now() * 1000) }

// budgetRefreshTimeout bounds one refreshLiveBudget pass. The work behind
// it is meant to be cheap -- a LiveRemaining lookup and a re-fit of an
// already-evaluated set, no wiki fetch -- so this is a stuck-call
// backstop, not a deadline anything healthy should approach. It exists
// because refreshLiveBudget holds refreshMu for its whole body: without a
// bound, one wedged call would block every later offer push's refresh
// behind it indefinitely.
const budgetRefreshTimeout = 30 * time.Second

// StartScheduler launches the background tick loop and returns a stop
// function the caller must invoke on shutdown; calling it more than once
// without stopping the previous loop leaks a goroutine. With Hooks the loop
// runs the loopback adapter's legacy RunPipelineTick; otherwise, with a
// Market, it runs the production RunMarketTick, which publishes shared
// Market Snapshots and touches no journal. With neither it is a no-op.
func (s *Server) StartScheduler(ctx context.Context) (stop func()) {
	tick := s.RunPipelineTick
	if s.hooks == nil {
		if s.market == nil {
			return func() {}
		}
		tick = s.RunMarketTick
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.schedulerLoop(ctx, tick)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (s *Server) schedulerLoop(ctx context.Context, tick func(context.Context) error) {
	ticker := time.NewTicker(LiveShortlistIntervalSeconds * time.Second)
	defer ticker.Stop()
	for {
		if err := tick(ctx); err != nil && ctx.Err() == nil {
			// A failed tick (wiki API hiccup, etc) must not kill the loop --
			// the next tick tries again. Until then the snapshots answer
			// unavailable, and the legacy live shortlist keeps serving its
			// last good cache.
			s.logger.Printf("flip web: scheduler tick failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
