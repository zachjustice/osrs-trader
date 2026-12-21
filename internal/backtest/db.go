package backtest

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

const dbNote = "Note: 5m-bucket replay from collected data (no staleness check); " +
	"1h series synthesized from the same 5m data. Calibration check, not a P&L forecast."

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
// item_id ASC regardless of the order buildTopVolumeSchedule selected the
// set in (volume descending) -- ORDER BY item_id ASC, ts ASC. The SELECTION uses
// volume; the ITERATION order that decides who still gets a slot once a
// cycle's n_slots budget runs out does not.
func runDB(ctx context.Context, cfg *config.Config, topN int, endTS *int64, trace bool, exp evaluate.Experiment, itemIDsOverride []int64, rankByScore bool) (*Result, error) {
	return runDBWithStart(ctx, cfg, topN, nil, endTS, nil, nil, trace, exp, itemIDsOverride, rankByScore, replayExports{}, nil)
}

// loadDBItems fetches market.db's 5m rows for ids plus /mapping (the
// current names/buy limits or a comparison's pinned copy),
// and assembles the itemSeries the replay loop scores.
// Missing-from-mapping, zero/nil-buy-limit and rowless items are dropped,
// and the returned map names the reason (ReasonNotInMapping,
// evaluate.CheckLimit or ReasonNoHistory) for each requested ID that was; the returned slice is ordered by
// ascending item ID regardless of the order ids arrived in (see runDB's doc
// comment for why iteration order must stay independent of the volume
// selection order).
func loadDBItems(ctx context.Context, cfg *config.Config, st *store.Store, ids []int64, firstTS, lastTS int64, pinnedMapping []evaluate.MappingItem, shared *comparisonInputs) ([]itemSeries, map[int64]string, error) {
	seriesByItem, err := shared.histories(st, ids, firstTS, lastTS)
	if err != nil {
		return nil, nil, err
	}

	orderedIDs := make([]int64, 0, len(seriesByItem))
	for id := range seriesByItem {
		orderedIDs = append(orderedIDs, id)
	}
	sort.Slice(orderedIDs, func(i, j int) bool { return orderedIDs[i] < orderedIDs[j] })

	mapping, err := replayMapping(ctx, cfg, pinnedMapping)
	if err != nil {
		return nil, nil, err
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
		history := seriesByItem[id]
		items = append(items, itemSeries{
			Meta:      evaluate.ItemMeta{ID: m.ID, Name: m.Name, Limit: *m.Limit, Members: m.Members},
			Buckets5m: history.five,
			Buckets1h: history.hourly,
		})
	}

	loaded := make(map[int64]struct{}, len(items))
	for _, it := range items {
		loaded[it.Meta.ID] = struct{}{}
	}
	dropped := make(map[int64]string)
	for _, id := range ids {
		if _, ok := loaded[id]; ok {
			continue
		}
		m, mapped := mapByID[id]
		switch {
		case !mapped:
			dropped[id] = ReasonNotInMapping
		case m.Limit == nil || *m.Limit == 0:
			dropped[id] = evaluate.CheckLimit
		default:
			dropped[id] = ReasonNoHistory
		}
	}
	return items, dropped, nil
}

// topVolumeWindow accumulates per-item traded volume over a sliding time
// window fed by one ascending pass of store.ScanBucketVolumes.
//
// rows is the window's buckets in arrival (ts-ascending) order and head is
// where the live window starts, so eviction is a pointer move; byItem holds
// the running total per item. count is not redundant with volume: a bucket
// whose volume is zero still makes the item PRESENT in the window, and the
// GROUP BY this replaced returned exactly those items too. An item's entry
// is dropped only when its last bucket leaves the window.
type topVolumeWindow struct {
	rows   []store.BucketVolume
	head   int
	byItem map[int64]windowItem
}

type windowItem struct {
	volume int64
	count  int
}

func newTopVolumeWindow() *topVolumeWindow {
	return &topVolumeWindow{byItem: make(map[int64]windowItem)}
}

func (w *topVolumeWindow) add(bv store.BucketVolume) {
	w.rows = append(w.rows, bv)
	item := w.byItem[bv.ItemID]
	item.volume += bv.Volume
	item.count++
	w.byItem[bv.ItemID] = item
}

