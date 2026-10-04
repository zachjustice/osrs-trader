package web

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/preferences"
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
	// RunPipelineTiers fetches once and scores ownerless snapshots for all tiers.
	RunPipelineTiers(ctx context.Context, tiers []int) (map[int]*snapshot.Snapshot, error)

	// LiveRemaining resolves the operator's real, current remaining
	// gold/slots from the GE offers currently open in the Account's
	// journal. It reads no server-local file: the Offer History File is
	// carried in once by a throwaway script, and live state arrives through
	// uploads. u is the server-owned journal pool already scoped to the
	// Account being served; implementations must borrow, not close, it, and
	// must not reach past it for another owner's Portfolio.
	LiveRemaining(ctx context.Context, u *journal.UserJournal) (remainingGold int64, remainingSlots int, summary LiveRemainingSummary, err error)

	// EvaluateItem resolves an item by name or id and scores it through
	// the global market evaluation path at horizonMinutes. The local quote
	// applies its Account's stored Profile afterward. Returns (nil, nil) for a query that doesn't
	// resolve to a known item -- the 404 case, not an error.
	EvaluateItem(ctx context.Context, query string, horizonMinutes int) (*evaluate.Evaluation, error)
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

// shortlistItem is one row of the local Plugin's "items" array:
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

// liveShortlistState preserves the local Plugin's response shape.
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

// RunPipelineTick publishes one ownerless snapshot generation.
func (s *Server) RunPipelineTick(ctx context.Context) error {
	if s.hooks == nil {
		return nil
	}
	s.mu.Lock()
	s.tickGen++
	startGen := s.tickGen
	s.mu.Unlock()

	tiers := s.cfg.TradeHorizonMinutes
	scored, err := s.hooks.RunPipelineTiers(ctx, tiers)
	if err != nil {
		s.snapshots.Fail(startGen, err)
		return err
	}
	snaps := make([]*snapshot.Snapshot, len(tiers))
	for i, tier := range tiers {
		snaps[i] = scored[tier]
	}
	s.snapshots.Publish(startGen, snaps)
	return nil
}

// journalScoreRun saves one local request's scores from before allocation.
// Every Suggestion keeps its budget-uncapped Best Quote. The request time
// and snapshot score time are separate, and the database allocates the id.
func (s *Server) journalScoreRun(u *journal.UserJournal, createdAtMs, scoreAtMs int64, tier int, personal preferences.Preferences, passed []evaluate.Pick) (int64, error) {
	// The Recommendation's config_json must record the tier these rows were priced
	// under, not the server's default tier -- `flip grade` reads
	// horizon_hours out of config_json for decision calibration, and a
	// four-tier tick would otherwise stamp four different scorings with one
	// window.
	tierCfg, err := s.cfg.TierConfig(tier)
	if err != nil {
		return 0, err
	}
	tierCfg.Members = personal.Members
	tierCfg.BlacklistIDs = personal.BlacklistIDs
	tierCfg.MinProfitPerSlot = personal.MinProfitPerSlot
	tierCfg.MinNetMargin = personal.MinNetMargin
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
	runID, err := u.RecordRecommendation(journal.RecommendationRecord{
		CreatedAtMs:        createdAtMs,
		ScoreGeneratedAtMs: &scoreAtMs,
		Source:             journal.SourceRecommendation,
		GitSHA:             s.gitSHA,
		Semantics:          s.semantics,
		Config:             config.ToJSONMap(tierCfg),
	}, rows)
	if err != nil {
		return 0, err
	}
	return runID, nil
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

// LiveShortlistIntervalSeconds is the shared Market Snapshot refresh cadence.
// A local request reads current Portfolio values and allocates on demand.
const LiveShortlistIntervalSeconds = 300

// snapshotClockMs is the clock Market Snapshot freshness is judged by, in
// Unix milliseconds: clock.Now, the same FLIP_NOW-controlled clock every
// other scheduler time comes from.
func snapshotClockMs() int64 { return int64(clock.Now() * 1000) }

// StartScheduler launches the background tick loop and returns a stop
// function the caller must invoke on shutdown; calling it more than once
// without stopping the previous loop leaks a goroutine. With Hooks the loop
// runs the loopback adapter's RunPipelineTick; otherwise, with a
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
			// unavailable.
			s.logger.Printf("flip web: scheduler tick failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
