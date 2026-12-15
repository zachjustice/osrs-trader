package calibrate

import (
	"sort"

	"github.com/zachjustice/osrs-trader/internal/grade"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/tradelog/matching"
)

// Stratified population. The estimator cohorts above select the Offers a
// queue_share sweep can use; the strata below report every counted Offer on a
// leg, once, under its Offer origin and outcome, so that imported completions,
// adopted Offers, zero-flow windows, early cancellations and coverage gaps
// stay visible instead of vanishing from the denominator.

// Outcomes, mutually exclusive per leg. Market eligibility is decided before
// the horizon outcome, matching the estimator cohorts' order.
const (
	OutcomeExact             = "exact"
	OutcomeBounded           = "bounded"
	OutcomeEarlyCancellation = "early_cancellation"
	OutcomeZeroEligibleFlow  = "zero_eligible_flow"
	OutcomeCoverageGap       = "coverage_gap"
	OutcomeMissingPostedAt   = ReasonMissingPostedAt
	OutcomeInvalidQty        = ReasonInvalidQty
	OutcomeAfterEndTS        = ReasonAfterEndTS
)

var outcomeOrder = []string{
	OutcomeExact, OutcomeBounded, OutcomeEarlyCancellation, OutcomeZeroEligibleFlow,
	OutcomeCoverageGap, OutcomeMissingPostedAt, OutcomeInvalidQty, OutcomeAfterEndTS,
}

var originOrder = []string{"posted", "adopted", "imported"}

// Execution statuses: whether an Offer crossed the book when it was placed.
const (
	ExecutionPassive    = "passive"
	ExecutionMarketable = "marketable"
	ExecutionUnknown    = "unknown"
)

// The GE matches a crossing Offer as it is placed, and the client sees the
// fill within a few 600 ms game ticks. A placement still unfilled five ticks
// later was resting, not crossing. The Plugin's placement check
// (PartitionedOfferEvidence.PLACEMENT_CHECK_MS) records that observation.
const restingEvidenceMillis int64 = 3_000

// Repricing is cancel, collect and place again in one Grand Exchange visit.
// Ten minutes allows collecting and checking a price but not a later,
// unrelated trade in the same item.
const repriceWindowMillis int64 = 10 * 60 * 1_000

// Stratum is one leg's Offers sharing an origin and outcome. ObservationGaps,
// LegacyEvidence and Repriced count Offers within the row and may overlap.
type Stratum struct {
	Origin  string
	Outcome string
	Offers  int

	// ObservationGaps: the client missed a snapshot boundary around the
	// horizon. LegacyEvidence: no same-clock raw observation series, so the
	// horizon came from the Offer's lifecycle bounds.
	ObservationGaps int
	LegacyEvidence  int
	// Repriced: a cancelled Offer promptly replaced by one for the same item
	// and side at a different price.
	Repriced int

	Fill          FillBounds
	Execution     ExecutionCounts
	Suggested     SuggestedComparison
	OrderSize     OrderSize
	Contexts      []RecommendationContext
	Concentration Concentration
	Money         ObservedMoney
}

// FillBounds is the mean literal fill fraction at the horizon over the N
// Offers whose horizon quantity is reconstructable; early cancellations and
// Offers without a posted time or quantity have none.
type FillBounds struct {
	N    int
	Low  float64
	High float64
}

type ExecutionCounts struct {
	Passive    int
	Marketable int
	Unknown    int
}

// SuggestedComparison keeps the operator's actual price apart from the
// suggested one. Suggested values are those shown on the Offer's linked
// accepted Decision; unlinked Offers have none.
type SuggestedComparison struct {
	ActualPriceMean       float64
	Linked                int
	Unlinked              int
	LinkedActualPriceMean float64
	SuggestedPriceMean    float64
	PriceAbove            int
	PriceAt               int
	PriceBelow            int
	QtyAbove              int
	QtyAt                 int
	QtyBelow              int
}

