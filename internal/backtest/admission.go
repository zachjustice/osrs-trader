package backtest

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sort"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/store"
	"github.com/zachjustice/osrs-trader/internal/wiki"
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
// auditIDs the caller asked for.
func buildHistoricalAdmission(cache *store.HourlyCache, mapping []evaluate.MappingItem, cfgTopN int, cfg *config.Config, firstEpoch, lastEpoch int64, auditIDs []int64, exportDecisions bool) (*historicalAdmission, error) {
	requested := make(map[int64]struct{}, len(auditIDs))
	for _, id := range auditIDs {
		requested[id] = struct{}{}
	}
	auditSet := requested
	var decisions map[int64][]DecisionItem
	if exportDecisions {
		auditSet = make(map[int64]struct{}, len(mapping))
		for _, m := range mapping {
			auditSet[m.ID] = struct{}{}
		}
		decisions = make(map[int64][]DecisionItem)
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
		admitted, audits := evaluate.PrefilterFromMetrics(
			mapping, historicalOneHour(lastHour, epoch), cfg, history, auditSet)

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

		var exported []DecisionItem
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
			if decisions != nil && audit.HistoryHours > 0 {
				exported = append(exported, prefilterDecisionItem(audit, admittedHere))
			}
		}
		if decisions != nil {
			// Ranked items first, in rank order, then the unranked by ID, so
			// the admitted prefix reads in the order the cycle evaluates it.
			sort.SliceStable(exported, func(i, j int) bool {
				ri, rj := exported[i].Rank, exported[j].Rank
				if (ri == 0) != (rj == 0) {
					return ri != 0
				}
				if ri != rj {
					return ri < rj
				}
				return exported[i].ItemID < exported[j].ItemID
			})
			decisions[epoch] = exported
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

	coverage, err := st.DerivedCoverageSummary(0)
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

	windowS := int64(evaluate.PrefilterWindowHours * 3600)
	cache, err := st.LoadHourlyCache(firstEpoch-windowS, lastEpoch, evaluate.PrefilterBidQuantile)
	if err != nil {
		return nil, err
	}
	admission, err := buildHistoricalAdmission(cache, mapping, opts.TopN, cfg, firstEpoch, lastEpoch, opts.AdmissionAuditIDs, opts.ExportDecisions)
	if err != nil {
		return nil, err
	}

	seriesByItem := make(map[int64][]store.SeriesPoint)
	if len(admission.union) > 0 {
		seriesByItem, err = st.LoadAllSeries(admission.union, &firstTS, &lastTS)
		if err != nil {
			return nil, err
		}
	}
	items := make([]itemSeries, 0, len(admission.union))
	for _, id := range admission.union {
		meta, ok := admission.meta[id]
		if !ok {
			continue
		}
		rows5m := toSeriesRows(seriesByItem[id])
		items = append(items, itemSeries{Meta: meta, Buckets5m: rows5m, Buckets1h: aggregate1h(rows5m)})
	}

	db, err := collectionEvidence(st, cfg, grid, opts.exports())
	if err != nil {
		return nil, err
	}
	db.admission, db.audit = &admission.summary, admission.audit
	if admission.decisions != nil {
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
	return res, nil
}
