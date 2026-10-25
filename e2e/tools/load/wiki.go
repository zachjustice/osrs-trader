package main

// wiki.go serves the e2e suite's recorded Wiki corpus (testdata/wiki) to the
// deployment under load. It differs from harness.FakeWiki in two ways a long
// run needs. Every timestamp moves forward by the time since capture, so the
// server runs on the real clock without its market going stale an hour in;
// the timeseries shift is whole buckets, keeping 5m and 1h alignment. And it
// logs each /timeseries request, which is how pipelines are counted.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type latestRow struct {
	High     *int64 `json:"high"`
	HighTime *int64 `json:"highTime"`
	Low      *int64 `json:"low"`
	LowTime  *int64 `json:"lowTime"`
}

type timeseriesRequest struct {
	At       time.Time
	ItemID   int
	Timestep string
}

type shiftedWiki struct {
	server     *httptest.Server
	capturedAt int64
	now        func() time.Time
	mapping    []byte
	oneHour    []byte
	latest     map[string]latestRow
	series     map[string][]map[string]json.RawMessage // "<id>-<timestep>"
	itemIDs    []int

	mu       sync.Mutex
	requests map[string]int
	log      []timeseriesRequest
}

func startShiftedWiki(dataDir string) (*shiftedWiki, error) {
	w := &shiftedWiki{now: time.Now, series: map[string][]map[string]json.RawMessage{}, requests: map[string]int{}}
	var meta struct {
		CapturedAt int64 `json:"captured_at"`
		ItemIDs    []int `json:"item_ids"`
	}
	if err := readJSON(filepath.Join(dataDir, "meta.json"), &meta); err != nil {
		return nil, err
	}
	w.capturedAt, w.itemIDs = meta.CapturedAt, meta.ItemIDs
	sort.Ints(w.itemIDs)
	var err error
	if w.mapping, err = os.ReadFile(filepath.Join(dataDir, "mapping.json")); err != nil {
		return nil, err
	}
	if w.oneHour, err = os.ReadFile(filepath.Join(dataDir, "1h.json")); err != nil {
		return nil, err
	}
	var latest struct {
		Data map[string]latestRow `json:"data"`
	}
	if err := readJSON(filepath.Join(dataDir, "latest.json"), &latest); err != nil {
		return nil, err
	}
	w.latest = latest.Data
	entries, err := os.ReadDir(filepath.Join(dataDir, "timeseries"))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		var body struct {
			Data []map[string]json.RawMessage `json:"data"`
		}
		if err := readJSON(filepath.Join(dataDir, "timeseries", e.Name()), &body); err != nil {
			return nil, err
		}
		w.series[strings.TrimSuffix(e.Name(), ".json")] = body.Data
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/mapping", func(rw http.ResponseWriter, _ *http.Request) { writeRaw(rw, w.mapping) })
	mux.HandleFunc("/1h", func(rw http.ResponseWriter, _ *http.Request) { writeRaw(rw, w.oneHour) })
	mux.HandleFunc("/latest", w.handleLatest)
	mux.HandleFunc("/timeseries", w.handleTimeseries)
	mux.HandleFunc("/5m", func(rw http.ResponseWriter, r *http.Request) {
		ts, _ := strconv.ParseInt(r.URL.Query().Get("timestamp"), 10, 64)
		writeRaw(rw, fmt.Appendf(nil, `{"timestamp":%d,"data":{}}`, ts))
	})
	w.server = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.requests[r.URL.Path]++
		w.mu.Unlock()
		mux.ServeHTTP(rw, r)
	}))
	return w, nil
}

func (w *shiftedWiki) BaseURL() string { return w.server.URL }
func (w *shiftedWiki) Close()          { w.server.Close() }

// shift is how far the corpus moves forward to be current now.
func (w *shiftedWiki) shift() int64 { return w.now().Unix() - w.capturedAt }

func (w *shiftedWiki) handleLatest(rw http.ResponseWriter, _ *http.Request) {
	d := w.shift()
	moved := make(map[string]latestRow, len(w.latest))
	for id, row := range w.latest {
		row.HighTime, row.LowTime = plus(row.HighTime, d), plus(row.LowTime, d)
		moved[id] = row
	}
	writeValue(rw, map[string]any{"data": moved})
}

func (w *shiftedWiki) handleTimeseries(rw http.ResponseWriter, r *http.Request) {
	id, timestep := r.URL.Query().Get("id"), r.URL.Query().Get("timestep")
	itemID, _ := strconv.Atoi(id)
	w.mu.Lock()
	w.log = append(w.log, timeseriesRequest{At: w.now(), ItemID: itemID, Timestep: timestep})
	w.mu.Unlock()
	bucket := int64(300)
	if timestep == "1h" {
		bucket = 3600
	}
	d := w.shift()
	d -= d % bucket
	rows := w.series[id+"-"+timestep]
	moved := make([]map[string]json.RawMessage, len(rows))
	for i, row := range rows {
		out := make(map[string]json.RawMessage, len(row))
		for k, v := range row {
			out[k] = v
		}
		if ts, err := strconv.ParseInt(string(row["timestamp"]), 10, 64); err == nil {
			out["timestamp"] = json.RawMessage(strconv.FormatInt(ts+d, 10))
		}
		moved[i] = out
	}
	writeValue(rw, map[string]any{"data": moved})
}

// timeseriesItemsSince is every item id with a /timeseries request at or
// after t.
func (w *shiftedWiki) timeseriesItemsSince(t time.Time) map[int]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	ids := map[int]bool{}
	for _, r := range w.log {
		if !r.At.Before(t) {
			ids[r.ItemID] = true
		}
	}
	return ids
}

// pipelines groups the /timeseries requests for marker items -- admitted
// items nothing but a full pipeline fetches -- into one pipeline per run of
// requests no more than gap apart, timed from start.
func (w *shiftedWiki) pipelines(markers map[int]bool, start time.Time, gap time.Duration) []pipeline {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []pipeline
	var last time.Time
	for _, r := range w.log {
		if !markers[r.ItemID] || r.At.Before(start) {
			continue
		}
		at := r.At.Sub(start)
		if len(out) == 0 || r.At.Sub(last) > gap {
			out = append(out, pipeline{Start: at})
		}
		p := &out[len(out)-1]
		p.End, p.Requests = at, p.Requests+1
		last = r.At
	}
	return out
}

func (w *shiftedWiki) requestCounts() map[string]int {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]int, len(w.requests))
	for k, v := range w.requests {
		out[k] = v
	}
	return out
}

func plus(v *int64, d int64) *int64 {
	if v == nil {
		return nil
	}
	n := *v + d
	return &n
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func writeRaw(rw http.ResponseWriter, body []byte) {
	rw.Header().Set("Content-Type", "application/json")
	_, _ = rw.Write(body)
}

func writeValue(rw http.ResponseWriter, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	writeRaw(rw, b)
}