// OrderSize summarizes qty_total.
type OrderSize struct {
	Min    int64
	Median float64
	Max    int64
}

// RecommendationContext counts Offers by the semantics and trade-horizon tier
// of their linked Decision's Recommendation. Linked=false is the unknown
// context of Offers no Decision links.
type RecommendationContext struct {
	Linked      bool
	Semantics   int64
	TierMinutes int
	Offers      int
}

// Concentration measures how few items and posted UTC days carry a stratum.
// Days and shares use Offers with a posted time.
type Concentration struct {
	Items           int
	Days            int
	ItemDays        int
	TopItemShare    float64
	TopDayShare     float64
	TopItemDayShare float64
}

// ObservedMoney is the production matched-lot result attributed to an Offer:
// every lot it bought or sold, under the Portfolio's overrides and Tax rules.
type ObservedMoney struct {
	MatchedQty     int64
	BuyCost        int64
	SellRevenueNet int64
	Tax            int64
	Profit         int64
}

func (m ObservedMoney) add(o ObservedMoney) ObservedMoney {
	return ObservedMoney{
		MatchedQty: m.MatchedQty + o.MatchedQty, BuyCost: m.BuyCost + o.BuyCost,
		SellRevenueNet: m.SellRevenueNet + o.SellRevenueNet, Tax: m.Tax + o.Tax, Profit: m.Profit + o.Profit,
	}
}

// MatchedLots runs production matching (tradelog/matching) over Offers under
// the Portfolio's overrides. Fill calibration credits each lot's money to its
// Offers; the data summary counts the lots.
func MatchedLots(all []journal.Offer, overrides map[string]string) []matching.MatchedLot {
	rows := make([]matching.OfferRow, 0, len(all))
	for _, o := range all {
		rows = append(rows, matching.OfferRow{
			UUID: o.UUID, ItemID: int(o.ItemID), ItemName: o.ItemName, IsBuy: o.IsBuy,
			Price: o.Price, QtyFilled: o.QtyFilled, State: o.State,
			CompletedAtMs: o.CompletedAtMs, PostedAtMs: o.PostedAtMs, Spent: o.Spent,
		})
	}
	return matching.MatchWithOverrides(rows, overrides, matching.DefaultTaxRules).Lots
}

// observedMoneyByOffer runs production matching over the counted Offers and
// credits each lot to both its buy and its sell Offer.
func observedMoneyByOffer(all []journal.Offer, overrides map[string]string) map[string]ObservedMoney {
	out := map[string]ObservedMoney{}
	for _, lot := range MatchedLots(all, overrides) {
		m := ObservedMoney{MatchedQty: lot.Qty, BuyCost: lot.BuyCost(), SellRevenueNet: lot.SellRevenueNet(), Tax: lot.Tax(), Profit: lot.Profit()}
		out[lot.BuyUUID] = out[lot.BuyUUID].add(m)
		out[lot.SellUUID] = out[lot.SellUUID].add(m)
	}
	return out
}

// suggestionLink is what an Offer's linked accepted Decision showed, and
// which Decision and Exposure it was.
type suggestionLink struct {
	buy, sell, qty int64
	context        RecommendationContext
	decision       int64
	exposure       ExposureKey
	// exposureAtMs is when the Exposure's market was observed: its Market
	// Snapshot's score time, else its Recommendation's creation.
	exposureAtMs int64
}

// ExposureKey identifies one Exposure: grade's Exposure for a served
// Recommendation with a known snapshot, so repeated polls of that snapshot
// share a key; any other Recommendation's item is its own Exposure.
type ExposureKey struct {
	served                   grade.Exposure
	recommendationID, itemID int64
}

// ExposureOf is the Exposure of itemID in r priced under tierMinutes, and
// when that Exposure's market was observed: its Market Snapshot's score time,
// else r's creation.
func ExposureOf(r journal.Recommendation, itemID int64, tierMinutes int) (ExposureKey, int64) {
	if e, ok := grade.ServedExposure(r.Semantics, itemID, tierMinutes, r.ScoreGeneratedAtMs); ok {
		return ExposureKey{served: e}, *r.ScoreGeneratedAtMs
	}
	return ExposureKey{recommendationID: r.RecommendationID, itemID: itemID}, r.CreatedAtMs
}

