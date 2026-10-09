package main

import (
	"testing"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// TestServedSemanticsIsItsOwnStratum pins the numbering scoringSemantics'
// doc comment promises: the value journaled before local mode was removed is not served
// semantics, and served rows sit above it, so the two never share a
// calibration stratum and the next scoring change has to move past both.
func TestServedSemanticsIsItsOwnStratum(t *testing.T) {
	if journal.ServedSemantics(scoringSemantics) {
		t.Fatalf("scoringSemantics %d is served semantics; scheduler and served rows would share a stratum", scoringSemantics)
	}
	if journal.SemanticsServedRecommendation <= scoringSemantics {
		t.Fatalf("served semantics %d must be above scoringSemantics %d", journal.SemanticsServedRecommendation, scoringSemantics)
	}
}
