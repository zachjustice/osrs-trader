package harness

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

// FakeWiki is an httptest server that reproduces the OSRS Wiki real-time
// prices API (internal/wiki) closely enough for the CLI to run against it
// hermetically. It serves canned JSON recorded by tools/capture into
// testdata/wiki/, plus fault-injection knobs the client's retry/drop
// behavior depends on.
//
// Reproduced client behaviors (internal/wiki.go):
//   - /5m responses are the FULL {"timestamp","data"} envelope, and the
//     client never disk-caches this endpoint (ApiClient.five_minute bypasses
//     _get entirely) -- so repeated /5m hits during one test always reach
//     this server, never a stale on-disk cache.
//   - A per-item /timeseries 500 makes fetch_all_timeseries silently DROP
//     that item (httpx.HTTPError is caught per-item in `one()`), not fail
//     the whole run. Use FailTimeseries to test this.
//   - _get retries 3x with 1.5*(n+1)s sleeps (1.5s, 3s) before giving up, so
//     a hard-failure path (Fail5m / FailTimeseries) costs ~4.5s of real
//     wall-clock time in whatever test exercises it. Give that its own test,
//     not a shared fixture -- don't let it slow down every other case.
type FakeWiki struct {
	Server *httptest.Server

	mu             sync.Mutex
	mapping        json.RawMessage
	latest         json.RawMessage            // full {"data": ...} envelope
	oneHour        json.RawMessage            // full {"data": ...} envelope
	timeseries     map[string]json.RawMessage // "<id>-<timestep>" -> {"data": [...]}
	fiveMinute     map[string]json.RawMessage // "" (latest) or "<timestamp>" -> full envelope
	failTimeseries map[string]bool            // "<id>-<timestep>" -> serve 500
	fail5m         map[string]bool            // "" or "<timestamp>" -> serve 500
	requests       int                        // every request received, on any path
}

// NewFakeWiki starts an httptest server backed by testdata/wiki/. dataDir is
// typically "../testdata/wiki" relative to the test file, or an absolute
// path built with filepath.Join + a project-root helper.
func NewFakeWiki(t *testing.T, dataDir string) *FakeWiki {
	t.Helper()
	fw := &FakeWiki{
		timeseries:     map[string]json.RawMessage{},
		fiveMinute:     map[string]json.RawMessage{},
		failTimeseries: map[string]bool{},
		fail5m:         map[string]bool{},
	}

	fw.mapping = mustReadJSON(t, filepath.Join(dataDir, "mapping.json"))
	fw.latest = mustReadJSON(t, filepath.Join(dataDir, "latest.json"))
	fw.oneHour = mustReadJSON(t, filepath.Join(dataDir, "1h.json"))

	tsDir := filepath.Join(dataDir, "timeseries")
	if entries, err := os.ReadDir(tsDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			key := trimJSONExt(e.Name()) // "<id>-<timestep>"
			fw.timeseries[key] = mustReadJSON(t, filepath.Join(tsDir, e.Name()))
		}
	}

	fmDir := filepath.Join(dataDir, "5m")
	if entries, err := os.ReadDir(fmDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			key := trimJSONExt(e.Name()) // "latest" or "<timestamp>"
			if key == "latest" {
				key = ""
			}
			fw.fiveMinute[key] = mustReadJSON(t, filepath.Join(fmDir, e.Name()))
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/mapping", fw.handleMapping)
	mux.HandleFunc("/latest", fw.handleLatest)
	mux.HandleFunc("/1h", fw.handleOneHour)
	mux.HandleFunc("/timeseries", fw.handleTimeseries)
	mux.HandleFunc("/5m", fw.handleFiveMinute)

	fw.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fw.mu.Lock()
		fw.requests++
		fw.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(fw.Server.Close)
	return fw
}

// BaseURL is the value to set FLIP_API_BASE to.
func (fw *FakeWiki) BaseURL() string { return fw.Server.URL }

// SetMapping replaces the mapping served by this fake for fixture variants.
func (fw *FakeWiki) SetMapping(mapping json.RawMessage) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.mapping = mapping
}

// Requests is how many requests this server has received so far, on any
// path -- for a test that proves a route reaches no market data at all.
func (fw *FakeWiki) Requests() int {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	return fw.requests
}