// linkSuggestions maps Offer UUIDs to their earliest linked accepted
// Decision. Uploads link one Decision per Offer; a later link to the same
// Offer is the same exposure, as in grade's Decision calibration.
func linkSuggestions(decisions []journal.Decision, recommendations []journal.Recommendation, suggestions []journal.Suggestion) map[string]suggestionLink {
	recByID := make(map[int64]journal.Recommendation, len(recommendations))
	for _, r := range recommendations {
		recByID[r.RecommendationID] = r
	}
	sugByKey := make(map[[2]int64]journal.Suggestion, len(suggestions))
	for _, s := range suggestions {
		sugByKey[[2]int64{s.RecommendationID, s.ItemID}] = s
	}
	out := map[string]suggestionLink{}
	for _, d := range decisions {
		if d.Action != "accept" || d.OfferUUID == nil {
			continue
		}
		if _, seen := out[*d.OfferUUID]; seen {
			continue
		}
		r, ok := recByID[d.RecommendationID]
		if !ok {
			continue
		}
		var sug *journal.Suggestion
		if s, ok := sugByKey[[2]int64{d.RecommendationID, d.ItemID}]; ok {
			sug = &s
		}
		tier := grade.DecisionTierMinutes(r, sug)
		link := suggestionLink{
			buy: d.Buy, sell: d.Sell, qty: d.Qty,
			context:  RecommendationContext{Linked: true, Semantics: r.Semantics, TierMinutes: tier},
			decision: d.RowID,
		}
		link.exposure, link.exposureAtMs = ExposureOf(r, d.ItemID, tier)
		out[*d.OfferUUID] = link
	}
	return out
}

// OfferContexts is the semantics and tier of each Offer's earliest linked
// accepted Decision, keyed by Offer UUID, exactly as the strata label it. An
// Offer with no such Decision is absent: it is unlinked.
func OfferContexts(decisions []journal.Decision, recommendations []journal.Recommendation, suggestions []journal.Suggestion) map[string]RecommendationContext {
	links := linkSuggestions(decisions, recommendations, suggestions)
	out := make(map[string]RecommendationContext, len(links))
	for uuid, link := range links {
		out[uuid] = link.context
	}
	return out
}

// executionStatus classifies an Offer only from evidence of its own placement.
// Price improvement proves it crossed: the GE trades at the earlier Offer's
// price, so a buy paying less (or a sell receiving more) than its own price
// met a resting counterparty. A placement observed already filling crossed;
// one observed still unfilled after restingEvidenceMillis rested. Anything
// else, including every Offer without a posted observation, stays unknown.
func executionStatus(o journal.Offer, rows []journal.Observation) string {
	if o.Spent != nil && o.QtyFilled > 0 {
		atPrice := o.Price * o.QtyFilled
		if (o.IsBuy && *o.Spent < atPrice) || (!o.IsBuy && *o.Spent > atPrice) {
			return ExecutionMarketable
		}
	}
	placed := -1
	for i, row := range rows {
		if row.Kind == "posted" {
			placed = i
			break
		}
	}
	if placed < 0 {
		return ExecutionUnknown
	}
	if rows[placed].QtyFilled > 0 {
		return ExecutionMarketable
	}
	for _, row := range rows[placed+1:] {
		if row.QtyFilled > 0 {
			break
		}
		if row.ObservedAtMs-rows[placed].ObservedAtMs >= restingEvidenceMillis {
			return ExecutionPassive
		}
	}
	return ExecutionUnknown
}

