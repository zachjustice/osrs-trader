package evaluate

import (
	"fmt"
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
)

// MappingItem is one entry from the wiki item mapping: static identity
// plus the buy limit and members flag as reported (before Prefilter's
// DefaultBuyLimit substitution). Limit is nil when the mapping carries no
// `limit` field at all (see DefaultBuyLimit).
type MappingItem struct {
	ID      int64
	Name    string
	Limit   *int64
	Members bool
}

// OneHourSnapshot is one item's /1h endpoint entry: the hour's average
// high/low price and volume on each side. A nil price means that side
// reported no trade in the hour (the API sends JSON null); volumes default
// to 0 the same way.
type OneHourSnapshot struct {
	AvgHighPrice    *float64
	AvgLowPrice     *float64
	HighPriceVolume float64
	LowPriceVolume  float64
}

// PrefilterItem is one item that survived Prefilter: its identity, its
// resolved buy limit (DefaultBuyLimit substituted if the mapping had
// none), and the extras the gate it passed through computed.
type PrefilterItem struct {
	ID      int64
	Name    string
	Limit   int64
	Members bool
	// Spread1h/Vol1h/EdgeFlow are the (median, for the multi-hour gate;
	// single-hour, for the 1h gate) hourly spread fraction, volume, and
	// edge-flow the item passed the gate with. EdgeFlow is what Prefilter
	// sorts and truncates on.
	Spread1h float64
	Vol1h    float64
	EdgeFlow float64
	// PrefilterPath is "multi" or "1h", recording which gate the item
	// passed through, so downstream audits (`flip explain`) can tell a
	// persistence pass from a one-lucky-hour pass.
	PrefilterPath string
}

// PrefilterAudit records how one requested item moved through the shared
// prefilter core. Normal live calls do not request these rows; historical
// replay uses them to explain admission without retaining an audit for the
// full mapping on every epoch.
//
// PreMaxRank is one-based among all gate survivors after the stable
// EdgeFlow sort and before MaxPrefilterItems is applied. It is zero when the
// item failed a structural check or its selected gate. MaxAdmitted reports
// whether that rank survived MaxPrefilterItems.
type PrefilterAudit struct {
	ItemID           int64   `json:"item_id"`
	StructuralReason string  `json:"structural_reason,omitempty"`
	HistoryHours     int     `json:"history_hours"`
	PrefilterPath    string  `json:"prefilter_path,omitempty"`
	PassingHours     int     `json:"passing_hours"`
	Denominator      int     `json:"denominator"`
	EdgeFlow         float64 `json:"edge_flow"`
	PreMaxRank       int     `json:"pre_max_rank"`
	MaxAdmitted      bool    `json:"max_admitted"`
}

// MarketStore is the subset of internal/store.Store's read surface
// Prefilter needs: per-item, per-hour rolled-up (ask VWAP, bid VWAP, ask
// quantile, bid quantile, volume) over a window, for the multi-hour
// persistence gate. *store.Store satisfies this directly; tests can pass a
// fake.
type MarketStore interface {
	HourlyMetrics(startTS, endTS int64, itemIDs []int64, bidQ float64) (map[int64][]store.HourlyMetric, error)
}

// hourGateResult is _hour_gate's return value: the hour's spread fraction,
// its edge-flow, and whether it cleared the gate.
type hourGateResult struct {
	spread   float64
	edgeFlow float64
	passes   bool
}

// HourMeasurement is one hour's Prefilter facts with no margin floor
// applied: everything the per-hour gate decides from, retained so a
// Personal profile's floor can be re-applied later without re-reading the
// market store. Fixed reports whether the hour cleared every FIXED gate --
// two-sided positive prices, MinHourlyVolume and MinHourlyEdgeGP -- which
// no profile can relax.
//
// Spread and EdgeFlow are zero for an untradeable (one-sided or
// non-positive) hour, and Vol is always the hour's volume.
type HourMeasurement struct {
	Spread    float64
	Vol       float64
	EdgeFlow  float64
	NetMargin float64
	Fixed     bool
}

// MeasureHour measures one hour priced at high (ask) and low (bid) with
// vol traded, at the GE tax rate. See hourGate for what the prices mean.
func MeasureHour(high, low *float64, vol float64) HourMeasurement {
	return measureHour(high, low, vol, taxes.TaxRate)
}

