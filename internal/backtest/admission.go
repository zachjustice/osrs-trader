package backtest

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

const dbPrefilterNote = "Note: admission uses completed historical hours; the 5m-bucket replay " +
	"still omits the staleness check; the 1h evaluation series is still synthesized " +
	"from 5-minute data. Calibration check, not a P&L forecast."

func floorToHour(ts int64) int64 { return ts - ts%bucketSeconds1h }

func ceilToHour(ts int64) int64 {
	if ts%bucketSeconds1h == 0 {
		return ts
	}
	return floorToHour(ts) + bucketSeconds1h
}

// scheduleEpochRange derives the hourly epoch range a DB replay's candidate
// schedule spans. BOTH universe modes call it, and that is the point: a
// sweep can only compare arms -- or compare across modes -- if the range is
// a function of the caller's pins rather than of the decision grid, which
// steps by cfg.HorizonHours.
//
// When both pins are supplied the range comes from them alone, so every
// horizon over one span builds the identical schedule. Hourly keying is not
// enough on its own: a range derived from the grid would still touch fewer
// hours under a coarse horizon, and the union -- Result.UniverseSize -- would
// move with the horizon again. Unpinned, the grid is the only bound there is.
func scheduleEpochRange(grid decisionGrid, startTS, lastDecisionTS *int64) (int64, int64) {
	if startTS != nil && lastDecisionTS != nil {
		return floorToHour(*startTS), floorToHour(*lastDecisionTS)
	}
	return floorToHour(grid.CycleStarts[0]), floorToHour(grid.LastStart)
}

type historicalAdmission struct {
	byEpoch map[int64][]int64
	meta    map[int64]evaluate.ItemMeta
	union   []int64
	summary AdmissionSummary
	audit   []AdmissionAuditRow
	// decisions is each epoch's admission export, built only when asked for.
	decisions map[int64][]DecisionItem
	// ranking holds the full volume ranking for a top-volume export.
	ranking map[int64][]int64
	// shadow is each shadow epoch's admissions with their Prefilter shadow,
	// in decision-export order; built only for a shadow audit.
	shadow map[int64][]shadowAdmission
}

// hourlyEpochs enumerates the hourly keys of a candidate schedule spanning
// [firstEpoch, lastEpoch], both inclusive. It is the ONE place the epoch walk
// lives: buildHistoricalAdmission, buildTopVolumeSchedule and scheduleSHA256
// must agree on which epochs exist, or a hash would cover a different set of
// epochs than the schedule it claims to identify.
func hourlyEpochs(firstEpoch, lastEpoch int64) []int64 {
	if lastEpoch < firstEpoch {
		return nil
	}
	epochs := make([]int64, 0, (lastEpoch-firstEpoch)/bucketSeconds1h+1)
	for epoch := firstEpoch; epoch <= lastEpoch; epoch += bucketSeconds1h {
		epochs = append(epochs, epoch)
	}
	return epochs
}

