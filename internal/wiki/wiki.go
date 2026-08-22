// Package wiki is the client for the OSRS Wiki real-time prices API
// (https://prices.runescape.wiki/api/v1/osrs). It fetches the item mapping,
// latest prices, and per-item timeseries, and caches responses on disk so a
// repeated `flip run` within a TTL window does not hammer the wiki's
// rate-limited API.
//
// # Why a disk cache
//
// The wiki API is a shared, rate-limited resource. Most of what this client
// fetches (the item mapping, "latest" prices, 1h/5m timeseries) changes
// slowly relative to how often the CLI is re-run during iteration, so a
// simple TTL'd cache on disk avoids re-fetching data that is still fresh
// without needing a running daemon or an in-memory cache that dies with the
// process. Cache freshness is judged by the cache file's mtime against a
// per-endpoint-kind TTL (see the ttl map), not by any value in the response
// body.
//
// The /5m aggregate window endpoint is the one exception: Client.FiveMinute
// bypasses the cache entirely, on both the read and the write side. The
// collector (internal/store, porting flip/store.py) is the durable store for
// that data, and reusing the on-disk JSON cache here would either serve
// stale "current window" data on a live collect, or waste disk writing a
// one-shot backfill fetch that is never read again.
//
// # Cache key derivation — a deliberate divergence from Python
//
// The Python implementation hashes the full request URL with SHA-256 and
// keeps the first 24 hex characters as the cache filename. This port does
// the same (see cachePath) so the derivation is easy to eyeball against the
// Python source, but the two implementations' cache directories are never
// meant to be shared or byte-compatible: this is a process-local scratch
// cache, not an interchange format, so nothing here tries to match Python's
// exact JSON serialization of a cached value (key order, whitespace) — only
// the key derivation and the "read fresh, else fetch and overwrite" policy.
//
// # Concurrency
//
// The Python client fans many per-item timeseries fetches out through
// asyncio, bounded by an asyncio.Semaphore sized at the configured
// concurrency (default 5). FetchAllTimeseries reproduces that with a fixed
// worker pool of the same size reading off a channel of item IDs — bounded
// on purpose, because the real wiki API is rate-limited and the conformance
// suite's fake server is written expecting a bounded client.
//
// # Retry behavior
//
// Every network call retries up to 3 attempts with a 1.5*(attempt+1) second
// sleep between them (1.5s, then 3s), matching flip/api.py's `_get` and
// `five_minute`. A failure on the 3rd attempt is returned as an error. In
// FetchAllTimeseries, a per-item failure (after all retries) drops just that
// item from the result, matching the Python's per-item try/except — it does
// not fail the whole batch.
package wiki

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// defaultBase is the real wiki API base URL, used unless FLIP_API_BASE
// overrides it. FLIP_API_BASE is a test seam: the black-box conformance
// suite points this at an httptest fake wiki so tests run hermetically,
// without hitting the real network.
const defaultBase = "https://prices.runescape.wiki/api/v1/osrs"

// Endpoint kinds, used as ttl map keys and to size the per-kind cache TTL.
const (
	KindMapping      = "mapping"
	KindLatest       = "latest"
	KindOneHour      = "1h"
	KindTimeseries5m = "timeseries_5m"
	KindTimeseries1h = "timeseries_1h"
)

// ttl holds the cache freshness window, in seconds, per endpoint kind.
var ttl = map[string]time.Duration{
	KindMapping:      3 * 24 * time.Hour,
	KindLatest:       60 * time.Second,
	KindOneHour:      5 * time.Minute,
	KindTimeseries5m: 5 * time.Minute,
	KindTimeseries1h: 30 * time.Minute,
}

const (
	maxAttempts    = 3
	retryBaseDelay = 1500 * time.Millisecond
	requestTimeout = 30 * time.Second
)

// Base returns the API base URL: FLIP_API_BASE if set, else the real wiki
// API. Exported so callers (and tests) can see exactly what a Client will
// hit without constructing one.
func Base() string {
	if b := os.Getenv("FLIP_API_BASE"); b != "" {
		return b
	}
	return defaultBase
}

// Client is the wiki API client. Construct with NewClient.
type Client struct {
	base       string
	cacheDir   string
	userAgent  string
	httpClient *http.Client
	sem        chan struct{} // bounds concurrent in-flight requests
}