func measureHour(high, low *float64, vol float64, taxRate float64) HourMeasurement {
	if high == nil || *high == 0 || low == nil || *low <= 0 {
		return HourMeasurement{Vol: vol}
	}
	edgeGP := *high - *low - *high*taxRate
	edgeFlow := vol * edgeGP
	return HourMeasurement{
		Spread:    (*high - *low) / *low,
		Vol:       vol,
		EdgeFlow:  edgeFlow,
		NetMargin: edgeGP / *low,
		Fixed:     vol >= MinHourlyVolume && edgeFlow >= MinHourlyEdgeGP,
	}
}

// Passes is the per-hour gate: every fixed gate, and a net margin at or
// above minNetMargin. This is where the min_net_margin Personal preference
// enters the Prefilter -- per hour, inside the persistence count.
func (h HourMeasurement) Passes(minNetMargin float64) bool {
	return h.Fixed && h.NetMargin >= minNetMargin
}

// hourGate evaluates one hour's ALREADY-PRICED levels against the
// prefilter gates. high/low are whatever price each caller chose for that
// hour's ask/bid — oneHourGate passes the wiki /1h VWAP, multiHourGate
// passes a volume-weighted intra-hour quantile (see multiHourGate's doc
// comment for why they differ) — hourGate itself is agnostic to which
// statistic produced them. Either may be nil, or zero, when that side did
// not trade (a zero price is treated the same as no price at all). A
// one-sided or non-positive hour is untradeable and never passes. The gate
// is: volume >= MinHourlyVolume, edge-flow >= MinHourlyEdgeGP, net margin
// >= minNetMargin — identical for both callers, and identical to the
// single-snapshot prefilter's own gate, factored out so it can be applied
// per hour to measure persistence.
func hourGate(high, low *float64, vol float64, minNetMargin float64, taxRate float64) hourGateResult {
	m := measureHour(high, low, vol, taxRate)
	return hourGateResult{m.Spread, m.EdgeFlow, m.Passes(minNetMargin)}
}

// prefilterExtras is the shared output shape both gates produce on a pass.
type prefilterExtras struct {
	spread1h      float64
	vol1h         float64
	edgeFlow      float64
	prefilterPath string
}

// prefilterGateAudit is the gate-level evidence PrefilterAudit exposes.
// It is computed by the same helpers that decide admission so the audit
// cannot drift from the rule it describes.
type prefilterGateAudit struct {
	extras      prefilterExtras
	passing     int
	denominator int
}

const (
	prefilterPathMulti = "multi"
	prefilterPathOneH  = "1h"
)

// PrefilterMeasurement is one item's retained Prefilter evidence: its
// identity, its resolved buy limit, which gate its history selects
// (PrefilterPath, "multi" or "1h"), and every hour that gate counts,
// measured with no margin floor. For the "1h" path Hours holds the one
// live-snapshot hour, or nothing when the item is absent from it.
//
// It is what lets a Personal profile be applied to a shared Market
// Snapshot: the margin floor sits INSIDE the persistence count, so
// admitting an item under a different floor means recounting these hours,
// not comparing one summary number.
type PrefilterMeasurement struct {
	ID            int64
	Name          string
	Limit         int64
	Members       bool
	PrefilterPath string
	Hours         []HourMeasurement
}

// measureItem resolves item's buy limit and measures the hours its
// history selects. limitOK is false for a reported non-positive limit, the
// fixed structural check no profile relaxes; a missing limit is unknown,
// not untradeable, and resolves to DefaultBuyLimit.
func measureItem(item MappingItem, rows []store.HourlyMetric, oneHour map[int64]OneHourSnapshot, taxRate float64) (m PrefilterMeasurement, limitOK bool) {
	return measureItemWith(item, rows, oneHour, func(high, low *float64, vol float64) HourMeasurement {
		return measureHour(high, low, vol, taxRate)
	})
}

