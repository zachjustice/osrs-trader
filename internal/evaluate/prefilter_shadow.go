package evaluate

import (
	"math"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
)

// Gate failures a PrefilterShadow names, beside the structural checks
// (CheckBlacklist, CheckLimit, CheckMembers). The single-hour gate names the
// first per-hour floor its one hour missed, in measureHour's order; the
// multi-hour gate is a count, so it names the count.
const (
	// GatePersistence: fewer than PrefilterPassFraction of the observed
	// hours passed every per-hour floor.
	GatePersistence = "persistence"
	// GateNoSnapshot: thin history and no one-hour snapshot to fall back on.
	GateNoSnapshot = "no_snapshot"
	// GateOneSided: the snapshot hour lacks a positive price on a side.
	GateOneSided        = "one_sided"
	GateMinHourlyVolume = "min_hourly_volume"
	GateMinHourlyEdge   = "min_hourly_edge"
)

// ShadowGate is one Tax treatment's Prefilter gate over an item's hours.
type ShadowGate struct {
	PassingHours int
	// EdgeFlow is what the ranking sorts by: the passing hours' median for
	// the multi-hour gate, the hour's own for the single-hour gate.
	EdgeFlow float64
	Admits   bool
	// Failed names the gate failure when Admits is false.
	Failed string
	// Rank is one-based among this treatment's survivors -- items that pass
	// the structural checks and the gate -- ranked as the Prefilter ranks
	// them, before MaxPrefilterItems. Zero when the item is not one.
	Rank int
}

// PrefilterShadow is one mapping item's Prefilter evidence measured twice
// over the same hours: Approx with the shipped edge, high - low -
// high*TaxRate, and Exact with the per-unit Tax a sell at the hour's ask
// actually owes (taxes.GeTaxDefault: rounded down, exempt items and sells
// under TaxMinPrice untaxed, capped at TaxCapPerItem). Only the Tax term
// differs; spread, volume and the margin floor are the Prefilter's.
//
// It is research evidence for the shadow admission audit, never an
// admission: Approx is, item by item, what PrefilterFromMetrics decides.
type PrefilterShadow struct {
	ItemID int64
	// Structural is the failed structural check, in the Prefilter's
	// precedence, or empty.
	Structural   string
	HistoryHours int
	Path         string
	// ObservedHours is the persistence denominator: the hours the selected
	// gate measured, which for the multi-hour gate is the hourly rows the
	// store holds, not PrefilterWindowHours.
	ObservedHours int
	Approx, Exact ShadowGate
	// SellGP is the representative sell price, the median ask over the
	// measured two-sided hours rounded down to a whole coin, and
	// ApproxTaxGP/ExactTaxGP one unit's Tax there under each treatment;
	// TaxRule names the taxes rule that set ExactTaxGP. All zero, with an
	// empty rule, when no measured hour was two-sided.
	SellGP      int
	ApproxTaxGP float64
	ExactTaxGP  int
	TaxRule     string
	// MedianHourVolume and EdgeFloorHours are the hourly edge-flow floor's
	// basis: MinHourlyEdgeGP is charged against one observed hour's traded
	// volume, both sides, and EdgeFloorHours counts the observed hours whose
	// approximate edge flow reached it.
	MedianHourVolume float64
	EdgeFloorHours   int
}

// wholeGP is the whole-coin price at or below price: a GE sell is placed in
// whole coins, and Tax is owed per unit on that price.
func wholeGP(price float64) int { return int(math.Floor(price)) }

// measureHourExactTax is measureHour with the edge charged item's exact
// per-unit Tax at the hour's ask instead of high*TaxRate.
func measureHourExactTax(itemID int64) func(high, low *float64, vol float64) HourMeasurement {
	return func(high, low *float64, vol float64) HourMeasurement {
		if high == nil || *high == 0 || low == nil || *low <= 0 {
			return HourMeasurement{Vol: vol}
		}
		edgeGP := *high - *low - float64(taxes.GeTaxDefault(wholeGP(*high), int(itemID)))
		edgeFlow := vol * edgeGP
		return HourMeasurement{
			Spread:    (*high - *low) / *low,
			Vol:       vol,
			EdgeFlow:  edgeFlow,
			NetMargin: edgeGP / *low,
			Fixed:     vol >= MinHourlyVolume && edgeFlow >= MinHourlyEdgeGP,
		}
	}
}

func twoSided(high, low *float64) bool {
	return high != nil && *high != 0 && low != nil && *low > 0
}