// NewClient builds a Client. cacheDir is created if it does not already
// exist. concurrency bounds the number of simultaneous outstanding HTTP
// requests (used by FetchAllTimeseries's worker pool); it must be >= 1.
func NewClient(cacheDir, userAgent string, concurrency int) (*Client, error) {
	if concurrency < 1 {
		concurrency = 1
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return nil, fmt.Errorf("wiki: create cache dir %q: %w", cacheDir, err)
	}
	return &Client{
		base:      Base(),
		cacheDir:  cacheDir,
		userAgent: userAgent,
		httpClient: &http.Client{
			Timeout: requestTimeout,
		},
		sem: make(chan struct{}, concurrency),
	}, nil
}

// cachePath derives the on-disk cache file for a given request URL. Mirrors
// flip/api.py's ApiClient._cache_path: sha256(url) hex, truncated to the
// first 24 characters, plus a .json suffix.
func (c *Client) cachePath(reqURL string) string {
	sum := sha256.Sum256([]byte(reqURL))
	return filepath.Join(c.cacheDir, hex.EncodeToString(sum[:])[:24]+".json")
}

// readCache returns the cached body for reqURL if a cache file exists and is
// fresher than kind's TTL, else nil. A cache file that fails to parse as
// JSON is treated as a miss, matching the Python's json.JSONDecodeError
// handling in _read_cache.
func (c *Client) readCache(reqURL, kind string) json.RawMessage {
	p := c.cachePath(reqURL)
	info, err := os.Stat(p)
	if err != nil {
		return nil
	}
	if time.Since(info.ModTime()) >= ttl[kind] {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	if !json.Valid(b) {
		return nil
	}
	return json.RawMessage(b)
}

func (c *Client) writeCache(reqURL string, body []byte) {
	// Best-effort: a cache write failure should not fail the fetch that
	// already succeeded. Mirrors the Python, which does not guard this
	// write either but relies on the cache dir already existing (created in
	// __init__) — same assumption here, made in NewClient.
	_ = os.WriteFile(c.cachePath(reqURL), body, 0o644)
}

// get performs a cached, retried GET against reqURL, returning the raw JSON
// response body. kind selects the cache TTL. Retries 3 times with
// 1.5*(attempt+1)s sleeps between attempts, matching flip/api.py's _get.
func (c *Client) get(ctx context.Context, reqURL, kind string) (json.RawMessage, error) {
	if cached := c.readCache(reqURL, kind); cached != nil {
		return cached, nil
	}

	c.sem <- struct{}{}
	defer func() { <-c.sem }()

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		body, err := c.doGET(ctx, reqURL)
		if err == nil {
			c.writeCache(reqURL, body)
			return json.RawMessage(body), nil
		}
		lastErr = err
		if attempt == maxAttempts-1 {
			break
		}
		select {
		case <-time.After(retryBaseDelay * time.Duration(attempt+1)):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, fmt.Errorf("wiki: GET %s failed after %d attempts: %w", reqURL, maxAttempts, lastErr)
}

// doGET issues one HTTP GET and returns the raw response body, or an error
// if the request fails, the status is non-2xx, or the body is not valid
// JSON.
func (c *Client) doGET(ctx context.Context, reqURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, trimBody(body))
	}
	if !json.Valid(body) {
		return nil, fmt.Errorf("invalid JSON response")
	}
	return body, nil
}

func trimBody(b []byte) string {
	const max = 200
	if len(b) > max {
		return string(b[:max]) + "..."
	}
	return string(b)
}

// envelope is the {"data": ...} wrapper shape used by /latest, /1h, and
// /timeseries.
type envelope struct {
	Data json.RawMessage `json:"data"`
}

// Mapping fetches the item mapping: the static list of every tradeable
// item's id, name, buy limit, and members flag.
func (c *Client) Mapping(ctx context.Context) (json.RawMessage, error) {
	return c.get(ctx, c.base+"/mapping", KindMapping)
}

// Latest fetches the latest insta-buy/insta-sell price for every item,
// unwrapped from its {"data": ...} envelope.
func (c *Client) Latest(ctx context.Context) (json.RawMessage, error) {
	raw, err := c.get(ctx, c.base+"/latest", KindLatest)
	if err != nil {
		return nil, err
	}
	return unwrapData(raw)
}

// OneHour fetches the 1-hour average price/volume for every item, unwrapped
// from its {"data": ...} envelope.
func (c *Client) OneHour(ctx context.Context) (json.RawMessage, error) {
	raw, err := c.get(ctx, c.base+"/1h", KindOneHour)
	if err != nil {
		return nil, err
	}
	return unwrapData(raw)
}