// measureItemWith is measureItem with each selected hour measured by
// measure, so the shadow audit can recount the same hours under exact Tax
// (PrefilterShadows).
func measureItemWith(item MappingItem, rows []store.HourlyMetric, oneHour map[int64]OneHourSnapshot, measure func(high, low *float64, vol float64) HourMeasurement) (m PrefilterMeasurement, limitOK bool) {
	m = PrefilterMeasurement{ID: item.ID, Name: item.Name, Members: item.Members}
	limitOK = true
	switch {
	case item.Limit == nil:
		m.Limit = DefaultBuyLimit
	case *item.Limit <= 0:
		limitOK = false
	default:
		m.Limit = *item.Limit
	}
	if len(rows) >= PrefilterMinHistoryHours {
		m.PrefilterPath = prefilterPathMulti
		m.Hours = make([]HourMeasurement, len(rows))
		for i, r := range rows {
			m.Hours[i] = measure(r.AskQ, r.BidQ, float64(r.Volume))
		}
		return m, limitOK
	}
	// Thin (or absent) market-db history -> the live single-snapshot gate.
	// Do not drop an item merely because its history is short.
	m.PrefilterPath = prefilterPathOneH
	if h, present := oneHour[item.ID]; present {
		m.Hours = []HourMeasurement{measure(h.AvgHighPrice, h.AvgLowPrice, h.HighPriceVolume+h.LowPriceVolume)}
	}
	return m, limitOK
}

// gate applies the selected Prefilter gate to m's hours at minNetMargin.
// The "1h" path is oneHourGate's single-hour pass/fail; the "multi" path is
// multiHourGate's persistence count. Both are documented on those
// functions, which are this method applied to freshly measured hours.
func (m PrefilterMeasurement) gate(minNetMargin float64) (prefilterGateAudit, bool) {
	audit := prefilterGateAudit{extras: prefilterExtras{prefilterPath: m.PrefilterPath}}
	if m.PrefilterPath == prefilterPathOneH {
		if len(m.Hours) == 0 {
			return audit, false
		}
		h := m.Hours[0]
		audit.extras.spread1h, audit.extras.vol1h, audit.extras.edgeFlow = h.Spread, h.Vol, h.EdgeFlow
		audit.denominator = 1
		if !h.Passes(minNetMargin) {
			return audit, false
		}
		audit.passing = 1
		return audit, true
	}

	n := len(m.Hours)
	buf := make([]float64, 3*n)
	passingEdgeFlows, passingVols, passingSpreads := buf[:0:n], buf[n:n:2*n], buf[2*n:2*n:3*n]
	for _, h := range m.Hours {
		if h.Passes(minNetMargin) {
			passingEdgeFlows = append(passingEdgeFlows, h.EdgeFlow)
			passingVols = append(passingVols, h.Vol)
			passingSpreads = append(passingSpreads, h.Spread)
			audit.passing++
		}
	}
	audit.denominator = len(m.Hours)
	if audit.passing > 0 {
		audit.extras.spread1h = median(passingSpreads)
		audit.extras.vol1h = median(passingVols)
		audit.extras.edgeFlow = median(passingEdgeFlows)
	}
	return audit, persistent(audit.passing, len(m.Hours))
}

// admits is gate's verdict alone, without the passing-hour medians gate
// also takes: those are read only to rank an item that passes, so an item
// the floor rejects need not sort its hours three times.
func (m PrefilterMeasurement) admits(minNetMargin float64) bool {
	if m.PrefilterPath == prefilterPathOneH {
		return len(m.Hours) > 0 && m.Hours[0].Passes(minNetMargin)
	}
	passing := 0
	for _, h := range m.Hours {
		if h.Passes(minNetMargin) {
			passing++
		}
	}
	return persistent(passing, len(m.Hours))
}

// persistent is the multi-hour gate's persistence rule: enough of the
// measured hours pass.
func persistent(passing, hours int) bool {
	return !(float64(passing)/float64(hours) < PrefilterPassFraction)
}

// item is the PrefilterItem m becomes once admitted with gate's extras.
func (m PrefilterMeasurement) item(gate prefilterGateAudit) PrefilterItem {
	return PrefilterItem{
		ID: m.ID, Name: m.Name, Limit: m.Limit, Members: m.Members,
		Spread1h: gate.extras.spread1h, Vol1h: gate.extras.vol1h, EdgeFlow: gate.extras.edgeFlow,
		PrefilterPath: gate.extras.prefilterPath,
	}
}

