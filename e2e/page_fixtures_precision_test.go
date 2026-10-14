package e2e

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureResponse(t *testing.T, raw string) pageResponse {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var response pageResponse
	if err := dec.Decode(&response); err != nil {
		t.Fatal(err)
	}
	return response
}

func TestWorkspaceRecommendationFixtureComparison(t *testing.T) {
	t.Parallel()
	// amd64 and arm64 produce adjacent float64 results for these market
	// calculations. All other response members remain an exact contract.
	want := fixtureResponse(t, `{"status":200,"body":{"items":[{"item_id":892,"qty":11000,"e_profit":26529.220629303683,"score":30434.67416572564}]}}`)
	tests := []struct {
		name  string
		live  string
		match bool
	}{
		{"amd64 rounding", `{"status":200,"body":{"items":[{"item_id":892,"qty":11000,"e_profit":26529.22062930368,"score":30434.674165725635}]}}`, true},
		{"material profit change", `{"status":200,"body":{"items":[{"item_id":892,"qty":11000,"e_profit":26529.221629303683,"score":30434.67416572564}]}}`, false},
		{"quantity change", `{"status":200,"body":{"items":[{"item_id":892,"qty":11001,"e_profit":26529.220629303683,"score":30434.67416572564}]}}`, false},
		{"extra field", `{"status":200,"body":{"items":[{"item_id":892,"qty":11000,"e_profit":26529.220629303683,"score":30434.67416572564,"unexpected":true}]}}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := workspaceRecommendationResponseMatches(fixtureResponse(t, tt.live), want); got != tt.match {
				t.Errorf("match = %t, want %t", got, tt.match)
			}
		})
	}
}

func TestWorkspaceQuoteFixtureComparison(t *testing.T) {
	t.Parallel()
	// Quote derives the same market floats as a Recommendation. Only its
	// e_profit and score may differ within four ULPs across architectures.
	want := fixtureResponse(t, `{"status":200,"body":{"item_id":555,"qty":20,"e_profit":16.51335552916484,"score":34811.41334386745}}`)
	tests := []struct {
		name  string
		live  string
		match bool
	}{
		{"amd64 rounding", `{"status":200,"body":{"item_id":555,"qty":20,"e_profit":16.513355529164838,"score":34811.41334386744}}`, true},
		{"material profit change", `{"status":200,"body":{"item_id":555,"qty":20,"e_profit":16.513355529164,"score":34811.41334386745}}`, false},
		{"quantity change", `{"status":200,"body":{"item_id":555,"qty":21,"e_profit":16.51335552916484,"score":34811.41334386745}}`, false},
		{"extra field", `{"status":200,"body":{"item_id":555,"qty":20,"e_profit":16.51335552916484,"score":34811.41334386745,"unexpected":true}}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := workspaceFixtureResponseMatches(filepath.Join(webFixtureDir, "workspace-responses.json"), "quote_partially_capped", fixtureResponse(t, tt.live), want); got != tt.match {
				t.Errorf("match = %t, want %t", got, tt.match)
			}
		})
	}
}
