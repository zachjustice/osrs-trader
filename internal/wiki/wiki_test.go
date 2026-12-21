package wiki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeWiki is a minimal local stand-in for e2e/harness.FakeWiki,
// built from a copy of the same recorded fixtures
// (e2e/testdata/wiki/ -> internal/wiki/testdata/wiki/). It is not
// the e2e harness itself -- this package must not import across the
// e2e module boundary -- but it serves the same shapes and supports
// the same fault-injection knobs this client's retry logic needs to be
// tested against.
type fakeWiki struct {
	server *httptest.Server

	mu             sync.Mutex
	mapping        json.RawMessage
	latest         json.RawMessage
	oneHour        json.RawMessage
	timeseries     map[string]json.RawMessage
	fiveMinute     map[string]json.RawMessage
	failTimeseries map[string]int // remaining injected failures; negative fails forever
	fail5m         map[string]bool
	seriesRequests map[string]int

	requestCount atomic.Int64
}

func mustRead(t *testing.T, path string) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	return json.RawMessage(b)
}

func trimJSONExt(name string) string {
	const suf = ".json"
	if len(name) > len(suf) && name[len(name)-len(suf):] == suf {
		return name[:len(name)-len(suf)]
	}
	return name
}

func newFakeWiki(t *testing.T) *fakeWiki {
	t.Helper()
	dataDir := "testdata/wiki"
	fw := &fakeWiki{
		timeseries:     map[string]json.RawMessage{},
		fiveMinute:     map[string]json.RawMessage{},
		failTimeseries: map[string]int{},
		fail5m:         map[string]bool{},
		seriesRequests: map[string]int{},
	}
	fw.mapping = mustRead(t, filepath.Join(dataDir, "mapping.json"))
	fw.latest = mustRead(t, filepath.Join(dataDir, "latest.json"))
	fw.oneHour = mustRead(t, filepath.Join(dataDir, "1h.json"))

	tsDir := filepath.Join(dataDir, "timeseries")
	entries, err := os.ReadDir(tsDir)
	if err != nil {
		t.Fatalf("read %s: %v", tsDir, err)
	}
	for _, e := range entries {
		fw.timeseries[trimJSONExt(e.Name())] = mustRead(t, filepath.Join(tsDir, e.Name()))
	}

	fmDir := filepath.Join(dataDir, "5m")
	entries, err = os.ReadDir(fmDir)
	if err != nil {
		t.Fatalf("read %s: %v", fmDir, err)
	}
	for _, e := range entries {
		key := trimJSONExt(e.Name())
		if key == "latest" {
			key = ""
		}
		fw.fiveMinute[key] = mustRead(t, filepath.Join(fmDir, e.Name()))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/mapping", fw.handleMapping)
	mux.HandleFunc("/latest", fw.handleLatest)
	mux.HandleFunc("/1h", fw.handleOneHour)
	mux.HandleFunc("/timeseries", fw.handleTimeseries)
	mux.HandleFunc("/5m", fw.handleFiveMinute)
	fw.server = httptest.NewServer(mux)
	t.Cleanup(fw.server.Close)
	return fw
}

func (fw *fakeWiki) baseURL() string { return fw.server.URL }

func (fw *fakeWiki) failNextTimeseries(itemID int, timestep string) {
	fw.failTimeseriesTimes(itemID, timestep, -1)
}

// failTimeseriesTimes fails the next n requests for the series, then serves it.
func (fw *fakeWiki) failTimeseriesTimes(itemID int, timestep string, n int) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.failTimeseries[fmt.Sprintf("%d-%s", itemID, timestep)] = n
}

// setSeriesPrice serves a one-row series whose prices identify it.
func (fw *fakeWiki) setSeriesPrice(itemID int, timestep string, price int) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.timeseries[fmt.Sprintf("%d-%s", itemID, timestep)] = json.RawMessage(fmt.Sprintf(
		`{"data":[{"avgHighPrice":%d,"avgLowPrice":%d,"highPriceVolume":1,"lowPriceVolume":1,"timestamp":1787163300}]}`,
		price, price-1))
}