// oneHourGate is the original single-snapshot gate: the live path (no
// market store) and the thin-history fallback. It prices the hour at the
// wiki /1h endpoint's own avgHighPrice/avgLowPrice — an hourly VWAP, not a
// quantile — because that endpoint reports only one average per side and
// carries no intra-hour buckets to take a quantile of. This is a
// deliberately weaker question than multiHourGate asks (see its doc
// comment): oneHourGate exists for the case where there simply isn't
// enough stored history to ask the stronger one. ok is false if the item
// is absent from oneHour or fails the gate.
func oneHourGate(itemID int64, oneHour map[int64]OneHourSnapshot, minNetMargin float64, taxRate float64) (prefilterExtras, bool) {
	m, _ := measureItem(MappingItem{ID: itemID}, nil, oneHour, taxRate)
	audit, ok := m.gate(minNetMargin)
	if !ok {
		return prefilterExtras{}, false
	}
	return audit.extras, true
}

// multiHourGate is the persistence gate over a window of hourly rows read
// from the market store. It keeps the item if it cleared the per-hour
// gates in at least PrefilterPassFraction of the hours it has data for.
// Each hour is priced at its AskQ/BidQ — the volume-weighted intra-hour
// quantile at PrefilterBidQuantile/1-PrefilterBidQuantile, the same
// statistic evaluate's own quoter (cleanLevel) takes off the cleaned 5m
// series — rather than AskVWAP/BidVWAP. A limit order sits and waits
// within the hour, so the tradeable edge is a quantile of the hour's
// dispersion, not its volume-weighted average: averaging collapses that
// dispersion, and for high-volume items (runes, ores) the averaged spread
// goes negative after tax even in hours where a real quantile edge existed
// throughout. The returned extras (spread/vol/edge_flow) are medians over
// only the PASSING hours, so MaxPrefilterItems's truncation ranks by
// representative edge rather than being dragged toward the 0.0 values of
// failing hours; the pass-fraction denominator still covers ALL rows.
// Callers only reach this once len(rows) >= PrefilterMinHistoryHours, so
// rows is never empty; and since PrefilterPassFraction > 0, this never
// returns ok=true with zero passing hours, so the medians are never taken
// over an empty slice.
//
// Because the margin floor is applied per hour, the passing set -- and so
// both the count and the medians MaxPrefilterItems ranks by -- depends on
// it. That is why a Personal profile re-runs this over retained hours
// (MinNetMarginCheck, AdmitPrefilter) rather than reusing a global result.
func multiHourGate(rows []store.HourlyMetric, minNetMargin float64, taxRate float64) (prefilterExtras, bool) {
	m := PrefilterMeasurement{PrefilterPath: prefilterPathMulti, Hours: make([]HourMeasurement, len(rows))}
	for i, r := range rows {
		m.Hours[i] = measureHour(r.AskQ, r.BidQ, float64(r.Volume), taxRate)
	}
	audit, ok := m.gate(minNetMargin)
	if !ok {
		return prefilterExtras{}, false
	}
	return audit.extras, true
}

// structuralReason preserves the Prefilter's blacklist, limit, members
// precedence using the named check verdicts.
func structuralReason(blacklist, members Check, limitOK bool) string {
	if !blacklist.Passed {
		return CheckBlacklist
	}
	if !limitOK {
		return "limit"
	}
	if !members.Passed {
		return CheckMembers
	}
	return ""
}

// rankAdmitted orders the gate survivors by EdgeFlow descending and
// truncates to MaxPrefilterItems, recording each audited item's rank.
// Stable sort, no extra tie-break: see Prefilter's doc comment.
func rankAdmitted(out []PrefilterItem, audits []PrefilterAudit, auditIndex map[int64]int) []PrefilterItem {
	rankByEdgeFlow(out)
	for rank, item := range out {
		if idx, ok := auditIndex[item.ID]; ok {
			audits[idx].PreMaxRank = rank + 1
			audits[idx].MaxAdmitted = rank < MaxPrefilterItems
		}
	}
	if len(out) > MaxPrefilterItems {
		out = out[:MaxPrefilterItems]
	}
	return out
}

// rankByEdgeFlow is the Prefilter's ranking: EdgeFlow descending, ties in
// input order (see Prefilter).
func rankByEdgeFlow(items []PrefilterItem) {
	sort.SliceStable(items, func(i, j int) bool { return items[i].EdgeFlow > items[j].EdgeFlow })
}