// evictBefore drops every bucket stamped strictly before lo, KEEPING one
// stamped exactly at lo: the window it reproduces is `ts BETWEEN lo AND
// epoch-1`, whose left edge is inclusive and whose right edge is not. The
// two edges are deliberately asymmetric and TestTopVolumeScheduleMatchesPerEpochSQL
// seeds a bucket that lands on each of them.
//
// lo only ever moves forward (epochs ascend), so the discarded prefix is
// compacted away once it is the larger half, keeping the backing array
// proportional to one window rather than to the whole scan.
func (w *topVolumeWindow) evictBefore(lo int64) {
	for w.head < len(w.rows) && w.rows[w.head].TS < lo {
		bv := w.rows[w.head]
		item := w.byItem[bv.ItemID]
		item.volume -= bv.Volume
		item.count--
		if item.count == 0 {
			delete(w.byItem, bv.ItemID)
		} else {
			w.byItem[bv.ItemID] = item
		}
		w.head++
	}
	if w.head > len(w.rows)/2 {
		w.rows = append(w.rows[:0], w.rows[w.head:]...)
		w.head = 0
	}
}

// topN returns the n highest-volume item IDs currently in the window,
// highest first, ties broken by ascending item ID.
//
// The ordering, the tie-break and n's edge cases reproduce the
// `ORDER BY vol DESC, item_id ASC LIMIT ?` this replaced EXACTLY, including
// SQLite's reading of the limit: n == 0 selects nothing, and a negative n is
// no limit at all. Nothing in this package passes a negative n; the
// behaviour is matched rather than rejected so the swap stays a pure no-op.
func (w *topVolumeWindow) topN(n int) []int64 {
	if n == 0 || len(w.byItem) == 0 {
		return nil
	}
	type ranked struct{ id, volume int64 }
	entries := make([]ranked, 0, len(w.byItem))
	for id, item := range w.byItem {
		entries = append(entries, ranked{id: id, volume: item.volume})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].volume != entries[j].volume {
			return entries[i].volume > entries[j].volume
		}
		return entries[i].id < entries[j].id
	})
	if n > 0 && len(entries) > n {
		entries = entries[:n]
	}
	out := make([]int64, len(entries))
	for i, e := range entries {
		out[i] = e.id
	}
	return out
}

// buildTopVolumeSchedule computes the causal top-volume candidate schedule
// on HOURLY EPOCHS: for each epoch from firstEpoch through lastEpoch, the
// topN item IDs by summed traded volume over the trailing LookbackHours
// window ending at epoch-1 (never the epoch itself -- a row stamped at the
// decision instant is not prior evidence), clamped on the left to firstTS.
// It also returns the union of every epoch's IDs, ascending, for the
// caller's bulk series load, and the ordered epoch keys, which are what
// scheduleSHA256 hashes -- the union's SIZE cannot distinguish two arms that
// offered the same items in a different per-epoch order.
//
// The ranking is computed from ONE ascending scan of the buckets the whole
// schedule spans, slid forward epoch by epoch, rather than one GROUP BY per
// epoch. The two agree exactly -- same window bounds, same tie-break, same
// treatment of an item whose buckets are all zero-volume -- and
// TestTopVolumeScheduleMatchesPerEpochSQL pins that against the query this
// replaced. It is purely a cost fix: the per-epoch form re-read each bucket
// once per epoch whose lookback covered it, about 257s of SQL on a default
// full-store replay.
//
// The epoch grid, not the cycle grid, is what makes the schedule keyable:
// cycle starts step by cfg.HorizonHours, so keying on them made the whole
// candidate universe -- and with it Result.UniverseSize -- move with the
// horizon, which is precisely the parameter a horizon sweep varies. Six
// arms over one span produced three different universes and the sweep's
// comparability check refused to summarise them. Hourly keying is what
// buildHistoricalAdmission already does for --universe prefilter, and the
// two modes must agree or a sweep cannot compare across them.
//
// Extracted out of runDBWithStart so the no-lookahead property (an early
// epoch's schedule cannot change when a later bucket is appended to the
// store) can be pinned directly against a store.Store in db_test.go without
// a live /mapping fetch.
func buildTopVolumeSchedule(st *store.Store, firstEpoch, lastEpoch, firstTS int64, topN int) (map[int64][]int64, []int64, []int64, error) {
	schedule, union, epochs, _, err := buildTopVolumeRanking(st, firstEpoch, lastEpoch, firstTS, topN, false, nil)
	return schedule, union, epochs, err
}

