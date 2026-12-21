package backtest

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"

	"github.com/zachjustice/quality-flipping-algorithm/internal/clock"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
	"github.com/zachjustice/quality-flipping-algorithm/internal/wiki"
)

// apiNote is printed with every API-source result. It has to state the
// selection bias outright: the panel is chosen once from TODAY's market and
// every historical cycle is scored over it, so these numbers are not
// comparable to a DB replay's as if the universe were held fixed. Source DB
// is the causal replay (see runDB's doc comment).
const apiNote = "Note: replay over the API's shallow (~30h) 5m history plus ~2 weeks of " +
	"1h history for the round-trip/OU fallback — a calibration check, not a P&L forecast. " +
	"Candidates are selected once from TODAY's market, not per cycle from what was " +
	"liquid then, so this panel is selection-biased; use --source db for a causal replay."

// wikiMappingRow/wikiOneHourRow/wikiTSRow decode the wiki API's own JSON
// shapes: internal/wiki deliberately hands back raw JSON (it has no
// opinion on any one caller's target struct), and this package is the only
// consumer wired up so far, so the decode lives here rather than in a
// shared package.
type wikiMappingRow struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Limit   *int64 `json:"limit"`
	Members bool   `json:"members"`
}

type wikiOneHourRow struct {
	AvgHighPrice    *float64 `json:"avgHighPrice"`
	AvgLowPrice     *float64 `json:"avgLowPrice"`
	HighPriceVolume float64  `json:"highPriceVolume"`
	LowPriceVolume  float64  `json:"lowPriceVolume"`
}

type wikiTSRow struct {
	Timestamp       int64    `json:"timestamp"`
	AvgHighPrice    *float64 `json:"avgHighPrice"`
	AvgLowPrice     *float64 `json:"avgLowPrice"`
	HighPriceVolume *float64 `json:"highPriceVolume"`
	LowPriceVolume  *float64 `json:"lowPriceVolume"`
}

// replayMapping returns a checkpointed comparison's decoded input, or
// fetches the current mapping for an ordinary DB replay.
func replayMapping(ctx context.Context, cfg *config.Config, pinned []evaluate.MappingItem) ([]evaluate.MappingItem, error) {
	if pinned != nil {
		return pinned, nil
	}
	wc, err := wiki.NewClient(cfg.CacheDir, cfg.UserAgent, cfg.Concurrency)
	if err != nil {
		return nil, err
	}
	raw, err := wc.Mapping(ctx)
	if err != nil {
		return nil, err
	}
	return decodeMapping(raw)
}

func decodeMapping(raw json.RawMessage) ([]evaluate.MappingItem, error) {
	var rows []wikiMappingRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("backtest: decode mapping: %w", err)
	}
	out := make([]evaluate.MappingItem, len(rows))
	for i, r := range rows {
		out[i] = evaluate.MappingItem{ID: r.ID, Name: r.Name, Limit: r.Limit, Members: r.Members}
	}
	return out, nil
}

func decodeOneHour(raw json.RawMessage) (map[int64]evaluate.OneHourSnapshot, error) {
	var rows map[string]wikiOneHourRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("backtest: decode 1h snapshot: %w", err)
	}
	out := make(map[int64]evaluate.OneHourSnapshot, len(rows))
	for k, r := range rows {
		id, err := strconv.ParseInt(k, 10, 64)
		if err != nil {
			continue
		}
		out[id] = evaluate.OneHourSnapshot{
			AvgHighPrice: r.AvgHighPrice, AvgLowPrice: r.AvgLowPrice,
			HighPriceVolume: r.HighPriceVolume, LowPriceVolume: r.LowPriceVolume,
		}
	}
	return out, nil
}