// repricedOffers marks cancelled Offers replaced within repriceWindowMillis of
// the cancellation by a later-posted Offer for the same item and side at a
// different price.
func repricedOffers(all []journal.Offer) map[string]bool {
	type itemSide struct {
		item  int64
		isBuy bool
	}
	posted := map[itemSide][]journal.Offer{}
	for _, o := range all {
		if o.PostedAtMs != nil {
			k := itemSide{o.ItemID, o.IsBuy}
			posted[k] = append(posted[k], o)
		}
	}
	out := map[string]bool{}
	for _, o := range all {
		if !cancelledState(o.State) || o.CompletedAtMs == nil {
			continue
		}
		for _, r := range posted[itemSide{o.ItemID, o.IsBuy}] {
			if r.UUID == o.UUID || r.Price == o.Price {
				continue
			}
			if o.PostedAtMs != nil && *r.PostedAtMs <= *o.PostedAtMs {
				continue
			}
			if d := *r.PostedAtMs - *o.CompletedAtMs; d >= -repriceWindowMillis && d <= repriceWindowMillis {
				out[o.UUID] = true
				break
			}
		}
	}
	return out
}

// outcomeForReason names the stratum of an Offer the estimator discarded.
func outcomeForReason(reason string) string {
	switch reason {
	case ReasonNoMarketData, ReasonOutsideCoverage, ReasonInsufficientCoverage:
		return OutcomeCoverageGap
	case ReasonZeroTouchedVolume:
		return OutcomeZeroEligibleFlow
	}
	return reason
}

func outcomeForHorizon(h horizonOutcome) string {
	switch {
	case h.earlyCancellation:
		return OutcomeEarlyCancellation
	case h.exact:
		return OutcomeExact
	}
	return OutcomeBounded
}

// offerAudit is one Offer's contribution to its leg's strata. horizon is nil
// when the Offer has no reconstructable horizon quantity.
type offerAudit struct {
	offer     journal.Offer
	outcome   string
	horizon   *horizonOutcome
	repriced  bool
	execution string
	link      *suggestionLink
	money     ObservedMoney
}

type stratumKey struct{ origin, outcome string }

type stratumAccumulator struct {
	s                               Stratum
	fillLow, fillHigh               float64
	actual, linkedActual, suggested float64
	sizes                           []int64
	items, days                     map[int64]int
	itemDays                        map[blockKey]int
	contexts                        map[RecommendationContext]int
	withDay                         int
}

type strataAccumulator map[stratumKey]*stratumAccumulator

func (sa strataAccumulator) add(a offerAudit) {
	o := a.offer
	k := stratumKey{o.Origin, a.outcome}
	acc := sa[k]
	if acc == nil {
		acc = &stratumAccumulator{
			s:     Stratum{Origin: o.Origin, Outcome: a.outcome},
			items: map[int64]int{}, days: map[int64]int{}, itemDays: map[blockKey]int{},
			contexts: map[RecommendationContext]int{},
		}
		sa[k] = acc
	}
	s := &acc.s
	s.Offers++
	if a.repriced {
		s.Repriced++
	}
	if h := a.horizon; h != nil {
		if h.legacy {
			s.LegacyEvidence++
		}
		if h.gap {
			s.ObservationGaps++
		}
		if !h.earlyCancellation {
			s.Fill.N++
			acc.fillLow += safeDiv(h.bound.qtyLow, float64(o.QtyTotal))
			acc.fillHigh += safeDiv(h.bound.qtyHigh, float64(o.QtyTotal))
		}
	}
	switch a.execution {
	case ExecutionPassive:
		s.Execution.Passive++
	case ExecutionMarketable:
		s.Execution.Marketable++
	default:
		s.Execution.Unknown++
	}
	acc.actual += float64(o.Price)
	if l := a.link; l != nil {
		s.Suggested.Linked++
		suggested := l.sell
		if o.IsBuy {
			suggested = l.buy
		}
		acc.linkedActual += float64(o.Price)
		acc.suggested += float64(suggested)
		switch {
		case o.Price > suggested:
			s.Suggested.PriceAbove++
		case o.Price < suggested:
			s.Suggested.PriceBelow++
		default:
			s.Suggested.PriceAt++
		}
		switch {
		case o.QtyTotal > l.qty:
			s.Suggested.QtyAbove++
		case o.QtyTotal < l.qty:
			s.Suggested.QtyBelow++
		default:
			s.Suggested.QtyAt++
		}
		acc.contexts[l.context]++
	} else {
		s.Suggested.Unlinked++
		acc.contexts[RecommendationContext{}]++
	}
	acc.sizes = append(acc.sizes, o.QtyTotal)
	acc.items[o.ItemID]++
	if o.PostedAtMs != nil {
		day := *o.PostedAtMs / millisecondsPerSecond / 86400
		acc.withDay++
		acc.days[day]++
		acc.itemDays[blockKey{o.ItemID, day}]++
	}
	s.Money = s.Money.add(a.money)
}