// buildTopVolumeRanking is buildTopVolumeSchedule plus, when keepRanking is
// set, every epoch's FULL volume ranking -- the top-N cut and everything it
// truncated -- for the decision export. The schedule is unchanged by it.
// Items in exclude are never ranked (Options.ExcludeItemIDs).
func buildTopVolumeRanking(st *store.Store, firstEpoch, lastEpoch, firstTS int64, topN int, keepRanking bool, exclude []int64) (map[int64][]int64, []int64, []int64, map[int64][]int64, error) {
	lookbackS := int64(evaluate.LookbackHours * 3600)
	epochs := hourlyEpochs(firstEpoch, lastEpoch)
	schedule := make(map[int64][]int64, len(epochs))
	unionSet := make(map[int64]struct{})
	var ranking map[int64][]int64
	if keepRanking {
		ranking = make(map[int64][]int64, len(epochs))
	}

	windowStart := func(epoch int64) int64 {
		lo := epoch - lookbackS
		if lo < firstTS {
			lo = firstTS
		}
		return lo
	}
	window := newTopVolumeWindow()
	next := 0
	emit := func(epoch int64) {
		window.evictBefore(windowStart(epoch))
		ids := window.topN(topN)
		if keepRanking {
			ranking[epoch] = window.topN(-1)
		}
		schedule[epoch] = ids
		for _, id := range ids {
			unionSet[id] = struct{}{}
		}
	}

	if len(epochs) > 0 {
		// Scan exactly the buckets some epoch's window can reach: from the
		// first epoch's (already firstTS-clamped) left edge through the last
		// epoch's exclusive right edge. An empty range is legitimate -- a
		// single epoch whose window is clamped shut has no prior evidence and
		// gets no candidates, which is what the per-epoch query returned too.
		err := st.ScanBucketVolumes(windowStart(epochs[0]), epochs[len(epochs)-1]-1, func(bv store.BucketVolume) error {
			// Buckets arrive in ascending ts, so once one lands at or after an
			// epoch, that epoch's window (which ends at epoch-1) is complete.
			for next < len(epochs) && epochs[next] <= bv.TS {
				emit(epochs[next])
				next++
			}
			if slices.Contains(exclude, bv.ItemID) {
				return nil
			}
			window.add(bv)
			return nil
		})
		if err != nil {
			return nil, nil, nil, nil, err
		}
		for ; next < len(epochs); next++ {
			emit(epochs[next])
		}
	}
	union := make([]int64, 0, len(unionSet))
	for id := range unionSet {
		union = append(union, id)
	}
	sort.Slice(union, func(i, j int) bool { return union[i] < union[j] })
	return schedule, union, epochs, ranking, nil
}

