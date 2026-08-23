package web

import (
	"context"
	"net/http"
	"time"

	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/tradelog/offers"
)

// LiveRemainingSummary is the caller-visible half of cmd/flip's
// liveRemaining: the trailing-4h buy-limit consumption per item, plus the
// count of GE offers currently open. Server never needs
// liveRemaining's committed-gold/remaining-gold/remaining-slots return
// values directly (Hooks.LiveRemaining returns those as its own first two
// results instead), only what's needed to reproduce
// /api/quote's/live-shortlist's own JSON shape.
type LiveRemainingSummary struct {
	RecentBuys map[int64]int64
	OpenOffers int
}

// Hooks is the fetch/evaluate pipeline surface Server needs but must not
// import directly -- see the package doc comment for why (avoiding an
// import cycle with cmd/flip, which is what implements this interface in
// production). A nil Hooks is a legal, deliberately degraded mode: the
// live-shortlist scheduler never starts, /api/live-shortlist forever
// answers its pre-first-tick shape, and /api/quote always 503s.
type Hooks interface {
	// RunPipeline runs the full fetch/prefilter/evaluate pass, sized in
	// session mode against remainingGold/remainingSlots/recentBuys
	// (evaluate.AllocateLive) -- the same pipeline `flip run --live` and
	// this package's background scheduler both use. Returns every
	// evaluated item (evaluate()-cleared or not -- kept so RefreshLiveBudget
	// can re-rank/re-size the passing subset later without re-fetching) and
	// the ranked (Evaluation, Quote) picks that survived allocation.
	RunPipeline(ctx context.Context, remainingGold int64, remainingSlots int, recentBuys map[int64]int64) (evaluated []evaluate.Evaluation, picks []evaluate.Pick, err error)

	// LiveRemaining resolves the operator's real, current remaining
	// gold/slots from GE offers currently open (per the RuneLite plugin's
	// own offer history), re-importing that history first so the answer
	// reflects the client's live state, not a stale snapshot.
	LiveRemaining(ctx context.Context) (remainingGold int64, remainingSlots int, summary LiveRemainingSummary, err error)

	// EvaluateItem resolves an item by name-or-id query string and runs
	// the SAME Evaluate() path `flip explain`/`flip run` use, so
	// /api/quote's numbers always match what the CLI would say. Returns
	// (nil, nil) for a query that doesn't resolve to a known item -- the
	// 404 case, not an error.
	EvaluateItem(ctx context.Context, query string) (*evaluate.Evaluation, error)
}

// pickWithEval is what Server keeps between scheduler ticks to support a
// budget-only refresh (RefreshLiveBudget): the full evaluated set, filtered
// down to the items that themselves cleared every evaluate() gate --
// exactly evaluate.Pick's own (Evaluation, Quote) pairing, kept under a
// distinct name so a future field added to Pick for allocation-only
// bookkeeping doesn't leak into this cache by accident.
type pickWithEval = evaluate.Pick

// shortlistItem is one row of GET /api/live-shortlist's "items" array:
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

// liveShortlistState is GET /api/live-shortlist's full response shape.
// RunID/GeneratedAt/RemainingGold/RemainingSlots/OpenOffers are all null
// until the scheduler's first tick lands (or forever, for a Server built
// with nil Hooks) -- Items is always a non-nil (possibly empty) slice so
// the SPA/RuneLite plugin never sees a JSON null there.
type liveShortlistState struct {
	RunID          *int64          `json:"run_id"`
	GeneratedAt    *float64        `json:"generated_at"`
	Items          []shortlistItem `json:"items"`
	RemainingGold  *int64          `json:"remaining_gold"`
	RemainingSlots *int            `json:"remaining_slots"`
	OpenOffers     *int            `json:"open_offers"`
}