// Prefilter is the coarse cut of the full market down to items worth a
// timeseries fetch. See the package doc comment ("Two prefilter gates, not
// one") for the multi-hour-vs-single-snapshot selection rule.
//
// hstore may be nil, in which case every item falls back to the
// single-snapshot gate (`flip explain`, tests, a cold DB all take this
// path). now is unix seconds; pass clock.Now().
//
// The returned slice is sorted by EdgeFlow descending and truncated to
// MaxPrefilterItems, using a STABLE sort with no additional tie-break: on
// an edge_flow tie, survivors keep their relative order from `mapping`. Do
// not add an item-ID tie-break here — ties break on input order, which is
// NOT item-ID order (the wiki mapping is not id-sorted), so an ID-based
// tie-break would silently change which items survive the truncation
// whenever mapping order and ID order disagree.
func Prefilter(mapping []MappingItem, oneHour map[int64]OneHourSnapshot, cfg *config.Config, hstore MarketStore, now float64) ([]PrefilterItem, error) {
	hourly, err := PrefilterHistory(hstore, now)
	if err != nil {
		return nil, err
	}
	out, _ := PrefilterFromMetrics(mapping, oneHour, cfg, hourly, nil)
	return out, nil
}

// PrefilterHistory reads the hourly history the Prefilter's multi-hour gate
// counts: the PrefilterWindowHours ending at now, priced at
// PrefilterBidQuantile. A nil hstore reads nothing, and every item then
// takes the single-snapshot gate. It is Prefilter's own read, exposed so a
// caller that measures (MeasurePrefilter) rather than admits reads exactly
// the same window.
func PrefilterHistory(hstore MarketStore, now float64) (map[int64][]store.HourlyMetric, error) {
	if hstore == nil {
		return nil, nil
	}
	start := int64(now) - int64(PrefilterWindowHours*3600)
	return hstore.HourlyMetrics(start, int64(now), nil, PrefilterBidQuantile)
}

// PrefilterFromMetrics applies the complete prefilter to prepared hourly
// history and a one-hour fallback snapshot. It is the single admission core
// shared by the live wrapper and historical replay. The caller owns the time
// semantics of hourly; unlike Prefilter, this function performs no store
// read.
//
// Audit rows are produced only for IDs present in auditIDs. Their order is
// the corresponding order in mapping, independent of the EdgeFlow result
// order. A nil or empty auditIDs map therefore has no audit allocation cost
// proportional to the full mapping.
func PrefilterFromMetrics(
	mapping []MappingItem,
	oneHour map[int64]OneHourSnapshot,
	cfg *config.Config,
	hourly map[int64][]store.HourlyMetric,
	auditIDs map[int64]struct{},
) ([]PrefilterItem, []PrefilterAudit) {
	p := ConfigProfile(cfg)

	out := make([]PrefilterItem, 0, len(mapping))
	var audits []PrefilterAudit
	var auditIndex map[int64]int
	if len(auditIDs) > 0 {
		audits = make([]PrefilterAudit, 0, len(auditIDs))
		auditIndex = make(map[int64]int, len(auditIDs))
	}
	for _, item := range mapping {
		rows := hourly[item.ID]
		_, auditRequested := auditIDs[item.ID]
		if auditRequested {
			auditIndex[item.ID] = len(audits)
			audits = append(audits, PrefilterAudit{ItemID: item.ID, HistoryHours: len(rows)})
		}

		limitOK := item.Limit == nil || *item.Limit > 0
		structural := structuralReason(BlacklistCheck(item.ID, p), MembersCheck(item.Members, p), limitOK)
		if structural != "" && !auditRequested {
			continue
		}
		m, _ := measureItem(item, rows, oneHour, taxes.TaxRate)
		checks, gateAudit := admissionChecksWithAudit(m, p)
		structural = structuralReason(checks[0], checks[1], limitOK)
		if auditRequested {
			a := &audits[auditIndex[item.ID]]
			a.StructuralReason = structural
			a.PrefilterPath = gateAudit.extras.prefilterPath
			a.PassingHours = gateAudit.passing
			a.Denominator = gateAudit.denominator
			a.EdgeFlow = gateAudit.extras.edgeFlow
		}
		if structural != "" || !checks[2].Passed {
			continue
		}
		out = append(out, m.item(gateAudit))
	}
	return rankAdmitted(out, audits, auditIndex), audits
}