func (sa strataAccumulator) build() []Stratum {
	rank := func(order []string, v string) int {
		for i, o := range order {
			if o == v {
				return i
			}
		}
		return len(order)
	}
	keys := make([]stratumKey, 0, len(sa))
	for k := range sa {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		oi, oj := rank(originOrder, keys[i].origin), rank(originOrder, keys[j].origin)
		if oi != oj {
			return oi < oj
		}
		if keys[i].origin != keys[j].origin {
			return keys[i].origin < keys[j].origin
		}
		return rank(outcomeOrder, keys[i].outcome) < rank(outcomeOrder, keys[j].outcome)
	})
	out := make([]Stratum, 0, len(keys))
	for _, k := range keys {
		acc := sa[k]
		s := acc.s
		n := float64(s.Offers)
		s.Fill.Low = safeDiv(acc.fillLow, float64(s.Fill.N))
		s.Fill.High = safeDiv(acc.fillHigh, float64(s.Fill.N))
		s.Suggested.ActualPriceMean = safeDiv(acc.actual, n)
		s.Suggested.LinkedActualPriceMean = safeDiv(acc.linkedActual, float64(s.Suggested.Linked))
		s.Suggested.SuggestedPriceMean = safeDiv(acc.suggested, float64(s.Suggested.Linked))
		s.OrderSize = orderSize(acc.sizes)
		s.Contexts = sortedContexts(acc.contexts)
		s.Concentration = Concentration{
			Items: len(acc.items), Days: len(acc.days), ItemDays: len(acc.itemDays),
			TopItemShare:    safeDiv(float64(maxCount(acc.items)), n),
			TopDayShare:     safeDiv(float64(maxCount(acc.days)), float64(acc.withDay)),
			TopItemDayShare: safeDiv(float64(maxCount(acc.itemDays)), float64(acc.withDay)),
		}
		out = append(out, s)
	}
	return out
}

func orderSize(sizes []int64) OrderSize {
	if len(sizes) == 0 {
		return OrderSize{}
	}
	sorted := append([]int64(nil), sizes...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	mid := len(sorted) / 2
	median := float64(sorted[mid])
	if len(sorted)%2 == 0 {
		median = float64(sorted[mid-1]+sorted[mid]) / 2
	}
	return OrderSize{Min: sorted[0], Median: median, Max: sorted[len(sorted)-1]}
}

// sortedContexts lists linked contexts by semantics then tier, with the
// unknown context last.
func sortedContexts(counts map[RecommendationContext]int) []RecommendationContext {
	out := make([]RecommendationContext, 0, len(counts))
	for c, n := range counts {
		c.Offers = n
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Linked != out[j].Linked {
			return out[i].Linked
		}
		if out[i].Semantics != out[j].Semantics {
			return out[i].Semantics < out[j].Semantics
		}
		return out[i].TierMinutes < out[j].TierMinutes
	})
	return out
}

func maxCount[K comparable](counts map[K]int) int {
	best := 0
	for _, n := range counts {
		best = max(best, n)
	}
	return best
}