// lastDecisionTS caps the decision grid's right edge; see replayWithStart,
// which owns the semantics and the refusal when the data cannot cover it.
// It is deliberately NOT folded into the coverage check above: that gate is
// about the DATA span, this one is about the grid the caller asked for.
//
// itemIDsOverride bypasses volume selection entirely and replays exactly
// that panel, unchanged across every cycle -- it is a caller-stated
// experiment universe, not a claim about what was historically liquid, so
// there is nothing for per-cycle selection to do.
//
// Otherwise the candidate universe is picked PER HOUR: each hourly epoch
// ranks items by summed traded volume over the trailing LookbackHours
// window ending at epoch-1 (not the epoch -- a row stamped at the decision
// instant is not prior evidence), and a cycle takes the entry for the hour
// it falls in, so a cycle's candidates can never depend on volume that
// occurs after that hour started. This was formerly a single whole-span
// top-by-volume query over [firstTS, lastTS], which let volume anywhere in
// the replay -- including after an early cycle -- decide whether that early
// cycle even loaded an item.
//
// It was then briefly keyed on the exact cycle start, which fixed that but
// made the universe move with cfg.HorizonHours; see buildTopVolumeSchedule
// for why the epoch grid is the keying both DB modes must share. Selection
// is slightly staler for a sub-hourly horizon -- a cycle at 10:45 uses the
// ranking window ending at 09:59:59 -- which is strictly MORE conservative,
// and it is a universe rule, not the trade ranking: each cycle still
// evaluates and ranks on its own t0-sliced history.
//
// A consequence worth stating: the decision grid is now built from COLLECTED
// COVERAGE, before any item is loaded, exactly as runDBPrefilter already
// did. It used to come from the span of the selected panel's own buckets
// (replayWithStart derives it from the items handed to it), so the replay
// period -- and whether the command refused at all -- moved with whichever
// items the whole-span volume cut happened to pick. Per-cycle selection has
// no single panel to derive a grid from, so that coupling cannot be kept.
// The visible effect is at a small --top-n on a store whose highest-volume
// items were collected over a short sub-span: that used to refuse with "Not
// enough history to backtest" measured on the panel, and now runs the grid
// the coverage supports, with cycles whose candidates have no prior history
// simply evaluating nothing. The coverage span gate above is still the one
// refusal. At the default --top-n 75 over a panel smaller than the cut,
// nothing changes -- no truncation binds and the two grids coincide.
//
// The --item-ids path keeps the old panel-derived grid via replayWithStart:
// there the caller stated the panel, so its span IS the requested period.
//
// A non-nil sched replaces all of that with the controlled clock, for both
// universes: the caller's decisions, checked against the collected span
// (controlledGrid), and a cutoff that is also the last bucket loaded, so no
// outcome can read past it however the windows are set.
//
// Every path hands the replay the collection record over its decisions and
// outcomes (dbEvidence), which is what makes the population causal: a
// candidate is never skipped for having no rows after its decision, and its
// outcome is labelled no-fill or unknown from that record. A decision export
// additionally builds each decision's admission rows.
func runDBWithStart(ctx context.Context, cfg *config.Config, topN int, startTS, endTS, lastDecisionTS *int64, sched *Schedule, trace bool, exp evaluate.Experiment, itemIDsOverride []int64, rankByScore bool, exports replayExports, mapping []evaluate.MappingItem) (*Result, error) {
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	defer st.Close()

	summary, err := exports.shared.coverage(st)
	if err != nil {
		return nil, err
	}
	if summary.WindowCount == 0 || summary.FirstTS == nil {
		return nil, &InsufficientDataError{fmt.Sprintf(
			"No collected data in %s. Run `flip collect` first.", cfg.DBPath)}
	}
	firstTS := *summary.FirstTS
	lastTS := *summary.LastTS

	var grid decisionGrid
	if sched != nil {
		// The span check below is horizon-dependent, so it would refuse one
		// arm of a comparison and not the other; the controlled clock states
		// its own requirements instead.
		grid, err = controlledGrid(*sched, firstTS, lastTS, nil)
		if err != nil {
			return nil, err
		}
		lastTS = grid.clock.CutoffTS
	} else {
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
	}

	note := dbNote

	if itemIDsOverride != nil {
		items, dropped, err := loadDBItems(ctx, cfg, st, itemIDsOverride, firstTS, lastTS, mapping, exports.shared)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			return nil, &InsufficientDataError{"None of the top DB items are flippable (no buy limit)."}
		}
		if sched == nil {
			grid, err = gridForItems(items, cfg, startTS, endTS, lastDecisionTS)
			if err != nil {
				return nil, err
			}
		}
		db, err := collectionEvidence(st, cfg, grid, exports)
		if err != nil {
			return nil, err
		}
		if exports.decisions {
			db.admissionAt = panelAdmission(itemIDsOverride, dropped)
		}
		return replayOnGrid(items, cfg, grid, trace, note, exp, rankByScore, nil, nil, len(items), db)
	}

	if sched == nil {
		grid, err = buildDecisionGrid(firstTS, lastTS, cfg, startTS, lastDecisionTS, nil, false)
		if err != nil {
			return nil, err
		}
	}

	firstEpoch, lastEpoch := scheduleEpochRange(grid, startTS, lastDecisionTS)
	key := scheduleKey{mode: UniverseTopVolume, first: firstEpoch, last: lastEpoch, topN: topN}
	admission, err := exports.shared.schedule(key, exports.exclude, exports.decisions, func() (*historicalAdmission, error) {
		schedule, unionIDs, epochs, ranking, err := buildTopVolumeRanking(st, firstEpoch, lastEpoch, firstTS, topN, exports.decisions, exports.exclude)
		if err != nil {
			return nil, err
		}
		return &historicalAdmission{byEpoch: schedule, union: unionIDs, ranking: ranking, summary: AdmissionSummary{SHA256: scheduleSHA256(epochs, schedule)}}, nil
	})
	if err != nil {
		return nil, err
	}
	unionIDs := admission.union
	if len(unionIDs) == 0 {
		return nil, &InsufficientDataError{"No items with volume in the collected range."}
	}

	items, dropped, err := loadDBItems(ctx, cfg, st, unionIDs, firstTS, lastTS, mapping, exports.shared)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, &InsufficientDataError{"None of the top DB items are flippable (no buy limit)."}
	}

	db, err := collectionEvidence(st, cfg, grid, exports)
	if err != nil {
		return nil, err
	}
	if exports.decisions {
		db.admissionAt = topVolumeAdmission(admission.ranking, topN, dropped)
		db.epochOf = floorToHour
	}
	res, err := replayOnGrid(items, cfg, grid, trace, note, exp, rankByScore, admission.byEpoch, floorToHour, len(unionIDs), db)
	if err != nil {
		return nil, err
	}
	universeSHA := admission.summary.SHA256
	res.UniverseSHA256 = &universeSHA
	return res, nil
}

