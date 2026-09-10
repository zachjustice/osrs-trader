package evaluate

import (
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/series"
	"github.com/zachjustice/osrs-trader/internal/taxes"
)

// AdviseHolding computes holdings SELL advice for `flip run`. Sell-side
// probability is a TouchWithin on the ask (divergence #6, package doc
// comment — the earlier pipeline used a bespoke fill-probability model
// with its own correlation parameter; this package expresses the same
// question as the touch estimator everything else here already uses).
//
// Levels are priced on the CLEANED ask with vol*recency (LevelHalfLifeH)
// weights, like Evaluate. AdviseHolding picks the q on QGrid maximizing
// net * p_sell.
// windowH is the window the sell TouchWithin is priced over, passed
// explicitly rather than read off cfg so no caller can silently pick a
// trade-horizon tier for this question -- `flip run --horizon` and the web
// scheduler both score several tiers from one config now, and a hidden
// cfg.HorizonHours read here would answer under whichever one happened to
// be resolved (plans/done/2026_08_29-trade-horizon-tiers.md, section 2).
//
// KNOWN, DELIBERATELY UNFIXED: callers pass the BUY horizon, not the sell
// window, so this prices the sell question over the buy leg's deadline.
// Under the 50/50 tier split the two are equal, so it is invisible today;
// it is recorded here rather than silently corrected, because fixing it
// would move every holdings row without any evidence being gathered first.
func AdviseHolding(item ItemMeta, s5m, s1h series.MarketSeries, holding config.Holding, cfg *config.Config, windowH float64, now float64) SellAdvice {
	_ = s1h // accepted for signature symmetry with Evaluate; unused (matches the reference)

	cutoff := now - LookbackHours*3600
	s5mWin := s5m
	if s5m.Len() > 0 {
		s5mWin = s5m.Slice(int64(cutoff), int64(now))
	}
	s5mClean := s5mWin.Clean()

	ts := s5mClean.Ts()
	askP, _, _ := observed(s5mClean.Ask(), s5mClean.AskVol(), ts)
	if len(askP) == 0 {
		return SellAdvice{
			ID: int64(holding.ID), Name: item.Name, Qty: int64(holding.Qty),
			AvgCost: holding.AvgCost, NoData: true,
		}
	}

	haveBest := false
	var bestEV, bestSell, bestNet, bestPSell float64
	for _, q := range QGrid {
		sellF := cleanLevel(s5mClean, now, 1-q, series.Ask)
		if sellF == nil {
			continue
		}
		sell := int(*sellF) // truncate to int price — intentional; see quoteAt.
		net := float64(sell - taxes.GeTaxDefault(sell, holding.ID))
		// side is always series.Ask here, a value TouchWithin always
		// accepts, so the error return is unreachable.
		est, _ := estimators.TouchWithin(s5mWin, series.Ask, float64(sell), estimators.NewWindow(windowH), now)
		pSell := est.P
		ev := net * pSell
		if !haveBest || ev > bestEV {
			haveBest = true
			bestEV, bestSell, bestNet, bestPSell = ev, float64(sell), net, pSell
		}
	}

	return SellAdvice{
		ID: int64(holding.ID), Name: item.Name, Qty: int64(holding.Qty), AvgCost: holding.AvgCost,
		Ask: int64(bestSell), NetUnit: bestNet, PFillSell: bestPSell,
		Underwater: bestNet < holding.AvgCost, NoData: false,
	}
}