func decodeTimeseries(raw json.RawMessage) ([]series.Row, error) {
	if raw == nil {
		return nil, nil
	}
	var rows []wikiTSRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("backtest: decode timeseries: %w", err)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Timestamp < rows[j].Timestamp })
	out := make([]series.Row, len(rows))
	for i, r := range rows {
		out[i] = series.Row{
			Timestamp: r.Timestamp, AvgHighPrice: r.AvgHighPrice, AvgLowPrice: r.AvgLowPrice,
			HighPriceVolume: r.HighPriceVolume, LowPriceVolume: r.LowPriceVolume,
		}
	}
	return out, nil
}

// runAPI replays SourceAPI: the wiki's live mapping/1h endpoints pick the
// item universe through evaluate.Prefilter — the SAME coarse cut `flip
// run` applies — then each survivor's 5m and 1h timeseries is fetched and
// replayed.
//
// Candidate SELECTION is not causal: Prefilter runs once against TODAY's
// /1h snapshot and clock.Now(), and every historical cycle in the replay is
// then scored only over that present-day panel. The wiki API has no
// historical full-market snapshot to select against, so this is deliberate
// and permanent, not a bug to fix — see the package doc comment. Evaluation
// WITHIN each already-selected item still uses only completed pre-cycle
// buckets. Source DB's UniverseTopVolume/UniversePrefilter are the causal
// alternative: their candidate universe is re-derived per cycle from
// historical data only.
//
// Item order: evaluate.Prefilter's own output order (edge-flow descending,
// truncated to MaxPrefilterItems), truncated again to topN, with any item
// whose timeseries fetch failed after retries dropped but the relative
// order of the rest preserved -- FetchAllTimeseries fans requests out
// concurrently but returns them in the SAME order it was given (item fetch
// order, not completion order).
func runAPI(ctx context.Context, cfg *config.Config, topN int, startTS, endTS, lastDecisionTS *int64, trace bool) (*Result, error) {
	wc, err := wiki.NewClient(cfg.CacheDir, cfg.UserAgent, cfg.Concurrency)
	if err != nil {
		return nil, err
	}

	mappingRaw, err := wc.Mapping(ctx)
	if err != nil {
		return nil, err
	}
	oneHourRaw, err := wc.OneHour(ctx)
	if err != nil {
		return nil, err
	}
	mapping, err := decodeMapping(mappingRaw)
	if err != nil {
		return nil, err
	}
	oneHour, err := decodeOneHour(oneHourRaw)
	if err != nil {
		return nil, err
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	defer st.Close()

	// Prefilter reads real wall-clock time here, not a historical cycle
	// timestamp: it picks TODAY's candidate universe against today's
	// market.db, not a state to replay. This routes that "live wall clock"
	// read through internal/clock so FLIP_NOW still freezes it hermetically
	// for tests, per the seam's own contract (internal/clock).
	universe, err := evaluate.Prefilter(mapping, oneHour, cfg, st, clock.Now())
	if err != nil {
		return nil, err
	}
	if len(universe) > topN {
		universe = universe[:topN]
	}

	ids := make([]int, len(universe))
	byID := make(map[int64]evaluate.PrefilterItem, len(universe))
	for i, u := range universe {
		ids[i] = int(u.ID)
		byID[u.ID] = u
	}

	raw, err := wc.FetchAllTimeseries(ctx, ids, []string{"5m", "1h"})
	if err != nil {
		return nil, err
	}

	items := make([]itemSeries, 0, len(ids))
	for _, id := range ids {
		r, ok := raw[id]
		if !ok {
			continue
		}
		rows5m, err := decodeTimeseries(r["5m"])
		if err != nil {
			return nil, err
		}
		rows1h, err := decodeTimeseries(r["1h"])
		if err != nil {
			return nil, err
		}
		u := byID[int64(id)]
		items = append(items, itemSeries{
			Meta:      evaluate.ItemMeta{ID: u.ID, Name: u.Name, Limit: u.Limit, Members: u.Members},
			Buckets5m: rows5m,
			Buckets1h: rows1h,
		})
	}

	return replayWithStart(items, cfg, startTS, endTS, lastDecisionTS, trace, apiNote, evaluate.Experiment{}, true)
}
