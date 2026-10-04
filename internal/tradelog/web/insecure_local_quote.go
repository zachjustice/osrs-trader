package web

// Local-mode GET /api/quote/{item_id}: the shipped RuneLite Plugin's quote
// contract, frozen for the insecure loopback adapter (see insecure_local.go).
// It is a deliberate copy of the shared handleQuote, which later #9 slices
// rewrite into the authenticated, personal contract; the two share no handler
// code path, so changing one never changes the other. It must not be
// registered in routes() or reachable through SecureHandler, and it has no
// Swagger annotation because it is not part of the target API.
//
// TODO(#6,#9,#11): delete this file with the rest of the adapter.

import (
	"fmt"
	"net/http"

	"github.com/zachjustice/osrs-trader/internal/evaluate"
)

// handleLegacyQuote prices one item on demand for the shipped Plugin: horizon
// is required, and the budget and Slots come from the server's live remaining.
func (s *Server) handleLegacyQuote(w http.ResponseWriter, r *http.Request) {
	if s.hooks == nil {
		writeError(w, http.StatusServiceUnavailable, "Server started without a config; no evaluate() pipeline available")
		return
	}
	if _, ok := parseLegacyItemID(r.PathValue("item_id")); !ok {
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
	stored, err := j.Preferences().Get(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	profile, err := evaluate.PersonalProfile(stored.Preferences)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	*ev = evaluate.ApplyProfile(*ev, profile)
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
		capped := evaluate.CapQuoteToBudget(*ev, *b, remainingGold, profile, &remainingBuyLimit)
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

// parseLegacyItemID is handleLegacyQuote's own copy of the strict integer
// path-segment check: Sscanf alone accepts a leading integer out of a longer
// string ("123abc" -> 123), so the round trip must reproduce the raw segment.
func parseLegacyItemID(raw string) (int64, bool) {
	var n int64
	if _, err := fmt.Sscanf(raw, "%d", &n); err != nil {
		return 0, false
	}
	return n, fmt.Sprintf("%d", n) == raw
}