func (fw *fakeWiki) seriesRequestCount(itemID int, timestep string) int {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	return fw.seriesRequests[fmt.Sprintf("%d-%s", itemID, timestep)]
}

// seriesPrice returns the high price of a series served by setSeriesPrice.
func seriesPrice(t *testing.T, raw json.RawMessage) int {
	t.Helper()
	var rows []struct {
		AvgHighPrice int `json:"avgHighPrice"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 1 {
		t.Fatalf("series %s: %d rows, %v", raw, len(rows), err)
	}
	return rows[0].AvgHighPrice
}

func (fw *fakeWiki) failFiveMinute(ts string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.fail5m[ts] = true
}

func writeJSON(w http.ResponseWriter, body json.RawMessage) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (fw *fakeWiki) handleMapping(w http.ResponseWriter, r *http.Request) {
	fw.requestCount.Add(1)
	writeJSON(w, fw.mapping)
}

func (fw *fakeWiki) handleLatest(w http.ResponseWriter, r *http.Request) {
	fw.requestCount.Add(1)
	writeJSON(w, fw.latest)
}

func (fw *fakeWiki) handleOneHour(w http.ResponseWriter, r *http.Request) {
	fw.requestCount.Add(1)
	writeJSON(w, fw.oneHour)
}

func (fw *fakeWiki) handleTimeseries(w http.ResponseWriter, r *http.Request) {
	fw.requestCount.Add(1)
	timestep := r.URL.Query().Get("timestep")
	id := r.URL.Query().Get("id")
	key := fmt.Sprintf("%s-%s", id, timestep)

	fw.mu.Lock()
	fw.seriesRequests[key]++
	fail := fw.failTimeseries[key] != 0
	if fw.failTimeseries[key] > 0 {
		fw.failTimeseries[key]--
	}
	body, ok := fw.timeseries[key]
	fw.mu.Unlock()

	if fail {
		http.Error(w, "injected failure", http.StatusInternalServerError)
		return
	}
	if !ok {
		writeJSON(w, json.RawMessage(`{"data":[]}`))
		return
	}
	writeJSON(w, body)
}

func (fw *fakeWiki) handleFiveMinute(w http.ResponseWriter, r *http.Request) {
	fw.requestCount.Add(1)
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
		tsInt, _ := strconv.ParseInt(ts, 10, 64)
		writeJSON(w, json.RawMessage(fmt.Sprintf(`{"timestamp":%d,"data":{}}`, tsInt)))
		return
	}
	writeJSON(w, body)
}

func newTestClient(t *testing.T, fw *fakeWiki) *Client {
	t.Helper()
	t.Setenv("FLIP_API_BASE", fw.baseURL())
	c, err := NewClient(t.TempDir(), "flip-test/1.0", 5)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c.wait = func(context.Context, time.Duration) error { return nil }
	return c
}

func TestBaseUsesEnvSeam(t *testing.T) {
	t.Setenv("FLIP_API_BASE", "http://example.invalid")
	if got := Base(); got != "http://example.invalid" {
		t.Errorf("Base() = %q, want env override", got)
	}
	t.Setenv("FLIP_API_BASE", "")
	if got := Base(); got != defaultBase {
		t.Errorf("Base() = %q, want default %q", got, defaultBase)
	}
}

func TestMapping(t *testing.T) {
	fw := newFakeWiki(t)
	c := newTestClient(t, fw)
	got, err := c.Mapping(context.Background())
	if err != nil {
		t.Fatalf("Mapping: %v", err)
	}
	var items []map[string]any
	if err := json.Unmarshal(got, &items); err != nil {
		t.Fatalf("unmarshal mapping: %v", err)
	}
	if len(items) == 0 {
		t.Fatalf("expected non-empty mapping")
	}
}

func TestLatestUnwrapsEnvelope(t *testing.T) {
	fw := newFakeWiki(t)
	c := newTestClient(t, fw)
	got, err := c.Latest(context.Background())
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	var data map[string]any
	if err := json.Unmarshal(got, &data); err != nil {
		t.Fatalf("unmarshal latest data: %v", err)
	}
	if _, ok := data["1079"]; !ok {
		t.Errorf("expected item 1079 in latest data, got keys: %v", keysOf(data))
	}
}

func TestOneHourUnwrapsEnvelope(t *testing.T) {
	fw := newFakeWiki(t)
	c := newTestClient(t, fw)
	got, err := c.OneHour(context.Background())
	if err != nil {
		t.Fatalf("OneHour: %v", err)
	}
	var data map[string]any
	if err := json.Unmarshal(got, &data); err != nil {
		t.Fatalf("unmarshal 1h data: %v", err)
	}
	if _, ok := data["1079"]; !ok {
		t.Errorf("expected item 1079 in 1h data, got keys: %v", keysOf(data))
	}
}

func TestTimeseries(t *testing.T) {
	fw := newFakeWiki(t)
	c := newTestClient(t, fw)
	got, err := c.Timeseries(context.Background(), 1079, "5m")
	if err != nil {
		t.Fatalf("Timeseries: %v", err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(got, &rows); err != nil {
		t.Fatalf("unmarshal timeseries: %v", err)
	}
	if len(rows) == 0 {
		t.Fatalf("expected non-empty timeseries for item 1079")
	}
}

func TestTimeseriesUnknownItemReturnsEmptySeries(t *testing.T) {
	fw := newFakeWiki(t)
	c := newTestClient(t, fw)
	got, err := c.Timeseries(context.Background(), 999999, "5m")
	if err != nil {
		t.Fatalf("Timeseries: %v", err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(got, &rows); err != nil {
		t.Fatalf("unmarshal timeseries: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("expected empty series for unknown item, got %d rows", len(rows))
	}
}

func TestFiveMinuteLatest(t *testing.T) {
	fw := newFakeWiki(t)
	c := newTestClient(t, fw)
	got, err := c.FiveMinute(context.Background(), nil)
	if err != nil {
		t.Fatalf("FiveMinute: %v", err)
	}
	var env struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(got, &env); err != nil {
		t.Fatalf("unmarshal 5m envelope: %v", err)
	}
	if len(env.Data) == 0 {
		t.Fatalf("expected non-empty 5m data")
	}
}

func TestFiveMinuteWithTimestamp(t *testing.T) {
	fw := newFakeWiki(t)
	c := newTestClient(t, fw)
	ts := int64(1787260800)
	got, err := c.FiveMinute(context.Background(), &ts)
	if err != nil {
		t.Fatalf("FiveMinute: %v", err)
	}
	var env struct {
		Timestamp int64          `json:"timestamp"`
		Data      map[string]any `json:"data"`
	}
	if err := json.Unmarshal(got, &env); err != nil {
		t.Fatalf("unmarshal 5m envelope: %v", err)
	}
	if len(env.Data) == 0 {
		t.Fatalf("expected non-empty 5m data for known timestamp")
	}
}

func TestFiveMinuteUnknownTimestampSynthesizesEmptyEnvelope(t *testing.T) {
	fw := newFakeWiki(t)
	c := newTestClient(t, fw)
	ts := int64(1700000000)
	got, err := c.FiveMinute(context.Background(), &ts)
	if err != nil {
		t.Fatalf("FiveMinute: %v", err)
	}
	var env struct {
		Timestamp int64          `json:"timestamp"`
		Data      map[string]any `json:"data"`
	}
	if err := json.Unmarshal(got, &env); err != nil {
		t.Fatalf("unmarshal 5m envelope: %v", err)
	}
	if env.Timestamp != ts {
		t.Errorf("expected echoed timestamp %d, got %d", ts, env.Timestamp)
	}
	if len(env.Data) != 0 {
		t.Errorf("expected empty data for unknown timestamp, got %d entries", len(env.Data))
	}
}

// TestFiveMinuteBypassesCache: two live FiveMinute calls at the same
// timestamp must both reach the fake server -- FiveMinute never reads or
// writes the disk cache. Contrast with TestLatestIsCached below, which
// asserts the opposite for a cached endpoint.
func TestFiveMinuteBypassesCache(t *testing.T) {
	fw := newFakeWiki(t)
	c := newTestClient(t, fw)
	ts := int64(1787260800)
	if _, err := c.FiveMinute(context.Background(), &ts); err != nil {
		t.Fatalf("FiveMinute #1: %v", err)
	}
	if _, err := c.FiveMinute(context.Background(), &ts); err != nil {
		t.Fatalf("FiveMinute #2: %v", err)
	}
	if got := fw.requestCount.Load(); got != 2 {
		t.Errorf("expected 2 requests to reach the server (no cache), got %d", got)
	}
}

// TestLatestIsCached: a second Latest() call within the TTL must be served
// from disk, not hit the network again.
func TestLatestIsCached(t *testing.T) {
	fw := newFakeWiki(t)
	c := newTestClient(t, fw)
	if _, err := c.Latest(context.Background()); err != nil {
		t.Fatalf("Latest #1: %v", err)
	}
	if _, err := c.Latest(context.Background()); err != nil {
		t.Fatalf("Latest #2: %v", err)
	}
	if got := fw.requestCount.Load(); got != 1 {
		t.Errorf("expected 1 request to reach the server (second served from cache), got %d", got)
	}
}

// TestCacheSharedAcrossClientsKeepsSeriesDistinct: every item and
// timestep gets its own entry, and a client sharing the directory reads
// them back without reaching the origin.
func TestCacheSharedAcrossClientsKeepsSeriesDistinct(t *testing.T) {
	fw := newFakeWiki(t)
	fw.setSeriesPrice(1079, "5m", 101)
	fw.setSeriesPrice(1079, "1h", 202)
	fw.setSeriesPrice(11212, "5m", 303)
	ctx := context.Background()
	reqs := []struct {
		id       int
		timestep string
		price    int
	}{{1079, "5m", 101}, {1079, "1h", 202}, {11212, "5m", 303}}

	first := newTestClient(t, fw)
	for _, r := range reqs {
		got, err := first.Timeseries(ctx, r.id, r.timestep)
		if err != nil {
			t.Fatalf("first client %d %s: %v", r.id, r.timestep, err)
		}
		if p := seriesPrice(t, got); p != r.price {
			t.Errorf("first client %d %s price = %d, want %d", r.id, r.timestep, p, r.price)
		}
	}
	if got := fw.requestCount.Load(); got != 3 {
		t.Fatalf("first client requests = %d, want 3", got)
	}

	second, err := NewClient(first.cacheDir, "flip-test/1.0", 5)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(reqs) - 1; i >= 0; i-- {
		r := reqs[i]
		got, err := second.Timeseries(ctx, r.id, r.timestep)
		if err != nil {
			t.Fatalf("second client %d %s: %v", r.id, r.timestep, err)
		}
		if p := seriesPrice(t, got); p != r.price {
			t.Errorf("second client %d %s price = %d, want %d", r.id, r.timestep, p, r.price)
		}
	}
	if got := fw.requestCount.Load(); got != 3 {
		t.Errorf("requests after shared-cache reads = %d, want 3", got)
	}
}

func TestFetchAllTimeseriesDropsFailingItems(t *testing.T) {
	fw := newFakeWiki(t)
	fw.failNextTimeseries(1079, "5m")
	c := newTestClient(t, fw)

	out, err := c.FetchAllTimeseries(context.Background(), []int{1079, 11212}, []string{"5m", "1h"})
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := out[1079]; ok {
		t.Errorf("expected item 1079 dropped after injected failure, but it is present")
	}
	res, ok := out[11212]
	if !ok {
		t.Fatalf("expected item 11212 to succeed")
	}
	if _, ok := res["5m"]; !ok {
		t.Errorf("expected 5m series for item 11212")
	}
	if _, ok := res["1h"]; !ok {
		t.Errorf("expected 1h series for item 11212")
	}
}

// A later interval's failure must discard the item's earlier success.
func TestFetchAllTimeseriesDropsItemWithPartialSeries(t *testing.T) {
	fw := newFakeWiki(t)
	fw.setSeriesPrice(1079, "5m", 101)
	fw.failNextTimeseries(1079, "1h")
	fw.setSeriesPrice(11212, "5m", 303)
	fw.setSeriesPrice(11212, "1h", 404)
	c := newTestClient(t, fw)

	out, err := c.FetchAllTimeseries(context.Background(), []int{1079, 11212}, []string{"5m", "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if n := fw.seriesRequestCount(1079, "5m"); n != 1 {
		t.Fatalf("item 1079 5m requests = %d, want 1 successful first interval", n)
	}
	if res, ok := out[1079]; ok {
		t.Errorf("kept incomplete item 1079: %v", res)
	}
	res := out[11212]
	if len(res) != 2 {
		t.Fatalf("item 11212 series = %v, want 5m and 1h", res)
	}
	if p := seriesPrice(t, res["5m"]); p != 303 {
		t.Errorf("item 11212 5m price = %d, want 303", p)
	}
	if p := seriesPrice(t, res["1h"]); p != 404 {
		t.Errorf("item 11212 1h price = %d, want 404", p)
	}
}

// The policy allows three attempts: success on the second or third is
// returned without retrying again, and a fourth-attempt success is never seen.
func TestGetRetryOutcomes(t *testing.T) {
	for _, tc := range []struct {
		failures, requests, waits int
		ok                        bool
	}{
		{failures: 1, requests: 2, waits: 1, ok: true},
		{failures: 2, requests: 3, waits: 2, ok: true},
		{failures: 3, requests: 3, waits: 2, ok: false},
	} {
		t.Run(strconv.Itoa(tc.failures), func(t *testing.T) {
			fw := newFakeWiki(t)
			fw.setSeriesPrice(1079, "5m", 101)
			fw.failTimeseriesTimes(1079, "5m", tc.failures)
			c := newTestClient(t, fw)
			waits := 0
			c.wait = func(context.Context, time.Duration) error {
				waits++
				return nil
			}

			got, err := c.Timeseries(context.Background(), 1079, "5m")
			if tc.ok {
				if err != nil {
					t.Fatalf("Timeseries: %v", err)
				}
				if p := seriesPrice(t, got); p != 101 {
					t.Errorf("price = %d, want 101", p)
				}
			} else if err == nil || got != nil {
				t.Fatalf("reached fourth-attempt success: %s, %v", got, err)
			}
			if n := fw.requestCount.Load(); n != int64(tc.requests) {
				t.Errorf("requests = %d, want %d", n, tc.requests)
			}
			if waits != tc.waits {
				t.Errorf("waits = %d, want %d", waits, tc.waits)
			}
		})
	}
}

func TestOversizedResponseIsNotRetried(t *testing.T) {
	fw := newFakeWiki(t)
	fw.timeseries["1079-5m"] = json.RawMessage(`{"data":[]}` + strings.Repeat(" ", 128<<10))
	c := newTestClient(t, fw)

	if _, err := c.Timeseries(context.Background(), 1079, "5m"); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("Timeseries error = %v, want ErrResponseTooLarge", err)
	}
	if got := fw.requestCount.Load(); got != 1 {
		t.Errorf("requests = %d, want 1", got)
	}
}

func TestFiveMinuteRetriesThenFails(t *testing.T) {
	fw := newFakeWiki(t)
	fw.failFiveMinute("")
	c := newTestClient(t, fw)

	_, err := c.FiveMinute(context.Background(), nil)
	if err == nil {
		t.Fatalf("expected error after exhausting retries")
	}
	if got := fw.requestCount.Load(); got != 3 {
		t.Errorf("requests = %d, want 3", got)
	}
}

func TestContextCancellationStopsPendingRetryWait(t *testing.T) {
	fw := newFakeWiki(t)
	fw.failNextTimeseries(1079, "5m")
	c := newTestClient(t, fw)

	waitStarted := make(chan struct{})
	c.wait = func(ctx context.Context, delay time.Duration) error {
		close(waitStarted)
		return waitForRetry(ctx, delay)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.Timeseries(ctx, 1079, "5m")
		done <- err
	}()

	<-waitStarted
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Timeseries error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Timeseries did not stop after context cancellation")
	}
	if got := fw.requestCount.Load(); got != 1 {
		t.Errorf("requests = %d, want 1 after cancellation during first retry wait", got)
	}
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