// resolveRemainingGold is the live/web path's remaining_gold: the plugin's
// last-reported REAL inventory coin count if one has ever landed (POST
// /api/gold), else the config-derived figure Hooks.LiveRemaining computed.
// The live figure REPLACES rather than further reduces the config-derived
// one -- an open buy offer already deducts its cost from the inventory the
// instant it's placed, so double-subtracting committed gold on top of the
// plugin's own report would double-count it.
//
// KNOWN LIMITATION: liveGold has no expiry, so once any report has landed
// the config figure never comes back for the life of the process. Log out,
// close RuneLite, or crash the plugin and the server keeps sizing every
// quote against a frozen number.
//
// This is left as-is deliberately, because no server-side fix is safe on
// its own. The plugin reports gold only from onItemContainerChanged, and
// only when the count actually moved (FlipCopilotPlugin.lastReportedGold),
// so there is no heartbeat: an operator who is logged in but not trading
// legitimately sends nothing for hours, and any TTL short enough to catch
// a logout would also discard their still-correct figure. Worse,
// lastReportedGold is not reset on logout, so even a re-login does not
// re-push if the count is unchanged. Fixing this properly means giving the
// plugin a gold heartbeat (or a logout signal) FIRST; a TTL added here
// before that lands would trade a stale number for a wrong one.
func (s *Server) resolveRemainingGold(configRemainingGold int64) int64 {
	s.mu.Lock()
	live := s.liveGold
	s.mu.Unlock()
	if live != nil {
		return *live
	}
	return configRemainingGold
}