// collectionEvidence reads the collection record a DB replay labels its
// outcomes from: every collected five-minute timestamp from the grid's
// first decision through its accounting boundary. It carries the export's
// conservation request and boundary valuation with it.
func collectionEvidence(st *store.Store, cfg *config.Config, grid decisionGrid, exports replayExports) (*dbEvidence, error) {
	collected, err := st.CoveredWindows(grid.CycleStarts[0], gridBoundaryTS(grid, cfg), 0)
	if err != nil {
		return nil, err
	}
	return &dbEvidence{evaluations: exports.evaluations, collected: collected, conservation: exports.conservation, mark: exports.mark,
		fillRate: exports.fillRate, personal: exports.personal}, nil
}

// topVolumeAdmission exports a top-volume decision's admission: the epoch's
// whole trailing-volume ranking, cut at topN, with any item inside the cut
// that could not be loaded rejected for the reason loadDBItems gave. That
// item still holds its rank, exactly as it holds a schedule slot.
func topVolumeAdmission(ranking map[int64][]int64, topN int, dropped map[int64]string) func(int64) []DecisionItem {
	return func(cycleTS int64) []DecisionItem {
		ranked := ranking[floorToHour(cycleTS)]
		out := make([]DecisionItem, len(ranked))
		for i, id := range ranked {
			row := DecisionItem{ItemID: id, Rank: i + 1, Admission: AdmissionAdmitted}
			switch reason, isDropped := dropped[id]; {
			case i >= topN:
				row.Admission, row.AdmissionReason = AdmissionTruncated, ReasonTopN
			case isDropped:
				row.Admission, row.AdmissionReason = AdmissionRejected, reason
			}
			out[i] = row
		}
		return out
	}
}

// panelAdmission exports an --item-ids panel's admission, the same at every
// decision: each stated item, ascending, admitted unless it could not be
// loaded.
func panelAdmission(ids []int64, dropped map[int64]string) func(int64) []DecisionItem {
	unique := make([]int64, 0, len(ids))
	seen := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			unique = append(unique, id)
		}
	}
	sort.Slice(unique, func(i, j int) bool { return unique[i] < unique[j] })
	return func(int64) []DecisionItem {
		out := make([]DecisionItem, len(unique))
		for i, id := range unique {
			out[i] = DecisionItem{ItemID: id, Admission: AdmissionAdmitted}
			if reason, ok := dropped[id]; ok {
				out[i].Admission, out[i].AdmissionReason = AdmissionRejected, reason
			}
		}
		return out
	}
}
