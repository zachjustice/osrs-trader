package e2e

// The page suite's fixture pipeline (issue #98, generalized by issue #184).
//
// Playwright (web/tests/*.pw.js) covers rendering and navigation with every
// /api/** route mocked, and a mock written by hand keeps answering an old
// shape after the server has moved on. So a compiled-server journey here
// records each JSON response a page reads, live, into a pageFixtures, and
// require compares them with the checked-in file under web/tests/fixtures/
// that the Playwright suite imports: a server change fails here, loudly,
// instead of passing in a mocked browser. After a deliberate change,
// regenerate the files from the server itself:
//
//	cd e2e && go test . -run 'TestWebAuthorizeColdStart|TestWebSessionShell|TestWebWorkspaceRecommendations|TestWebLedgerPage|TestWebHistoryViews|TestWebSettingsPreferences|TestWebAccountManagement|TestWebRecovery|TestWebAccountIsolation|TestWebHistorySortAndDetail' -update
//
// A later page adds its own fixtures by writing one journey that calls
// newPageFixtures with a new file name, records what its page reads, and ends
// with require; web/tests/fixtures.js loads the file by that name.

import (
	"bytes"
	"encoding/json"
	"flag"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var updateWebFixtures = flag.Bool("update", false, "rewrite web/tests/fixtures from the live responses")

// webFixtureDir is where the Playwright suite reads its fixtures from.
const webFixtureDir = "../web/tests/fixtures"

// pageResponse is one recorded response: what a page's fetch sees. A response
// with no body (204) records a null body. Headers holds only the response
// headers a page reads (Retry-After), and only when a journey records them.
type pageResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    any               `json:"body"`
}

// pageFixtures is one fixture file and the live responses a journey records
// into it, by name. volatile names the members whose values differ on every
// run (a random Account id, a CSRF token) and the fixed placeholder each is
// recorded as; everything else is compared exactly.
type pageFixtures struct {
	file     string
	volatile map[string]string
	live     map[string]pageResponse
}

func newPageFixtures(name string, volatile map[string]string) *pageFixtures {
	return &pageFixtures{file: filepath.Join(webFixtureDir, name), volatile: volatile, live: map[string]pageResponse{}}
}

func (p *pageFixtures) record(t *testing.T, name string, status int, body string) {
	t.Helper()
	p.recordHeaders(t, name, status, nil, body)
}

// recordHeaders is record for a response whose headers the page reads too.
func (p *pageFixtures) recordHeaders(t *testing.T, name string, status int, headers map[string]string, body string) {
	t.Helper()
	if _, dup := p.live[name]; dup {
		t.Fatalf("fixture %q recorded twice", name)
	}
	if strings.TrimSpace(body) == "" {
		p.live[name] = pageResponse{Status: status, Headers: headers}
		return
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	var decoded any
	if err := dec.Decode(&decoded); err != nil {
		t.Fatalf("%s: response is not JSON: %v: %s", name, err, body)
	}
	p.live[name] = pageResponse{Status: status, Headers: headers, Body: p.normalize(decoded)}
}

func (p *pageFixtures) normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for member, value := range x {
			if placeholder, ok := p.volatile[member]; ok && value != nil {
				x[member] = placeholder
				continue
			}
			x[member] = p.normalize(value)
		}
	case []any:
		for i := range x {
			x[i] = p.normalize(x[i])
		}
	}
	return v
}

