package main

import (
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/backtest"
)

func TestResolveBacktestUniverse(t *testing.T) {
	tests := []struct {
		name             string
		source           string
		universe         string
		universeFlagSet  bool
		itemIDs          string
		admissionAudit   string
		want             backtest.UniverseMode
		wantErrorContain string
	}{
		{name: "api default remains valid", source: "api", universe: "top-volume", want: backtest.UniverseTopVolume},
		{name: "db compatibility", source: "db", universe: "top-volume", universeFlagSet: true, want: backtest.UniverseTopVolume},
		{name: "db prefilter", source: "db", universe: "prefilter", universeFlagSet: true, want: backtest.UniversePrefilter},
		{name: "audit", source: "db", universe: "prefilter", universeFlagSet: true, admissionAudit: "1", want: backtest.UniversePrefilter},
		{name: "unknown", source: "db", universe: "future", universeFlagSet: true, wantErrorContain: "must be"},
		{name: "universe flag on api", source: "api", universe: "top-volume", universeFlagSet: true, wantErrorContain: "only with --source db"},
		{name: "prefilter on api", source: "api", universe: "prefilter", wantErrorContain: "requires --source db"},
		{name: "prefilter explicit IDs", source: "db", universe: "prefilter", itemIDs: "1", wantErrorContain: "cannot be combined"},
		{name: "audit top volume", source: "db", universe: "top-volume", admissionAudit: "1", wantErrorContain: "--admission-audit requires"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveBacktestUniverse(tt.source, tt.universe, tt.universeFlagSet, tt.itemIDs, tt.admissionAudit)
			if tt.wantErrorContain != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErrorContain) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErrorContain)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("mode = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestValidateBacktestTopN(t *testing.T) {
	for _, topN := range []int{-1, 0} {
		if err := validateBacktestTopN(topN, false); err == nil || !strings.Contains(err.Error(), "greater than zero") {
			t.Errorf("topN %d: error = %v, want greater-than-zero refusal", topN, err)
		}
	}
	if err := validateBacktestTopN(1, false); err != nil {
		t.Fatalf("topN 1: %v", err)
	}
	if err := validateBacktestTopN(0, true); err != nil {
		t.Fatalf("explicit item IDs make topN irrelevant: %v", err)
	}
}