// Timeseries fetches one item's timeseries at the given timestep ("5m" or
// "1h"), unwrapped from its {"data": ...} envelope.
func (c *Client) Timeseries(ctx context.Context, itemID int, timestep string) (json.RawMessage, error) {
	reqURL := fmt.Sprintf("%s/timeseries?timestep=%s&id=%d", c.base, url.QueryEscape(timestep), itemID)
	kind := "timeseries_" + timestep
	if _, ok := ttl[kind]; !ok {
		return nil, fmt.Errorf("wiki: unknown timestep %q", timestep)
	}
	raw, err := c.get(ctx, reqURL, kind)
	if err != nil {
		return nil, err
	}
	return unwrapData(raw)
}

// FiveMinute fetches the full-market 5-minute aggregate window: the whole
// market's aggregated trade data for one aligned 5-minute bucket, keyed by
// item id. If timestamp is nil, the API returns the latest window; a
// non-nil timestamp requests a specific aligned window (for backfill).
//
// This always hits the network: it bypasses the disk cache entirely, on
// both the read and write side. See the package doc comment for why.
//
// Empirically verified (2026-07-16, via curl against the live API with
// 300-aligned timestamp values): ?timestamp= accepts arbitrarily old aligned
// timestamps and echoes back the exact requested timestamp in the response.
// Real per-item data was present at least 5 years back; a 10-year-old
// timestamp returned data:{} (predates GE price tracking) but still HTTP
// 200 with the requested timestamp echoed. So there is no shallow retention
// cliff to cap backfill at — the practical limit is "don't request
// timestamps before the API existed" / "don't request future timestamps",
// not a fixed lookback window.
//
// Returns the full {"timestamp":...,"data":{...}} envelope, unparsed, so
// the caller (internal/store) can read both fields.
func (c *Client) FiveMinute(ctx context.Context, timestamp *int64) (json.RawMessage, error) {
	reqURL := c.base + "/5m"
	if timestamp != nil {
		reqURL += "?timestamp=" + strconv.FormatInt(*timestamp, 10)
	}

	c.sem <- struct{}{}
	defer func() { <-c.sem }()

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		body, err := c.doGET(ctx, reqURL)
		if err == nil {
			return json.RawMessage(body), nil
		}
		lastErr = err
		if attempt == maxAttempts-1 {
			break
		}
		select {
		case <-time.After(retryBaseDelay * time.Duration(attempt+1)):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, fmt.Errorf("wiki: 5m window fetch failed after %d attempts: %w", maxAttempts, lastErr)
}

// TimeseriesResult is one item's fetched timeseries data, one entry per
// requested timestep (e.g. "5m", "1h"), each still the raw {"data": [...]}
// -unwrapped JSON array for that timestep.
type TimeseriesResult map[string]json.RawMessage

// FetchAllTimeseries fetches timeseries for many items concurrently, bounded
// by the client's configured concurrency. Items that error (after retries)
// on any of their requested timesteps are dropped from the result entirely,
// matching flip/api.py's fetch_all_timeseries: a per-item try/except around
// asyncio.gather(*timesteps for that item), not a per-timestep drop.
func (c *Client) FetchAllTimeseries(ctx context.Context, itemIDs []int, timesteps []string) map[int]TimeseriesResult {
	if timesteps == nil {
		timesteps = []string{"5m", "1h"}
	}

	type result struct {
		id     int
		series TimeseriesResult
	}

	jobs := make(chan int)
	results := make(chan result, len(itemIDs))

	numWorkers := cap(c.sem)
	if numWorkers > len(itemIDs) && len(itemIDs) > 0 {
		numWorkers = len(itemIDs)
	}
	if numWorkers < 1 {
		numWorkers = 1
	}

	worker := func() {
		for id := range jobs {
			series := make(TimeseriesResult, len(timesteps))
			ok := true
			for _, ts := range timesteps {
				data, err := c.Timeseries(ctx, id, ts)
				if err != nil {
					ok = false
					break
				}
				series[ts] = data
			}
			if ok {
				results <- result{id: id, series: series}
			} else {
				results <- result{id: id, series: nil}
			}
		}
	}

	for i := 0; i < numWorkers; i++ {
		go worker()
	}
	go func() {
		defer close(jobs)
		for _, id := range itemIDs {
			jobs <- id
		}
	}()

	out := make(map[int]TimeseriesResult, len(itemIDs))
	for range itemIDs {
		r := <-results
		if r.series != nil {
			out[r.id] = r.series
		}
	}
	return out
}

func unwrapData(raw json.RawMessage) (json.RawMessage, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("wiki: unwrap data envelope: %w", err)
	}
	return env.Data, nil
}