// scheduleSHA256 hashes an unambiguous binary stream in KEY ORDER: each
// signed 64-bit key, an unsigned 64-bit item count, then every ordered signed
// 64-bit item ID. Empty epochs are therefore part of the identity rather than
// disappearing as they would from a set-only hash.
//
// Both DB universe modes hash their schedule with this function, so two arms
// -- or two modes -- can prove a shared universe rather than merely agreeing
// on the SIZE of its union. The byte layout is a FROZEN CONTRACT: hashes
// recorded in past sweep logs identify schedules that must still hash to the
// same value, and TestScheduleSHA256ByteLayoutIsFrozen pins it against an
// independently written byte stream. Add fields by hashing a new stream, not
// by reordering this one.
func scheduleSHA256(keys []int64, schedule map[int64][]int64) string {
	h := sha256.New()
	var buf [8]byte
	for _, key := range keys {
		binary.BigEndian.PutUint64(buf[:], uint64(key))
		_, _ = h.Write(buf[:])
		ids := schedule[key]
		binary.BigEndian.PutUint64(buf[:], uint64(len(ids)))
		_, _ = h.Write(buf[:])
		for _, id := range ids {
			binary.BigEndian.PutUint64(buf[:], uint64(id))
			_, _ = h.Write(buf[:])
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func historicalOneHour(metrics map[int64][]store.HourlyMetric, epoch int64) map[int64]evaluate.OneHourSnapshot {
	out := make(map[int64]evaluate.OneHourSnapshot, len(metrics))
	wantTS := epoch - bucketSeconds1h
	for id, rows := range metrics {
		for _, metric := range rows {
			if metric.TS != wantTS {
				continue
			}
			out[id] = evaluate.OneHourSnapshot{
				AvgHighPrice:    metric.AskVWAP,
				AvgLowPrice:     metric.BidVWAP,
				HighPriceVolume: float64(metric.AskVolume),
				LowPriceVolume:  float64(metric.BidVolume),
			}
			break
		}
	}
	return out
}

// exportDecisions additionally audits every mapping item at every epoch,
// for the decision export; Result.AdmissionAudit still carries only the
// auditIDs the caller asked for. shadowEpochs, when non-nil, are the epochs
// a shadow audit reads, at each of which every mapping item is also
// measured under exact Tax (evaluate.PrefilterShadows).
func buildHistoricalAdmission(cache *store.HourlyCache, mapping []evaluate.MappingItem, cfgTopN int, cfg *config.Config, firstEpoch, lastEpoch int64, auditIDs []int64, exportDecisions bool, shadowEpochs map[int64]struct{}) (*historicalAdmission, error) {
	requested := make(map[int64]struct{}, len(auditIDs))
	for _, id := range auditIDs {
		requested[id] = struct{}{}
	}
	auditSet := requested
	var decisions map[int64][]DecisionItem
	if exportDecisions {
		decisions = make(map[int64][]DecisionItem)
	}
	var shadow map[int64][]shadowAdmission
	if shadowEpochs != nil {
		shadow = make(map[int64][]shadowAdmission, len(shadowEpochs))
	}
	if decisions != nil || shadow != nil {
		auditSet = make(map[int64]struct{}, len(mapping))
		for _, m := range mapping {
			auditSet[m.ID] = struct{}{}
		}
	}

	epochs := hourlyEpochs(firstEpoch, lastEpoch)
	schedule := make(map[int64][]int64, len(epochs))
	meta := make(map[int64]evaluate.ItemMeta)
	unionSet := make(map[int64]struct{})
	rows := make([]AdmissionAuditRow, 0)
	minItems, maxItems := -1, 0
	windowS := int64(evaluate.PrefilterWindowHours * 3600)

	for _, epoch := range epochs {
		history, err := cache.Slice(epoch-windowS, epoch, nil, evaluate.PrefilterBidQuantile)
		if err != nil {
			return nil, fmt.Errorf("backtest: admission history at %d: %w", epoch, err)
		}
		lastHour, err := cache.Slice(epoch-bucketSeconds1h, epoch, nil, evaluate.PrefilterBidQuantile)
		if err != nil {
			return nil, fmt.Errorf("backtest: admission fallback at %d: %w", epoch, err)
		}
		oneHour := historicalOneHour(lastHour, epoch)
		admitted, audits := evaluate.PrefilterFromMetrics(mapping, oneHour, cfg, history, auditSet)

		preTopNRank := make(map[int64]int, len(admitted))
		for i, item := range admitted {
			preTopNRank[item.ID] = i + 1
		}
		if cfgTopN <= 0 {
			admitted = nil
		} else if len(admitted) > cfgTopN {
			admitted = admitted[:cfgTopN]
		}

		ids := make([]int64, len(admitted))
		for i, item := range admitted {
			ids[i] = item.ID
			unionSet[item.ID] = struct{}{}
			meta[item.ID] = evaluate.ItemMeta{
				ID: item.ID, Name: item.Name, Limit: item.Limit, Members: item.Members,
			}
		}
		schedule[epoch] = ids
		if minItems < 0 || len(ids) < minItems {
			minItems = len(ids)
		}
		if len(ids) > maxItems {
			maxItems = len(ids)
		}

		var prefilterShadows map[int64]evaluate.PrefilterShadow
		if _, ok := shadowEpochs[epoch]; ok {
			measured := evaluate.PrefilterShadows(mapping, oneHour, cfg, history)
			prefilterShadows = make(map[int64]evaluate.PrefilterShadow, len(measured))
			for _, ps := range measured {
				prefilterShadows[ps.ItemID] = ps
			}
		}
		var exported []DecisionItem
		var shadowed []shadowAdmission
		for _, audit := range audits {
			rank := preTopNRank[audit.ItemID]
			admittedHere := rank > 0 && rank <= cfgTopN
			if _, ok := requested[audit.ItemID]; ok {
				rows = append(rows, AdmissionAuditRow{
					PrefilterAudit: audit,
					Epoch:          epoch,
					TopNRank:       rank,
					Admitted:       admittedHere,
				})
			}
			if audit.HistoryHours == 0 {
				continue
			}
			if decisions != nil {
				exported = append(exported, prefilterDecisionItem(audit, admittedHere))
			}
			if prefilterShadows != nil {
				shadowed = append(shadowed, shadowAdmission{
					decision: prefilterDecisionItem(audit, admittedHere), prefilter: prefilterShadows[audit.ItemID]})
			}
		}
		if decisions != nil {
			sort.SliceStable(exported, func(i, j int) bool { return decisionOrder(exported[i], exported[j]) })
			decisions[epoch] = exported
		}
		if prefilterShadows != nil {
			sort.SliceStable(shadowed, func(i, j int) bool { return decisionOrder(shadowed[i].decision, shadowed[j].decision) })
			shadow[epoch] = shadowed
		}
	}

	union := make([]int64, 0, len(unionSet))
	for id := range unionSet {
		union = append(union, id)
	}
	sort.Slice(union, func(i, j int) bool { return union[i] < union[j] })
	if minItems < 0 {
		minItems = 0
	}
	return &historicalAdmission{
		byEpoch:   schedule,
		meta:      meta,
		union:     union,
		audit:     rows,
		decisions: decisions,
		shadow:    shadow,
		summary: AdmissionSummary{
			FirstEpoch: firstEpoch,
			LastEpoch:  lastEpoch,
			Epochs:     len(epochs),
			MinItems:   minItems,
			MaxItems:   maxItems,
			SHA256:     scheduleSHA256(epochs, schedule),
		},
	}, nil
}

// decisionOrder orders an epoch's admission rows: ranked items first, in
// rank order, then the unranked by ID, so the admitted prefix reads in the
// order the cycle evaluates it.
func decisionOrder(a, b DecisionItem) bool {
	if (a.Rank == 0) != (b.Rank == 0) {
		return a.Rank != 0
	}
	if a.Rank != b.Rank {
		return a.Rank < b.Rank
	}
	return a.ItemID < b.ItemID
}

// prefilterDecisionItem turns one item's prefilter audit at one epoch into
// its admission export: the first cut it failed, in pipeline order.
func prefilterDecisionItem(audit evaluate.PrefilterAudit, admitted bool) DecisionItem {
	row := DecisionItem{ItemID: audit.ItemID, Rank: audit.PreMaxRank, Admission: AdmissionAdmitted}
	switch {
	case audit.StructuralReason != "":
		row.Admission, row.AdmissionReason = AdmissionRejected, audit.StructuralReason
	case audit.PreMaxRank == 0:
		row.Admission, row.AdmissionReason = AdmissionRejected, evaluate.CheckPrefilter
	case !audit.MaxAdmitted:
		row.Admission, row.AdmissionReason = AdmissionTruncated, ReasonMaxPrefilterItems
	case !admitted:
		row.Admission, row.AdmissionReason = AdmissionTruncated, ReasonTopN
	}
	return row
}

func runDBPrefilter(ctx context.Context, cfg *config.Config, opts Options) (*Result, error) {
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	defer st.Close()

	coverage, err := opts.shared.coverage(st)
	if err != nil {
		return nil, err
	}
	if coverage.WindowCount == 0 || coverage.FirstTS == nil || coverage.LastTS == nil {
		return nil, &InsufficientDataError{fmt.Sprintf(
			"No collected data in %s. Run `flip collect` first.", cfg.DBPath)}
	}
	firstTS, lastTS := *coverage.FirstTS, *coverage.LastTS
	if opts.EndTS != nil && opts.Schedule == nil {
		resolvedEnd, err := st.LatestCollectedTimestampAtOrBefore(*opts.EndTS)
		if err != nil {
			return nil, err
		}
		if resolvedEnd == nil {
			return nil, &InsufficientDataError{fmt.Sprintf(
				"No collected data in %s at or before --end-ts %d.", cfg.DBPath, *opts.EndTS)}
		}
		lastTS = *resolvedEnd
	}

	firstWholeHour := ceilToHour(firstTS)
	firstAdmissionEpoch := firstWholeHour + int64(evaluate.PrefilterWindowHours*3600)
	firstEvaluationStart := firstTS + int64(evaluate.LookbackHours*3600)
	minimumCycleStart := firstAdmissionEpoch
	if firstEvaluationStart > minimumCycleStart {
		minimumCycleStart = firstEvaluationStart
	}
	var grid decisionGrid
	if opts.Schedule != nil {
		grid, err = controlledGrid(*opts.Schedule, firstTS, lastTS, &minimumCycleStart)
		if err != nil {
			return nil, err
		}
		// The cutoff is the last bucket loaded, so no outcome reads past it.
		lastTS = grid.clock.CutoffTS
	} else {
		grid, err = buildDecisionGrid(firstTS, lastTS, cfg, opts.StartTS, opts.LastDecisionTS, &minimumCycleStart, true)
		if err != nil {
			return nil, err
		}
	}

	firstEpoch, lastEpoch := scheduleEpochRange(grid, opts.StartTS, opts.LastDecisionTS)
	if firstEpoch > lastEpoch {
		return nil, &InsufficientDataError{"Not enough history to build a historical admission schedule."}
	}

	mapping, err := replayMapping(ctx, cfg, opts.mapping)
	if err != nil {
		return nil, err
	}

	key := scheduleKey{mode: UniversePrefilter, first: firstEpoch, last: lastEpoch, topN: opts.TopN}
	admission, err := opts.shared.schedule(key, opts.ExcludeItemIDs, opts.ExportDecisions, func() (*historicalAdmission, error) {
		windowS := int64(evaluate.PrefilterWindowHours * 3600)
		cache, err := st.LoadHourlyCache(firstEpoch-windowS, lastEpoch, evaluate.PrefilterBidQuantile)
		if err != nil {
			return nil, err
		}
		var shadowEpochs map[int64]struct{}
		if opts.ShadowAudit {
			shadowEpochs = make(map[int64]struct{}, len(grid.CycleStarts))
			for _, t0 := range grid.CycleStarts {
				shadowEpochs[floorToHour(t0)] = struct{}{}
			}
		}
		return buildHistoricalAdmission(cache, mapping, opts.TopN, cfg, firstEpoch, lastEpoch, opts.AdmissionAuditIDs, opts.ExportDecisions, shadowEpochs)
	})
	if err != nil {
		return nil, err
	}

	// A shadow audit evaluates its whole population, so it loads every
	// candidate's series, the admitted union among them.
	metaByID := make(map[int64]evaluate.ItemMeta, len(admission.meta))
	for id, meta := range admission.meta {
		metaByID[id] = meta
	}
	if admission.shadow != nil {
		for _, m := range mapping {
			if _, ok := metaByID[m.ID]; !ok {
				metaByID[m.ID] = shadowMeta(m)
			}
		}
	}
	loadIDs := append([]int64{}, admission.union...)
	if admission.shadow != nil {
		loadIDs = shadowPopulation(admission.shadow, admission.union)
	}
	seriesByItem, err := opts.shared.histories(st, loadIDs, firstTS, lastTS)
	if err != nil {
		return nil, err
	}
	loaded := make(map[int64]*itemSeries, len(loadIDs))
	for _, id := range loadIDs {
		meta, ok := metaByID[id]
		if !ok {
			continue
		}
		history := seriesByItem[id]
		loaded[id] = &itemSeries{Meta: meta, Buckets5m: history.five, Buckets1h: history.hourly}
	}
	items := make([]itemSeries, 0, len(admission.union))
	for _, id := range admission.union {
		if it, ok := loaded[id]; ok {
			items = append(items, *it)
		}
	}
	var shadow *ShadowAudit
	if admission.shadow != nil {
		shadow, err = buildShadowAudit(admission.shadow, loaded, grid.CycleStarts, cfg, opts.Experiment, opts.TopN)
		if err != nil {
			return nil, err
		}
	}

	db, err := collectionEvidence(st, cfg, grid, opts.exports())
	if err != nil {
		return nil, err
	}
	// Keep the returned summary independent of the cached schedule and audit.
	summary := admission.summary
	db.admission, db.audit = &summary, admission.audit
	if opts.ExportDecisions {
		db.admissionAt = func(cycleTS int64) []DecisionItem {
			return append([]DecisionItem{}, admission.decisions[floorToHour(cycleTS)]...)
		}
		db.epochOf = floorToHour
	}
	res, err := replayOnGrid(items, cfg, grid, opts.Trace, dbPrefilterNote, opts.Experiment,
		opts.RankByScore, admission.byEpoch, floorToHour, len(admission.union), db)
	if err != nil {
		return nil, err
	}
	// The same hash the admission summary already carries, reported again under
	// the name BOTH universe modes answer to, so a sweep can assert one field
	// without first asking which mode produced the arm.
	universeSHA := admission.summary.SHA256
	res.UniverseSHA256 = &universeSHA
	res.ShadowAudit = shadow
	return res, nil
}

// shadowMeta is a mapping item's identity as an admitted one carries it,
// its missing buy limit resolved as the Prefilter resolves it.
func shadowMeta(m evaluate.MappingItem) evaluate.ItemMeta {
	limit := int64(evaluate.DefaultBuyLimit)
	if m.Limit != nil {
		limit = *m.Limit
	}
	return evaluate.ItemMeta{ID: m.ID, Name: m.Name, Limit: limit, Members: m.Members}
}

// shadowPopulation is every item a shadow audit evaluates, with the
// admitted union, ascending.
func shadowPopulation(shadow map[int64][]shadowAdmission, union []int64) []int64 {
	set := make(map[int64]struct{}, len(union))
	for _, id := range union {
		set[id] = struct{}{}
	}
	for _, rows := range shadow {
		for _, a := range rows {
			set[a.decision.ItemID] = struct{}{}
		}
	}
	ids := make([]int64, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}
