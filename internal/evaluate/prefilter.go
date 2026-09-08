package evaluate

import (
	"sort"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/store"
	"github.com/zachjustice/osrs-trader/internal/taxes"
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

// hourGate evaluates one hour's ALREADY-PRICED levels against the
// prefilter gates. high/low are whatever price each caller chose for that
// hour's ask/bid — oneHourGate passes the wiki /1h VWAP, multiHourGate
// passes a volume-weighted intra-hour quantile (see multiHourGate's doc
// comment for why they differ) — hourGate itself is agnostic to which
// statistic produced them. Either may be nil, or zero, when that side did
// not trade (a zero price is treated the same as no price at all). A
// one-sided or non-positive hour is untradeable and never passes. The gate
// is: volume >= MinHourlyVolume, edge-flow >= MinHourlyEdgeGP, net margin
// >= cfg.MinNetMargin — identical for both callers, and identical to the
// single-snapshot prefilter's own gate, factored out so it can be applied
// per hour to measure persistence.
func hourGate(high, low *float64, vol float64, cfg *config.Config, taxRate float64) hourGateResult {
	if high == nil || *high == 0 || low == nil || *low <= 0 {
		return hourGateResult{0, 0, false}
	}
	edgeGP := *high - *low - *high*taxRate
	edgeFlow := vol * edgeGP
	margin := edgeGP / *low
	passes := vol >= MinHourlyVolume && edgeFlow >= MinHourlyEdgeGP && margin >= cfg.MinNetMargin
	return hourGateResult{(*high - *low) / *low, edgeFlow, passes}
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

// oneHourGate is the original single-snapshot gate: the live path (no
// market store) and the thin-history fallback. It prices the hour at the
// wiki /1h endpoint's own avgHighPrice/avgLowPrice — an hourly VWAP, not a
// quantile — because that endpoint reports only one average per side and
// carries no intra-hour buckets to take a quantile of. This is a
// deliberately weaker question than multiHourGate asks (see its doc
// comment): oneHourGate exists for the case where there simply isn't
// enough stored history to ask the stronger one. ok is false if the item
// is absent from oneHour or fails the gate.
func oneHourGate(itemID int64, oneHour map[int64]OneHourSnapshot, cfg *config.Config, taxRate float64) (prefilterExtras, bool) {
	audit, ok := oneHourGateAudit(itemID, oneHour, cfg, taxRate)
	if !ok {
		return prefilterExtras{}, false
	}
	return audit.extras, true
}

func oneHourGateAudit(itemID int64, oneHour map[int64]OneHourSnapshot, cfg *config.Config, taxRate float64) (prefilterGateAudit, bool) {
	h, present := oneHour[itemID]
	if !present {
		return prefilterGateAudit{extras: prefilterExtras{prefilterPath: "1h"}}, false
	}
	vol := h.HighPriceVolume + h.LowPriceVolume
	res := hourGate(h.AvgHighPrice, h.AvgLowPrice, vol, cfg, taxRate)
	audit := prefilterGateAudit{
		extras: prefilterExtras{
			spread1h:      res.spread,
			vol1h:         vol,
			edgeFlow:      res.edgeFlow,
			prefilterPath: "1h",
		},
		denominator: 1,
	}
	if !res.passes {
		return audit, false
	}
	audit.passing = 1
	return audit, true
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
func multiHourGate(rows []store.HourlyMetric, cfg *config.Config, taxRate float64) (prefilterExtras, bool) {
	audit, ok := multiHourGateAudit(rows, cfg, taxRate)
	if !ok {
		return prefilterExtras{}, false
	}
	return audit.extras, true
}

func multiHourGateAudit(rows []store.HourlyMetric, cfg *config.Config, taxRate float64) (prefilterGateAudit, bool) {
	var passingEdgeFlows, passingVols, passingSpreads []float64
	passes := 0
	for _, r := range rows {
		vol := float64(r.Volume)
		res := hourGate(r.AskQ, r.BidQ, vol, cfg, taxRate)
		if res.passes {
			passingEdgeFlows = append(passingEdgeFlows, res.edgeFlow)
			passingVols = append(passingVols, vol)
			passingSpreads = append(passingSpreads, res.spread)
			passes++
		}
	}
	audit := prefilterGateAudit{
		extras:      prefilterExtras{prefilterPath: "multi"},
		passing:     passes,
		denominator: len(rows),
	}
	if passes > 0 {
		audit.extras.spread1h = median(passingSpreads)
		audit.extras.vol1h = median(passingVols)
		audit.extras.edgeFlow = median(passingEdgeFlows)
	}
	if float64(passes)/float64(len(rows)) < PrefilterPassFraction {
		return audit, false
	}
	return audit, true
}

func prefilterGateAuditForItem(
	itemID int64,
	rows []store.HourlyMetric,
	oneHour map[int64]OneHourSnapshot,
	cfg *config.Config,
) (prefilterGateAudit, bool) {
	if len(rows) >= PrefilterMinHistoryHours {
		return multiHourGateAudit(rows, cfg, taxes.TaxRate)
	}
	// Thin (or absent) market-db history -> the live single-snapshot gate.
	// Do not drop an item merely because its history is short.
	return oneHourGateAudit(itemID, oneHour, cfg, taxes.TaxRate)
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
	var hourly map[int64][]store.HourlyMetric
	if hstore != nil {
		start := int64(now) - int64(PrefilterWindowHours*3600)
		h, err := hstore.HourlyMetrics(start, int64(now), nil, PrefilterBidQuantile)
		if err != nil {
			return nil, err
		}
		hourly = h
	}
	out, _ := PrefilterFromMetrics(mapping, oneHour, cfg, hourly, nil)
	return out, nil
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
	blacklist := make(map[int64]struct{}, len(cfg.BlacklistIDs))
	for _, id := range cfg.BlacklistIDs {
		blacklist[id] = struct{}{}
	}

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

		structuralReason := ""
		if _, blacklisted := blacklist[item.ID]; blacklisted {
			structuralReason = "blacklist"
		}
		var limit int64
		if item.Limit == nil {
			// Missing limit (not a bad/negative one) -> unknown, not
			// untradeable. Give it the safe default instead of dropping
			// it.
			limit = DefaultBuyLimit
		} else if *item.Limit <= 0 {
			if structuralReason == "" {
				structuralReason = "limit"
			}
		} else {
			limit = *item.Limit
		}
		if item.Members && !cfg.Members && structuralReason == "" {
			structuralReason = "members"
		}
		if structuralReason != "" {
			if auditRequested {
				gateAudit, _ := prefilterGateAuditForItem(item.ID, rows, oneHour, cfg)
				a := &audits[auditIndex[item.ID]]
				a.StructuralReason = structuralReason
				a.PrefilterPath = gateAudit.extras.prefilterPath
				a.PassingHours = gateAudit.passing
				a.Denominator = gateAudit.denominator
				a.EdgeFlow = gateAudit.extras.edgeFlow
			}
			continue
		}

		gateAudit, ok := prefilterGateAuditForItem(item.ID, rows, oneHour, cfg)
		if auditRequested {
			a := &audits[auditIndex[item.ID]]
			a.PrefilterPath = gateAudit.extras.prefilterPath
			a.PassingHours = gateAudit.passing
			a.Denominator = gateAudit.denominator
			a.EdgeFlow = gateAudit.extras.edgeFlow
		}
		if !ok {
			continue
		}
		out = append(out, PrefilterItem{
			ID: item.ID, Name: item.Name, Limit: limit, Members: item.Members,
			Spread1h: gateAudit.extras.spread1h, Vol1h: gateAudit.extras.vol1h, EdgeFlow: gateAudit.extras.edgeFlow,
			PrefilterPath: gateAudit.extras.prefilterPath,
		})
	}

	// Stable sort, no extra tie-break: see the doc comment above.
	sort.SliceStable(out, func(i, j int) bool { return out[i].EdgeFlow > out[j].EdgeFlow })
	for rank, item := range out {
		if idx, ok := auditIndex[item.ID]; ok {
			audits[idx].PreMaxRank = rank + 1
			audits[idx].MaxAdmitted = rank < MaxPrefilterItems
		}
	}
	if len(out) > MaxPrefilterItems {
		out = out[:MaxPrefilterItems]
	}
	return out, audits
}