// gateFailure names why m's gate fails at minNetMargin; snap is the
// single-hour gate's snapshot, if any.
func gateFailure(m PrefilterMeasurement, snap *OneHourSnapshot, minNetMargin float64) string {
	if m.PrefilterPath == prefilterPathMulti {
		return GatePersistence
	}
	if snap == nil || len(m.Hours) == 0 {
		return GateNoSnapshot
	}
	h := m.Hours[0]
	switch {
	case !twoSided(snap.AvgHighPrice, snap.AvgLowPrice):
		return GateOneSided
	case h.Vol < MinHourlyVolume:
		return GateMinHourlyVolume
	case h.EdgeFlow < MinHourlyEdgeGP:
		return GateMinHourlyEdge
	case h.NetMargin < minNetMargin:
		return CheckMinNetMargin
	}
	return ""
}

func shadowGate(m PrefilterMeasurement, snap *OneHourSnapshot, minNetMargin float64) (ShadowGate, PrefilterItem) {
	audit, ok := m.gate(minNetMargin)
	g := ShadowGate{PassingHours: audit.passing, EdgeFlow: audit.extras.edgeFlow, Admits: ok}
	if !ok {
		g.Failed = gateFailure(m, snap, minNetMargin)
	}
	return g, m.item(audit)
}

// PrefilterShadows measures every mapping item through the Prefilter under
// both Tax treatments, with cfg's profile, in mapping order. Its inputs are
// PrefilterFromMetrics's, and nothing else: which items any earlier
// decision selected cannot enter it.
func PrefilterShadows(mapping []MappingItem, oneHour map[int64]OneHourSnapshot, cfg *config.Config, hourly map[int64][]store.HourlyMetric) []PrefilterShadow {
	p := ConfigProfile(cfg)
	out := make([]PrefilterShadow, 0, len(mapping))
	var approxSurvivors, exactSurvivors []PrefilterItem
	for _, item := range mapping {
		rows := hourly[item.ID]
		limitOK := item.Limit == nil || *item.Limit > 0
		approxM, _ := measureItem(item, rows, oneHour, taxes.TaxRate)
		exactM, _ := measureItemWith(item, rows, oneHour, measureHourExactTax(item.ID))
		var snap *OneHourSnapshot
		var asks []float64
		if approxM.PrefilterPath == prefilterPathMulti {
			for _, r := range rows {
				if twoSided(r.AskQ, r.BidQ) {
					asks = append(asks, *r.AskQ)
				}
			}
		} else if h, ok := oneHour[item.ID]; ok {
			snap = &h
			if twoSided(h.AvgHighPrice, h.AvgLowPrice) {
				asks = append(asks, *h.AvgHighPrice)
			}
		}

		s := PrefilterShadow{
			ItemID:        item.ID,
			Structural:    structuralReason(BlacklistCheck(item.ID, p), MembersCheck(item.Members, p), limitOK),
			HistoryHours:  len(rows),
			Path:          approxM.PrefilterPath,
			ObservedHours: len(approxM.Hours),
		}
		var approxItem, exactItem PrefilterItem
		s.Approx, approxItem = shadowGate(approxM, snap, p.minNetMargin)
		s.Exact, exactItem = shadowGate(exactM, snap, p.minNetMargin)
		if s.Structural == "" && s.Approx.Admits {
			approxSurvivors = append(approxSurvivors, approxItem)
		}
		if s.Structural == "" && s.Exact.Admits {
			exactSurvivors = append(exactSurvivors, exactItem)
		}
		if len(asks) > 0 {
			s.SellGP = wholeGP(median(asks))
			s.ApproxTaxGP = float64(s.SellGP) * taxes.TaxRate
			s.ExactTaxGP = taxes.GeTaxDefault(s.SellGP, int(item.ID))
			s.TaxRule = taxes.GeTaxRule(s.SellGP, int(item.ID))
		}
		if n := len(approxM.Hours); n > 0 {
			vols := make([]float64, n)
			for i, h := range approxM.Hours {
				vols[i] = h.Vol
				if h.EdgeFlow >= MinHourlyEdgeGP {
					s.EdgeFloorHours++
				}
			}
			s.MedianHourVolume = median(vols)
		}
		out = append(out, s)
	}

	index := make(map[int64]int, len(out))
	for i, s := range out {
		index[s.ItemID] = i
	}
	rankByEdgeFlow(approxSurvivors)
	for rank, item := range approxSurvivors {
		out[index[item.ID]].Approx.Rank = rank + 1
	}
	rankByEdgeFlow(exactSurvivors)
	for rank, item := range exactSurvivors {
		out[index[item.ID]].Exact.Rank = rank + 1
	}
	return out
}
