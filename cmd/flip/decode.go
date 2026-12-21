package main

// Decoders for the raw JSON internal/wiki hands back. internal/wiki
// deliberately returns json.RawMessage (it has no opinion on any one
// caller's target struct); cmd/flip is the CLI edge that actually needs
// typed values, so the decode lives here -- mirroring the identical
// decoders internal/backtest carries for its own (separate) needs.

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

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

type wikiLatestRow struct {
	High     *int64 `json:"high"`
	Low      *int64 `json:"low"`
	HighTime *int64 `json:"highTime"`
	LowTime  *int64 `json:"lowTime"`
}

func decodeMapping(raw json.RawMessage) ([]evaluate.MappingItem, error) {
	var rows []wikiMappingRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("decode mapping: %w", err)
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
		return nil, fmt.Errorf("decode 1h snapshot: %w", err)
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

func decodeLatest(raw json.RawMessage) (map[int64]wikiLatestRow, error) {
	var rows map[string]wikiLatestRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("decode latest: %w", err)
	}
	out := make(map[int64]wikiLatestRow, len(rows))
	for k, r := range rows {
		id, err := strconv.ParseInt(k, 10, 64)
		if err != nil {
			continue
		}
		out[id] = r
	}
	return out, nil
}

type wikiFiveMinuteRow struct {
	AvgHighPrice    *int64 `json:"avgHighPrice"`
	AvgLowPrice     *int64 `json:"avgLowPrice"`
	HighPriceVolume *int64 `json:"highPriceVolume"`
	LowPriceVolume  *int64 `json:"lowPriceVolume"`
}

type wikiFiveMinuteEnvelope struct {
	Timestamp int64                        `json:"timestamp"`
	Data      map[string]wikiFiveMinuteRow `json:"data"`
}

// decodeFiveMinutePayload decodes internal/wiki's Client.FiveMinute
// envelope into the map internal/store.InsertWindow wants, keyed by item
// id. Returns store.MinWindowRows alongside it so callers can judge
// degraded/empty windows without importing the constant twice.
func decodeFiveMinutePayload(raw json.RawMessage) (map[int64]store.Row, int, error) {
	var env wikiFiveMinuteEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, 0, fmt.Errorf("decode 5m window: %w", err)
	}
	out := make(map[int64]store.Row, len(env.Data))
	for k, v := range env.Data {
		id, err := strconv.ParseInt(k, 10, 64)
		if err != nil {
			continue
		}
		var hv, lv int64
		if v.HighPriceVolume != nil {
			hv = *v.HighPriceVolume
		}
		if v.LowPriceVolume != nil {
			lv = *v.LowPriceVolume
		}
		out[id] = store.Row{AvgHighPrice: v.AvgHighPrice, AvgLowPrice: v.AvgLowPrice, HighPriceVolume: hv, LowPriceVolume: lv}
	}
	return out, store.MinWindowRows, nil
}

func decodeTimeseries(raw json.RawMessage) ([]series.Row, error) {
	if raw == nil {
		return nil, nil
	}
	var rows []wikiTSRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("decode timeseries: %w", err)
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