// serializeShortlist mirrors _serialize_shortlist: picks -> JSON-able
// rows, with last_buy_price/last_sell_price pulled from the offer ledger.
// recentBuys is the same trailing-4h buy-limit map LiveRemaining/handleQuote
// use, so remaining_buy_limit here matches /api/quote's own figure for the
// same item.
func serializeShortlist(picks []evaluate.Pick, store *offers.OfferStore, recentBuys map[int64]int64) ([]shortlistItem, error) {
	out := make([]shortlistItem, 0, len(picks))
	for _, p := range picks {
		var lastBuy, lastSell *int64
		if store != nil {
			var err error
			lastBuy, err = store.LastBuyPrice(p.Eval.Item.ID)
			if err != nil {
				return nil, err
			}
			lastSell, err = store.LastSellPrice(p.Eval.Item.ID)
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
// is pushed or imported (POST /api/offers, POST /api/gold, POST
// /api/import), instead of waiting for the next scheduler tick to notice a
// trade completed or the operator's gold moved.
//
// A no-op before the scheduler's first tick has populated the cached
// passing set, and always a no-op when Server was built with nil Hooks.
// run_id/generated_at are deliberately left untouched -- the RuneLite
// plugin resets its skip pointer on a new run_id, and a budget-only
// refresh must not trigger that, since the item scores/prices are still
// from the last full pipeline run and only qty/e_profit/score/remaining_*
// can have changed.
//
// Ordering against a concurrent RunPipelineTick is guarded, not assumed.
// A refresh reads the cached picks, then spends a LiveRemaining call and
// a serialize pass outside any lock; a tick that starts in that window
// republishes everything from a NEWER evaluated set. Without a guard the
// refresh could land last and pair the tick's fresh run_id/generated_at
// with items re-fitted from the PREVIOUS pipeline run -- and since the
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
	passed := s.liveShortlistPicks
	startGen := s.tickGen
	s.mu.Unlock()
	if len(passed) == 0 {
		return
	}

	// Not the request context: a budget refresh is triggered by a write
	// that has already landed, and must finish even if the client that
	// triggered it hangs up. Bounded so a wedged Hooks call can't pin
	// refreshMu forever.
	ctx, cancel := context.WithTimeout(context.Background(), budgetRefreshTimeout)
	defer cancel()
	remainingGold, remainingSlots, summary, err := s.hooks.LiveRemaining(ctx)
	if err != nil {
		s.logger.Printf("flip web: live-remaining lookup failed during budget refresh: %v", err)
		return
	}
	remainingGold = s.resolveRemainingGold(remainingGold)

	evals := make([]evaluate.Evaluation, len(passed))
	for i, p := range passed {
		evals[i] = p.Eval
	}
	picks := evaluate.AllocateLive(evals, s.cfg, remainingGold, remainingSlots, summary.RecentBuys)

	store, err := offers.NewOfferStore(s.journalPath)
	if err != nil {
		s.logger.Printf("flip web: open offer store during budget refresh: %v", err)
		return
	}
	items, err := serializeShortlist(picks, store, summary.RecentBuys)
	store.Close()
	if err != nil {
		s.logger.Printf("flip web: serialize shortlist during budget refresh: %v", err)
		return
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
	s.liveShortlist.Items = items
	s.liveShortlist.RemainingGold = &remainingGold
	s.liveShortlist.RemainingSlots = &remainingSlots
	s.liveShortlist.OpenOffers = &openOffers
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

	remainingGold, remainingSlots, summary, err := s.hooks.LiveRemaining(ctx)
	if err != nil {
		return err
	}
	remainingGold = s.resolveRemainingGold(remainingGold)

	evaluated, picks, err := s.hooks.RunPipeline(ctx, remainingGold, remainingSlots, summary.RecentBuys)
	if err != nil {
		return err
	}

	store, err := offers.NewOfferStore(s.journalPath)
	if err != nil {
		return err
	}
	items, err := serializeShortlist(picks, store, summary.RecentBuys)
	store.Close()
	if err != nil {
		return err
	}

	var passed []evaluate.Pick
	for _, e := range evaluated {
		if e.Rejected() == nil {
			passed = append(passed, evaluate.Pick{Eval: e})
		}
	}

	runID := int64(clock.Now())
	generatedAt := clock.Now()
	openOffers := summary.OpenOffers

	s.mu.Lock()
	if s.tickGen != startGen {
		// A newer tick started while this one was fetching; its evaluated
		// set supersedes ours, so don't publish stale scores over it -- and,
		// by the same logic, don't journal it either: journalScoreRun below
		// only ever runs for a tick that actually reaches publication, so a
		// superseded tick's evaluated set never reaches journal.db at all.
		s.mu.Unlock()
		return nil
	}
	s.liveShortlistPicks = passed
	s.liveShortlist = liveShortlistState{
		RunID: &runID, GeneratedAt: &generatedAt, Items: items,
		RemainingGold: &remainingGold, RemainingSlots: &remainingSlots, OpenOffers: &openOffers,
	}
	s.mu.Unlock()

	// Journal AFTER publishing and with mu already released: RecordRun is a
	// SQLite write, and mu must never guard a slow call (see the Server doc
	// comment). Publishing first means the operator's shortlist is never
	// held up by, or lost to, a journal failure -- see journalScoreRun's own
	// doc comment for why a failure here is logged and swallowed rather than
	// surfaced.
	s.journalScoreRun(runID, passed)
	return nil
}

// journalScoreRun records this tick's SCORE -- not the size any particular
// caller's allocation would give it -- as one journal.db `runs` row (keyed
// by runID, the SAME id RunPipelineTick just published as
// s.liveShortlist.RunID) plus one `suggestions` row per item in passed
// (every item that cleared every evaluate() gate this tick).
//
// This deliberately runs BEFORE allocation ever touches the evaluated set.
// evaluate.AllocateLive sizes qty against ONE caller's remaining gold/slots,
// and since GET /api/recommendations exists, the SAME score run now answers
// many requests, each from a different plugin poll with its own gold
// figure -- there is no single "the size" a tick could journal, only a
// score. So every row here is built from p.Eval.Best: the buy-limit-bound
// but budget-UNCAPPED best Quote evaluate() itself picked for the item --
// the same quantity /api/quote calls "full_qty" before CapQuoteToBudget
// ever touches it -- never from an allocated Pick.Quote. This mirrors what
// `flip run` journals (journal.Suggestion, cmd/flip/run.go) field for
// field; only the source Quote differs, because `flip run`'s own picks are
// already sized against ITS one gold figure with nothing else to reconcile
// against.
//
// Callers must invoke this with mu already released -- journal.Open +
// RecordRun is a SQLite write, and mu never guards a slow call in this
// package. A failure here is logged and swallowed: by the time this runs,
// RunPipelineTick has already published the shortlist the operator trades
// from, so a lost journal row costs the improvement loop one data point,
// never the operator's own advice.
func (s *Server) journalScoreRun(runID int64, passed []evaluate.Pick) {
	if len(passed) == 0 {
		return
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
		sw := s.cfg.SellWindowHours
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
			Q: b.Q, HorizonHours: s.cfg.HorizonHours,
			SellWindowHours: &sw, ExpectedHoldH: b.RT.HoldH,
		})
	}
	if len(rows) == 0 {
		return
	}

	j, err := journal.Open(s.journalPath)
	if err != nil {
		s.logger.Printf("flip web: open journal for live-shortlist tick run_id=%d: %v", runID, err)
		return
	}
	defer j.Close()
	if err := j.RecordRun(runID, s.gitSHA, s.semantics, config.ToJSONMap(s.cfg), rows); err != nil {
		s.logger.Printf("flip web: journal live-shortlist tick run_id=%d: %v", runID, err)
	}
}

// -- GET /api/live-shortlist -----------------------------------------------

func (s *Server) handleLiveShortlist(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	state := s.liveShortlist
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, state)
}