// FailTimeseries makes the next (and all subsequent, until reset) requests
// for this item id + timestep ("5m" or "1h") return 500. The real client
// retries 3x at 1.5s/3s before giving up (~4.5s), then fetch_all_timeseries
// drops just that item id from the result -- it does not fail the run.
func (fw *FakeWiki) FailTimeseries(itemID int, timestep string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.failTimeseries[fmt.Sprintf("%d-%s", itemID, timestep)] = true
}

// ResetFailTimeseries clears a previously injected timeseries failure.
func (fw *FakeWiki) ResetFailTimeseries(itemID int, timestep string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	delete(fw.failTimeseries, fmt.Sprintf("%d-%s", itemID, timestep))
}

// Fail5m makes the /5m endpoint return 500 for the given aligned timestamp
// (or "" for the latest/no-timestamp window). Same 3x/1.5s(n+1) retry cost
// as FailTimeseries applies here -- ~4.5s real time before ApiClient gives
// up and raises, which fails `flip collect` for that window.
func (fw *FakeWiki) Fail5m(timestamp string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.fail5m[timestamp] = true
}

// ResetFail5m clears a previously injected /5m failure.
func (fw *FakeWiki) ResetFail5m(timestamp string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	delete(fw.fail5m, timestamp)
}

// SetDegraded5m installs (or overwrites) a canned /5m response for the given
// timestamp key ("" for latest) -- e.g. an empty {"data":{}} envelope, to
// test `flip collect`'s handling of a degraded/empty window without
// touching the corpus files on disk.
func (fw *FakeWiki) SetDegraded5m(timestamp string, envelope json.RawMessage) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.fiveMinute[timestamp] = envelope
}

func (fw *FakeWiki) handleMapping(w http.ResponseWriter, r *http.Request) {
	fw.mu.Lock()
	body := fw.mapping
	fw.mu.Unlock()
	writeJSON(w, body)
}

func (fw *FakeWiki) handleLatest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, fw.latest)
}

func (fw *FakeWiki) handleOneHour(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, fw.oneHour)
}

func (fw *FakeWiki) handleTimeseries(w http.ResponseWriter, r *http.Request) {
	timestep := r.URL.Query().Get("timestep")
	id := r.URL.Query().Get("id")
	key := fmt.Sprintf("%s-%s", id, timestep)

	fw.mu.Lock()
	fail := fw.failTimeseries[key]
	body, ok := fw.timeseries[key]
	fw.mu.Unlock()

	if fail {
		http.Error(w, "injected failure", http.StatusInternalServerError)
		return
	}
	if !ok {
		// Unknown id/timestep: respond with an empty series rather than 404
		// -- the real API does this for ids outside the trimmed mapping, and
		// callers (evaluate) already handle empty series.
		writeJSON(w, json.RawMessage(`{"data":[]}`))
		return
	}
	writeJSON(w, body)
}

func (fw *FakeWiki) handleFiveMinute(w http.ResponseWriter, r *http.Request) {
	ts := r.URL.Query().Get("timestamp")

	fw.mu.Lock()
	fail := fw.fail5m[ts]
	body, ok := fw.fiveMinute[ts]
	fw.mu.Unlock()

	if fail {
		http.Error(w, "injected failure", http.StatusInternalServerError)
		return
	}
	if !ok {
		// No canned window for this exact aligned timestamp: synthesize an
		// empty-but-valid envelope (real API behavior for a window with no
		// data -- see wiki.go's five_minute doc comment) rather than 404.
		tsInt, _ := strconv.ParseInt(ts, 10, 64)
		writeJSON(w, json.RawMessage(fmt.Sprintf(`{"timestamp":%d,"data":{}}`, tsInt)))
		return
	}
	writeJSON(w, body)
}

func writeJSON(w http.ResponseWriter, body json.RawMessage) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func mustReadJSON(t *testing.T, path string) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	var v json.RawMessage
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("fixture %s is not valid JSON: %v", path, err)
	}
	return v
}

func trimJSONExt(name string) string {
	if len(name) > 5 && name[len(name)-5:] == ".json" {
		return name[:len(name)-5]
	}
	return name
}