func (p *pageFixtures) encode(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(p.live); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// require is the contract assertion between the layers: the live responses
// equal the checked-in fixtures exactly, name for name, or -- under -update --
// become them.
func (p *pageFixtures) require(t *testing.T) {
	t.Helper()
	if *updateWebFixtures {
		if err := os.WriteFile(p.file, p.encode(t), 0o644); err != nil {
			t.Fatalf("write %s: %v", p.file, err)
		}
		return
	}
	raw, err := os.ReadFile(p.file)
	if err != nil {
		t.Fatalf("read %s: %v (regenerate it with -update)", p.file, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var checked map[string]pageResponse
	if err := dec.Decode(&checked); err != nil {
		t.Fatalf("decode %s: %v", p.file, err)
	}
	for name := range checked {
		if _, ok := p.live[name]; !ok {
			t.Errorf("%s: fixture %q was not produced by the live journey", p.file, name)
		}
	}
	for name, response := range p.live {
		want, ok := checked[name]
		if !ok {
			t.Errorf("%s: live response %q has no checked-in fixture", p.file, name)
			continue
		}
		match := workspaceFixtureResponseMatches(p.file, name, response, want)
		if !match {
			got, _ := json.Marshal(response)
			exp, _ := json.Marshal(want)
			t.Errorf("%s: the server's response no longer matches the page fixture\n live:    %s\n fixture: %s\n"+
				"The Playwright suite mocks this response from the fixture; change both deliberately with -update.",
				name, got, exp)
		}
	}
}

// The scorer's final floating-point bit can differ across architectures.
// Only the workspace and isolation Recommendation and Quote fixtures'
// derived profit and score allow four ULPs of drift; response shape,
// identity, prices, quantities, and all other fixture values still have to
// match exactly.
func workspaceFixtureResponseMatches(file, name string, got, want pageResponse) bool {
	switch file {
	case filepath.Join(webFixtureDir, "workspace-responses.json"):
		if name == "recommendations" {
			return workspaceRecommendationResponseMatches(got, want)
		}
		if workspaceQuoteFixtureNames[name] {
			return workspaceQuoteResponseMatches(got, want)
		}
	case filepath.Join(webFixtureDir, "isolation-responses.json"):
		if strings.HasPrefix(name, "recommendation_") {
			return workspaceRecommendationResponseMatches(got, want)
		}
		if strings.HasPrefix(name, "quote_") {
			return workspaceQuoteResponseMatches(got, want)
		}
	}
	return reflect.DeepEqual(got, want)
}

var workspaceQuoteFixtureNames = map[string]bool{
	"quote_admitted":         true,
	"quote_invalid":          true,
	"quote_live_capped":      true,
	"quote_no_plan":          true,
	"quote_not_found":        true,
	"quote_partially_capped": true,
	"quote_rate_limited":     true,
	"quote_rejected":         true,
	"quote_unavailable":      true,
}

func workspaceRecommendationResponseMatches(got, want pageResponse) bool {
	return got.Status == want.Status && reflect.DeepEqual(got.Headers, want.Headers) &&
		workspaceRecommendationValueMatches(got.Body, want.Body, "body")
}

func workspaceQuoteResponseMatches(got, want pageResponse) bool {
	return got.Status == want.Status && reflect.DeepEqual(got.Headers, want.Headers) &&
		workspaceQuoteValueMatches(got.Body, want.Body, "body")
}

func workspaceRecommendationValueMatches(got, want any, path string) bool {
	switch expected := want.(type) {
	case map[string]any:
		actual, ok := got.(map[string]any)
		if !ok || len(actual) != len(expected) {
			return false
		}
		for key, value := range expected {
			member, exists := actual[key]
			if !exists || !workspaceRecommendationValueMatches(member, value, path+"."+key) {
				return false
			}
		}
		return true
	case []any:
		actual, ok := got.([]any)
		if !ok || len(actual) != len(expected) {
			return false
		}
		for i, value := range expected {
			if !workspaceRecommendationValueMatches(actual[i], value, path) {
				return false
			}
		}
		return true
	case json.Number:
		actual, ok := got.(json.Number)
		if !ok {
			return false
		}
		if path == "body.items.e_profit" || path == "body.items.score" {
			return withinFourULPs(actual, expected)
		}
		return actual == expected
	default:
		return reflect.DeepEqual(got, want)
	}
}

func workspaceQuoteValueMatches(got, want any, path string) bool {
	switch expected := want.(type) {
	case map[string]any:
		actual, ok := got.(map[string]any)
		if !ok || len(actual) != len(expected) {
			return false
		}
		for key, value := range expected {
			member, exists := actual[key]
			if !exists || !workspaceQuoteValueMatches(member, value, path+"."+key) {
				return false
			}
		}
		return true
	case []any:
		actual, ok := got.([]any)
		if !ok || len(actual) != len(expected) {
			return false
		}
		for i, value := range expected {
			if !workspaceQuoteValueMatches(actual[i], value, path) {
				return false
			}
		}
		return true
	case json.Number:
		actual, ok := got.(json.Number)
		if !ok {
			return false
		}
		if path == "body.e_profit" || path == "body.score" {
			return withinFourULPs(actual, expected)
		}
		return actual == expected
	default:
		return reflect.DeepEqual(got, want)
	}
}

func withinFourULPs(got, want json.Number) bool {
	actual, err := got.Float64()
	if err != nil || math.IsInf(actual, 0) || math.IsNaN(actual) {
		return false
	}
	expected, err := want.Float64()
	if err != nil || math.IsInf(expected, 0) || math.IsNaN(expected) {
		return false
	}
	lower, upper := expected, expected
	for range 4 {
		lower = math.Nextafter(lower, math.Inf(-1))
		upper = math.Nextafter(upper, math.Inf(1))
	}
	return actual >= lower && actual <= upper
}
