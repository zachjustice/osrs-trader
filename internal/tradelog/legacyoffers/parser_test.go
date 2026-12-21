package legacyoffers

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// This file pins LoadPluginFile/ParsePluginJSON/FlattenOfferRecord's behavior
// against expected-output JSON fixtures in testdata/. Every scenario replays the
// exact plugin JSON bytes in e2e/testdata/plugin/ (or, where a
// scenario needs two dump files at once, hand-built JSON matching the same
// wire shape), so a mismatch here is a real behavioral regression, not a
// fixture-authoring artifact. The Offer merge's own monotonic conflict
// resolution is journal.Offers's invariant, not this package's, and is
// pinned by internal/journal's tests instead of here.

// TestFlattenOfferRecordSpentPresentAndAbsent pins the parsing rule
// for "sp" (spent): present and coercible -> a non-nil OfferRecord.Spent;
// absent (every record written by a plugin build before this field
// existed) -> nil, not a dropped record and not a zero value that would be
// mistaken for a real 0-gp fill.
func TestFlattenOfferRecordSpentPresentAndAbsent(t *testing.T) {
	withSpent := map[string]any{
		"uuid": "u1", "id": float64(554), "b": true, "p": float64(100),
		"cQIT": float64(10), "tQIT": float64(10), "s": float64(0), "st": "BOUGHT",
		"sp": float64(800),
	}
	rec, ok := FlattenOfferRecord(nil, "Fire rune", withSpent)
	if !ok {
		t.Fatal("expected FlattenOfferRecord to accept a record with a numeric sp")
	}
	if rec.Spent == nil || *rec.Spent != 800 {
		t.Errorf("Spent = %v, want 800", rec.Spent)
	}

	withoutSpent := map[string]any{
		"uuid": "u2", "id": float64(554), "b": true, "p": float64(100),
		"cQIT": float64(10), "tQIT": float64(10), "s": float64(0), "st": "BOUGHT",
	}
	rec2, ok := FlattenOfferRecord(nil, "Fire rune", withoutSpent)
	if !ok {
		t.Fatal("expected FlattenOfferRecord to accept a record with no sp key")
	}
	if rec2.Spent != nil {
		t.Errorf("Spent = %v, want nil for a record with no sp key", *rec2.Spent)
	}

	explicitNull := map[string]any{
		"uuid": "u3", "id": float64(554), "b": true, "p": float64(100),
		"cQIT": float64(10), "tQIT": float64(10), "s": float64(0), "st": "BOUGHT",
		"sp": nil,
	}
	rec3, ok := FlattenOfferRecord(nil, "Fire rune", explicitNull)
	if !ok {
		t.Fatal("expected FlattenOfferRecord to accept a record with an explicit null sp")
	}
	if rec3.Spent != nil {
		t.Errorf("Spent = %v, want nil for an explicit null sp", *rec3.Spent)
	}

	uncoercible := map[string]any{
		"uuid": "u4", "id": float64(554), "b": true, "p": float64(100),
		"cQIT": float64(10), "tQIT": float64(10), "s": float64(0), "st": "BOUGHT",
		"sp": "not-a-number",
	}
	if _, ok := FlattenOfferRecord(nil, "Fire rune", uncoercible); ok {
		t.Error("expected FlattenOfferRecord to drop a record with an uncoercible sp")
	}
}

// TestCleanImport parses happy.json, malformed.json, in_flight.json and
// partial_fill.json, covering every offer state (BOUGHT/SOLD/BUYING/SELLING/
// CANCELLED_BUY/CANCELLED_SELL) and malformed.json's dropped rows, against
// testdata/clean_import.json.
func TestCleanImport(t *testing.T) {
	var fixture struct {
		Rows []fixtureRow `json:"rows"`
	}
	loadFixture(t, "clean_import.json", &fixture)

	var records []journal.OfferRecord
	for _, name := range []string{"happy.json", "malformed.json", "in_flight.json", "partial_fill.json"} {
		records = append(records, parseFile(t, filepath.Join(pluginDir, name))...)
	}
	assertRowsEqual(t, recordsToRows(records), fixture.Rows)
}

// TestMalformedDropsBadRows parses malformed.json alone: a row missing
// "uuid" and a row whose "p" is a non-numeric string are both dropped
// without failing the file; a well-formed row and a trade with an empty
// sO[] are handled -- against testdata/malformed_truncated.json.
func TestMalformedDropsBadRows(t *testing.T) {
	var fixture struct {
		Rows []fixtureRow `json:"rows"`
	}
	loadFixture(t, "malformed_truncated.json", &fixture)

	records := parseFile(t, filepath.Join(pluginDir, "malformed.json"))
	assertRowsEqual(t, recordsToRows(records), fixture.Rows)
}

// TestTruncatedJSONErrors proves a genuinely truncated/invalid JSON file
// surfaces an *ImportError rather than crashing or silently parsing
// nothing.
func TestTruncatedJSONErrors(t *testing.T) {
	dir := t.TempDir()
	truncatedPath := filepath.Join(dir, "trades.json")
	if err := os.WriteFile(truncatedPath, []byte(`{"trades": [{"id": 1, "name": "X", "h": {"sO": [`), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := LoadPluginFile(truncatedPath)
	if err == nil {
		t.Fatal("expected an error loading truncated/invalid JSON")
	}
	if _, ok := err.(*ImportError); !ok {
		t.Errorf("expected *ImportError, got %T: %v", err, err)
	}
}