// MeasurePrefilter runs the Prefilter under GlobalAdmissionProfile and
// keeps its evidence instead of its verdict: one PrefilterMeasurement per
// item the global profile admits, in mapping order and NOT truncated to
// MaxPrefilterItems. Inputs are PrefilterFromMetrics's.
//
// Truncation is left to AdmitPrefilter on purpose. Which items survive
// MaxPrefilterItems depends on the profile twice over -- a narrower profile
// frees ranks, and its margin floor moves the passing-hour medians the
// ranking sorts by -- so a globally truncated set could be missing an item
// a Personal profile would have admitted.
func MeasurePrefilter(mapping []MappingItem, oneHour map[int64]OneHourSnapshot, hourly map[int64][]store.HourlyMetric) []PrefilterMeasurement {
	g := GlobalAdmissionProfile()
	out := make([]PrefilterMeasurement, 0, len(mapping))
	for _, item := range mapping {
		limitOK := item.Limit == nil || *item.Limit > 0
		if structuralReason(BlacklistCheck(item.ID, g), MembersCheck(item.Members, g), limitOK) != "" {
			continue
		}
		m, _ := measureItem(item, hourly[item.ID], oneHour, taxes.TaxRate)
		checks, _ := admissionChecksWithAudit(m, g)
		if !checks[2].Passed {
			continue
		}
		out = append(out, m)
	}
	return out
}

// MeasureItem retains one mapping item's Prefilter evidence with no
// admission decision: the same measurement MeasurePrefilter keeps for an
// item the global profile admits, but made for any item. A scheduler cycle
// measures every listed item this way, so an on-demand Quote of an item
// outside the Prefilter can still be checked against a Personal profile
// (ApplyPersonalProfile). rows is the item's own stored
// hourly history and oneHour the live fallback snapshot, as in
// MeasurePrefilter.
func MeasureItem(item MappingItem, rows []store.HourlyMetric, oneHour map[int64]OneHourSnapshot) PrefilterMeasurement {
	m, _ := measureItem(item, rows, oneHour, taxes.TaxRate)
	return m
}

// AdmitPrefilter applies p to measurements MeasurePrefilter made under the
// global profile: each item must pass every AdmissionChecks check (the
// margin floor recounted over its retained hours), and the survivors are
// ranked and truncated exactly as the Prefilter ranks them, by the
// passing-hour medians p's own floor produces. The result is identical to
// PrefilterFromMetrics run directly under p, without re-reading the market
// store.
func AdmitPrefilter(measurements []PrefilterMeasurement, p Profile) []PrefilterItem {
	return AdmitAtMargin(measurements, p.minNetMargin).Admit(p)
}

// MarginAdmission is the part of AdmitPrefilter that depends on a profile's
// margin floor alone: every measurement the floor admits, ranked and not yet
// truncated. Ranking takes three passing-hour medians per item, most of a
// Recommendation's work at production scale (#466), so a caller holding
// immutable measurements may build one per floor and share it between
// profiles. It is never written after AdmitAtMargin returns.
type MarginAdmission struct {
	minNetMargin float64
	ranked       []PrefilterItem
}

// AdmitAtMargin ranks the measurements minNetMargin admits, exactly as the
// Prefilter ranks them.
func AdmitAtMargin(measurements []PrefilterMeasurement, minNetMargin float64) *MarginAdmission {
	ranked := make([]PrefilterItem, 0, len(measurements))
	for _, m := range measurements {
		// admits is the cheap verdict; only an admitted item's medians rank.
		if !m.admits(minNetMargin) {
			continue
		}
		gateAudit, _ := m.gate(minNetMargin)
		ranked = append(ranked, m.item(gateAudit))
	}
	rankByEdgeFlow(ranked)
	return &MarginAdmission{minNetMargin: minNetMargin, ranked: ranked}
}

// Admit is AdmitPrefilter for p, whose margin floor must be the one a was
// built at: the ranked items p's blacklist and members checks also pass,
// truncated to MaxPrefilterItems. The ranking is a stable sort, so the
// items it keeps are in the order ranking them alone would give, and the
// result is exactly AdmitPrefilter's. It panics on another floor, which
// would be a different admission.
func (a *MarginAdmission) Admit(p Profile) []PrefilterItem {
	if p.minNetMargin != a.minNetMargin {
		panic(fmt.Sprintf("evaluate: admission at margin %v applied to a profile at %v", a.minNetMargin, p.minNetMargin))
	}
	out := make([]PrefilterItem, 0, min(len(a.ranked), MaxPrefilterItems))
	for _, item := range a.ranked {
		if len(out) == MaxPrefilterItems {
			break
		}
		if p.blacklisted(item.ID) || !p.membersAllowed(item.Members) {
			continue
		}
		out = append(out, item)
	}
	return out
}