// -- GET /api/quote/{item_id} -----------------------------------------------

func (s *Server) handleQuote(w http.ResponseWriter, r *http.Request) {
	if s.hooks == nil {
		writeError(w, http.StatusServiceUnavailable, "Server started without a config; no evaluate() pipeline available")
		return
	}
	if _, ok := parseIntPathParam(r, "item_id"); !ok {
		writeError(w, http.StatusUnprocessableEntity, "item_id must be an integer")
		return
	}
	ctx := r.Context()
	ev, err := s.hooks.EvaluateItem(ctx, r.PathValue("item_id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if ev == nil {
		writeError(w, http.StatusNotFound, "Unknown item id: "+r.PathValue("item_id"))
		return
	}

	remainingGold, remainingSlots, summary, err := s.hooks.LiveRemaining(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	remainingGold = s.resolveRemainingGold(remainingGold)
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
		capped := evaluate.CapQuoteToBudget(*ev, *b, remainingGold, s.cfg, &remainingBuyLimit)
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

	store, err := offers.NewOfferStore(s.journalPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	lastBuy, err1 := store.LastBuyPrice(ev.Item.ID)
	lastSell, err2 := store.LastSellPrice(ev.Item.ID)
	store.Close()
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
// reruns the full fetch/evaluate pipeline to refresh /api/live-shortlist.
// `flip collect`'s own cadence is the freshness ceiling for market.db, so
// matching it here means the shortlist's ITEM SCORES never refresh faster
// than their own data can move. This does NOT throttle remaining_gold/
// remaining_slots/recent_buys -- those are cheap (no wiki fetch) and are
// re-resolved and reapplied to the last evaluated item set immediately on
// every offer push or import (RefreshLiveBudget), not just on this tick.
const LiveShortlistIntervalSeconds = 300

// budgetRefreshTimeout bounds one refreshLiveBudget pass. The work behind
// it is meant to be cheap -- a LiveRemaining lookup and a re-fit of an
// already-evaluated set, no wiki fetch -- so this is a stuck-call
// backstop, not a deadline anything healthy should approach. It exists
// because refreshLiveBudget holds refreshMu for its whole body: without a
// bound, one wedged call would block every later offer push's refresh
// behind it indefinitely.
const budgetRefreshTimeout = 30 * time.Second

// StartScheduler launches the background live-shortlist refresh loop, if
// Hooks is non-nil (a no-op otherwise). Returns a stop function the caller
// must invoke on shutdown; calling StartScheduler more than once without
// stopping the previous loop leaks a goroutine.
func (s *Server) StartScheduler(ctx context.Context) (stop func()) {
	if s.hooks == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.schedulerLoop(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (s *Server) schedulerLoop(ctx context.Context) {
	ticker := time.NewTicker(LiveShortlistIntervalSeconds * time.Second)
	defer ticker.Stop()
	for {
		if err := s.RunPipelineTick(ctx); err != nil {
			// A failed refresh (wiki API hiccup, etc) must not kill the
			// loop -- the next tick tries again, and until then the
			// endpoint keeps serving the last good cache.
			s.logger.Printf("flip web: live shortlist refresh failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
