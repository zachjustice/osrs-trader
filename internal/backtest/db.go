package backtest

import (
	"context"
	"fmt"
	"sort"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/series"
	"github.com/zachjustice/osrs-trader/internal/store"
	"github.com/zachjustice/osrs-trader/internal/wiki"
)

const dbNote = "Note: 5m-bucket replay from collected data (no staleness/divergence " +
	"checks); 1h series synthesized from the same 5m data. Calibration check, not a P&L forecast."

// aggregate1h rolls 5m buckets up into 1h buckets (VWAP per side, summed
// volume) via series.VWAPHour with fallbackMean=false: an hour whose
// buckets are priced but carry zero volume is DROPPED entirely
// (hasPrice=false) rather than falling back to a plain mean of prices.
// This is a deliberate, narrower policy than series.MarketSeries.To1h
// (which does fall back to a mean, see its own doc comment) — the two
// rollups answer different questions and must not be unified: To1h backs
// live estimation, where a priced-but-quiet hour should still carry
// SOME level; this backs a historical replay's synthesized "1h as of that
// cycle" series, where a genuinely untraded hour should look exactly like
// it looked at the time, not have a level manufactured for it.
func aggregate1h(rows5m []series.Row) []series.Row {
	byHour := map[int64][]series.Row{}
	for _, b := range rows5m {
		hourTS := b.Timestamp - (b.Timestamp % bucketSeconds1h)
		byHour[hourTS] = append(byHour[hourTS], b)
	}
	hours := make([]int64, 0, len(byHour))
	for h := range byHour {
		hours = append(hours, h)
	}
	sort.Slice(hours, func(i, j int) bool { return hours[i] < hours[j] })

	vwapSide := func(rows []series.Row, price, vol func(series.Row) *float64) (*float64, float64) {
		var prices, vols []float64
		for _, r := range rows {
			p := price(r)
			if p == nil {
				continue
			}
			v := 0.0
			if vp := vol(r); vp != nil {
				v = *vp
			}
			prices = append(prices, *p)
			vols = append(vols, v)
		}
		px, ok, v := series.VWAPHour(prices, vols, false)
		if !ok {
			return nil, 0.0
		}
		return &px, v
	}

	out := make([]series.Row, 0, len(hours))
	for _, h := range hours {
		rows := byHour[h]
		high, highVol := vwapSide(rows,
			func(r series.Row) *float64 { return r.AvgHighPrice },
			func(r series.Row) *float64 { return r.HighPriceVolume })
		low, lowVol := vwapSide(rows,
			func(r series.Row) *float64 { return r.AvgLowPrice },
			func(r series.Row) *float64 { return r.LowPriceVolume })
		hv, lv := highVol, lowVol
		out = append(out, series.Row{
			Timestamp: h, AvgHighPrice: high, AvgLowPrice: low,
			HighPriceVolume: &hv, LowPriceVolume: &lv,
		})
	}
	return out
}

// toSeriesRows adapts store.SeriesPoint (market.db's row shape) to
// series.Row, widening the integer price/volume columns to float64 as
// series.MarketSeries requires.
func toSeriesRows(pts []store.SeriesPoint) []series.Row {
	out := make([]series.Row, len(pts))
	for i, p := range pts {
		r := series.Row{Timestamp: p.Timestamp}
		if p.AvgLowPrice != nil {
			v := float64(*p.AvgLowPrice)
			r.AvgLowPrice = &v
		}
		if p.AvgHighPrice != nil {
			v := float64(*p.AvgHighPrice)
			r.AvgHighPrice = &v
		}
		lv := float64(p.LowPriceVolume)
		r.LowPriceVolume = &lv
		hv := float64(p.HighPriceVolume)
		r.HighPriceVolume = &hv
		out[i] = r
	}
	return out
}

// runDB replays SourceDB: the item universe is whatever internal/store has
// actually collected, picked by volume and replayed offline with no
// network dependency except one /mapping fetch for names/buy limits.
//
// Item order: ascending item ID. store.LoadAllSeries's SQL orders by
// item_id ASC regardless of the order TopItemsByVolume selected the set in
// (volume descending) -- ORDER BY item_id ASC, ts ASC. The SELECTION uses
// volume; the ITERATION order that decides who still gets a slot once a
// cycle's n_slots budget runs out does not.
func runDB(ctx context.Context, cfg *config.Config, topN int, endTS *int64, trace bool, relativeTouch, wideGrid bool, itemIDsOverride []int64, rankByScore bool) (*Result, error) {
	return runDBWithStart(ctx, cfg, topN, nil, endTS, nil, trace, relativeTouch, wideGrid, itemIDsOverride, rankByScore)
}

