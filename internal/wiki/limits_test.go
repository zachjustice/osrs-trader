package wiki

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

type responseTransport func() *http.Response

func (f responseTransport) RoundTrip(*http.Request) (*http.Response, error) { return f(), nil }

func TestWikiReadsOnlyPayloadOrDiagnosticLimit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		declared int64
		maxRead  int
	}{
		{"unknown length", 200, -1, (128 << 10) + 1},
		{"known oversized", 200, 128<<10 + 1, 0},
		{"error preview", 503, -1, 201},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, newFakeWiki(t))
			const size = 1 << 20
			body := "{\"data\":[]}"
			body += strings.Repeat(" ", size-len(body))
			var readers []*strings.Reader
			c.httpClient.Transport = responseTransport(func() *http.Response {
				r := strings.NewReader(body)
				readers = append(readers, r)
				return &http.Response{StatusCode: tc.status, ContentLength: tc.declared, Body: io.NopCloser(r)}
			})
			_, err := c.Timeseries(context.Background(), 1079, "5m")
			if err == nil {
				t.Error("accepted oversized response")
			}
			if tc.status == 503 && (err == nil || !strings.Contains(err.Error(), "HTTP 503: ") || !strings.HasSuffix(err.Error(), "...")) {
				t.Errorf("missing status and truncated diagnostic: %v", err)
			}
			for _, r := range readers {
				if n := size - r.Len(); n > tc.maxRead {
					t.Errorf("read %d bytes, want at most %d", n, tc.maxRead)
				}
			}
		})
	}
}

func TestWikiPayloadBoundsAfterDecompression(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, body string
		limit      int
		fetch      func(*Client) (json.RawMessage, error)
	}{
		{"mapping", "[]", 4 << 20, func(c *Client) (json.RawMessage, error) { return c.Mapping(ctx) }},
		{"latest", `{"data":{}}`, 2 << 20, func(c *Client) (json.RawMessage, error) { return c.Latest(ctx) }},
		{"hour", `{"data":{}}`, 2 << 20, func(c *Client) (json.RawMessage, error) { return c.OneHour(ctx) }},
		{"window", `{"timestamp":300,"data":{}}`, 2 << 20, func(c *Client) (json.RawMessage, error) { return c.FiveMinute(ctx, nil) }},
		{"series", `{"data":[]}`, 128 << 10, func(c *Client) (json.RawMessage, error) { return c.Timeseries(ctx, 1079, "1h") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, excess := range []int{0, 1} {
				body := tc.body + strings.Repeat(" ", tc.limit-len(tc.body)+excess)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Encoding", "gzip")
					w.(http.Flusher).Flush()
					gz := gzip.NewWriter(w)
					_, _ = io.WriteString(gz, body)
					_ = gz.Close()
				}))
				defer server.Close()
				c := newTestClient(t, &fakeWiki{server: server})
				got, err := tc.fetch(c)
				if excess == 0 && (err != nil || !json.Valid(got)) {
					t.Errorf("at limit: got %d bytes, %v", len(got), err)
				}
				if excess == 1 && (err == nil || got != nil) {
					t.Errorf("over limit: got %d bytes, %v", len(got), err)
				}
			}
		})
	}
}

func TestWikiCacheBoundsAndRecovery(t *testing.T) {
	fw := newFakeWiki(t)
	c := newTestClient(t, fw)
	ctx := context.Background()
	path := c.cachePath(c.base + "/latest")
	const data = `{"data":{"1":{}}}`
	atLimit := data + strings.Repeat(" ", (2<<20)-len(data))
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(atLimit)
	if got, err := c.Latest(ctx); err != nil || string(got) != `{"1":{}}` || fw.requestCount.Load() != 0 {
		t.Fatalf("at limit: %d bytes, %v, requests %d", len(got), err, fw.requestCount.Load())
	}
	write(atLimit + " ")
	if _, err := c.Latest(ctx); err != nil || fw.requestCount.Load() != 1 {
		t.Fatalf("oversized cache not refreshed: %v, requests %d", err, fw.requestCount.Load())
	}
	write(data)
	old := time.Unix(1000, 0)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	fw.mu.Lock()
	fw.latest = []byte(atLimit + " ")
	fw.mu.Unlock()
	if _, err := c.Latest(ctx); err == nil {
		t.Error("accepted oversized refresh")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != data || !info.ModTime().Equal(old) {
		t.Errorf("rejected refresh changed cache: %d bytes, mtime %v, %v", len(body), info.ModTime(), err)
	}
	fw.mu.Lock()
	fw.latest = []byte(`{"data":{"2":{}}}`)
	fw.mu.Unlock()
	if got, err := c.Latest(ctx); err != nil || string(got) != `{"2":{}}` {
		t.Fatalf("valid refresh: %d bytes, %v", len(got), err)
	}
}

func TestWikiFailedRefreshReportsOversizedCache(t *testing.T) {
	c := newTestClient(t, newFakeWiki(t))
	path := c.cachePath(c.base + "/latest")
	if err := os.WriteFile(path, []byte(`{}`+strings.Repeat(" ", (2<<20)-1)), 0600); err != nil {
		t.Fatal(err)
	}
	c.httpClient.Transport = responseTransport(func() *http.Response {
		return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("unavailable"))}
	})
	if _, err := c.Latest(context.Background()); !errors.Is(err, ErrResponseTooLarge) || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("lost cache refusal or refresh status: %v", err)
	}
}

func TestWikiErrorPreviewBoundary(t *testing.T) {
	for _, n := range []int{200, 201} {
		c := newTestClient(t, newFakeWiki(t))
		c.httpClient.Transport = responseTransport(func() *http.Response {
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(strings.Repeat("x", n)))}
		})
		_, err := c.Mapping(context.Background())
		want := "HTTP 503: " + strings.Repeat("x", 200)
		if n > 200 {
			want += "..."
		}
		if err == nil || !strings.HasSuffix(err.Error(), want) || errors.Is(err, ErrResponseTooLarge) != (n > 200) {
			t.Errorf("%d-byte error: %v", n, err)
		}
	}
}