// lastDecisionTS caps the decision grid's right edge; see replayWithStart,
// which owns the semantics and the refusal when the data cannot cover it.
// It is deliberately NOT folded into the coverage check above: that gate is
// about the DATA span, this one is about the grid the caller asked for.
func runDBWithStart(ctx context.Context, cfg *config.Config, topN int, startTS, endTS, lastDecisionTS *int64, trace bool, relativeTouch, wideGrid bool, itemIDsOverride []int64, rankByScore bool) (*Result, error) {
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	defer st.Close()

	summary, err := st.DerivedCoverageSummary(0)
	if err != nil {
		return nil, err
	}
	if summary.WindowCount == 0 || summary.FirstTS == nil {
		return nil, &InsufficientDataError{fmt.Sprintf(
			"No collected data in %s. Run `flip collect` first.", cfg.DBPath)}
	}
	firstTS := *summary.FirstTS
	lastTS := *summary.LastTS
	if endTS != nil && *endTS < lastTS {
		lastTS = *endTS
	}
	spanHours := float64(lastTS-firstTS) / 3600.0
	neededHours := evaluate.LookbackHours + cfg.HorizonHours + cfg.SellWindowHours
	if spanHours < neededHours {
		return nil, &InsufficientDataError{fmt.Sprintf(
			"DB coverage too short: %.1fh collected, need >= %.1fh (lookback + horizon + sell_window).",
			spanHours, neededHours)}
	}

	itemIDs := itemIDsOverride
	if itemIDs == nil {
		itemIDs, err = st.TopItemsByVolume(firstTS, lastTS, topN)
		if err != nil {
			return nil, err
		}
	}
	if len(itemIDs) == 0 {
		return nil, &InsufficientDataError{"No items with volume in the collected range."}
	}

	seriesByItem, err := st.LoadAllSeries(itemIDs, &firstTS, &lastTS)
	if err != nil {
		return nil, err
	}

	orderedIDs := make([]int64, 0, len(seriesByItem))
	for id := range seriesByItem {
		orderedIDs = append(orderedIDs, id)
	}
	sort.Slice(orderedIDs, func(i, j int) bool { return orderedIDs[i] < orderedIDs[j] })

	// The only network call: /mapping (cached ~3 days) for names/limits.
	wc, err := wiki.NewClient(cfg.CacheDir, cfg.UserAgent, cfg.Concurrency)
	if err != nil {
		return nil, err
	}
	mappingRaw, err := wc.Mapping(ctx)
	if err != nil {
		return nil, err
	}
	mapping, err := decodeMapping(mappingRaw)
	if err != nil {
		return nil, err
	}
	mapByID := make(map[int64]evaluate.MappingItem, len(mapping))
	for _, m := range mapping {
		mapByID[m.ID] = m
	}

	items := make([]itemSeries, 0, len(orderedIDs))
	for _, id := range orderedIDs {
		m, ok := mapByID[id]
		// Missing from the mapping, or a falsy (nil or exactly zero) buy
		// limit, drops the item. This is a falsy-on-zero-or-nil check, NOT a
		// "<= 0" check: a negative limit (never seen in practice) would NOT
		// be dropped here.
		if !ok || m.Limit == nil || *m.Limit == 0 {
			continue
		}
		rows5m := toSeriesRows(seriesByItem[id])
		items = append(items, itemSeries{
			Meta:      evaluate.ItemMeta{ID: m.ID, Name: m.Name, Limit: *m.Limit, Members: m.Members},
			Buckets5m: rows5m,
			Buckets1h: aggregate1h(rows5m),
		})
	}
	if len(items) == 0 {
		return nil, &InsufficientDataError{"None of the top DB items are flippable (no buy limit)."}
	}

	note := dbNote
	if relativeTouch {
		note = "Experiment: relative buy-touch estimator. " + dbNote
	} else if wideGrid {
		note = "Experiment: wide spread-anchored price grid. " + dbNote
	}
	return replayWithStart(items, cfg, startTS, endTS, lastDecisionTS, trace, note, relativeTouch, wideGrid, rankByScore)
}
