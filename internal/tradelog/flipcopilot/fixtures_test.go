package flipcopilot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// This file holds test infrastructure shared across the package's tests: the
// expected-output JSON fixture shape ImportOffers's scenarios replay
// against, a fake offerRepository that records upserts in memory (so these
// tests never open a database), and small OfferRecord/file builders.

const pluginDir = "../../../e2e/testdata/plugin"

// fixtureRow is the JSON shape one fixture's "rows" entries decode into.
type fixtureRow struct {
	UUID          string `json:"uuid"`
	ItemID        int64  `json:"item_id"`
	ItemName      string `json:"item_name"`
	IsBuy         int64  `json:"is_buy"`
	Price         int64  `json:"price"`
	QtyFilled     int64  `json:"qty_filled"`
	QtyTotal      int64  `json:"qty_total"`
	Slot          *int64 `json:"slot"`
	State         string `json:"state"`
	CompletedAtMs *int64 `json:"completed_at_ms"`
	PostedAtMs    *int64 `json:"posted_at_ms"`
	ImportedAtMs  int64  `json:"imported_at_ms"`
}

func loadFixture(t *testing.T, name string, v any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("decode fixture %s: %v", name, err)
	}
}

func ptrEq(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func assertRowsEqual(t *testing.T, got, want []fixtureRow) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("row count = %d, want %d\ngot:  %+v\nwant: %+v", len(got), len(want), got, want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.UUID != w.UUID || g.ItemID != w.ItemID || g.ItemName != w.ItemName ||
			g.IsBuy != w.IsBuy || g.Price != w.Price || g.QtyFilled != w.QtyFilled ||
			g.QtyTotal != w.QtyTotal || !ptrEq(g.Slot, w.Slot) || g.State != w.State ||
			!ptrEq(g.CompletedAtMs, w.CompletedAtMs) || !ptrEq(g.PostedAtMs, w.PostedAtMs) ||
			g.ImportedAtMs != w.ImportedAtMs {
			t.Errorf("row %d mismatch:\n got:  %+v\n want: %+v", i, g, w)
		}
	}
}

// fakeOfferRepository is an in-memory stand-in for the real journal.Offers
// repository: it satisfies offerRepository (just UpsertOffers) so
// ImportOffers's file/parsing orchestration can be exercised without a
// database. It applies a plain last-write-wins upsert by uuid -- the
// monotonic conflict-resolution guard is journal.Offers.UpsertOffers's own
// invariant and is pinned by internal/journal's tests, not duplicated here.
type fakeOfferRepository struct {
	byUUID       map[string]journal.OfferRecord
	importedAtMs map[string]int64
}

func newFakeOfferRepository() *fakeOfferRepository {
	return &fakeOfferRepository{
		byUUID:       map[string]journal.OfferRecord{},
		importedAtMs: map[string]int64{},
	}
}

func (f *fakeOfferRepository) UpsertOffers(records []journal.OfferRecord, importedAtMs int64) (int, error) {
	for _, r := range records {
		f.byUUID[r.UUID] = r
		f.importedAtMs[r.UUID] = importedAtMs
	}
	return len(records), nil
}

func (f *fakeOfferRepository) OfferExists(uuid string) bool {
	_, ok := f.byUUID[uuid]
	return ok
}

func (f *fakeOfferRepository) rows() []fixtureRow {
	out := make([]fixtureRow, 0, len(f.byUUID))
	for uuid, r := range f.byUUID {
		isBuy := int64(0)
		if r.IsBuy {
			isBuy = 1
		}
		out = append(out, fixtureRow{
			UUID: r.UUID, ItemID: r.ItemID, ItemName: r.ItemName, IsBuy: isBuy,
			Price: r.Price, QtyFilled: r.QtyFilled, QtyTotal: r.QtyTotal,
			Slot: r.Slot, State: r.State, CompletedAtMs: r.CompletedAtMs,
			PostedAtMs: r.PostedAtMs, ImportedAtMs: f.importedAtMs[uuid],
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UUID < out[j].UUID })
	return out
}

func writeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// ImportOffers is the test-only backup+live orchestration the production
// package no longer carries: the server reads no local file.
type offerRepository interface {
	UpsertOffers(records []journal.OfferRecord, importedAtMs int64) (int, error)
}

// ImportOffers imports backup then live plugin JSON (live wins on
// conflicting uuids). Both paths are optional and silently skipped if
// missing -- a fresh install (no trades yet, or a player who just added
// the plugin) has neither file, and that must not be an error. Pass
// importedAtMs to pin the stamp (used by tests); nil uses clock.Now().
//
// The stamp is Unix MILLISECONDS, matching ge_offers.imported_at_ms and
// every other time column in the owned schema; the proof-of-concept
// journal's seconds-based imported_at is a conversion input, not a unit this
// path still writes.
func ImportOffers(repository offerRepository, livePath, backupPath string, importedAtMs *int64) (journal.ImportResult, error) {
	ts := int64(clock.Now() * 1000)
	if importedAtMs != nil {
		ts = *importedAtMs
	}

	total := 0
	if backupPath != "" {
		if _, err := os.Stat(ExpandUser(backupPath)); err == nil {
			backupRaw, err := LoadPluginFile(backupPath)
			if err != nil {
				return journal.ImportResult{}, err
			}
			n, err := repository.UpsertOffers(ParsePluginJSON(backupRaw), ts)
			if err != nil {
				return journal.ImportResult{}, err
			}
			total += n
		}
	}

	var liveOffers []journal.OfferRecord
	if _, err := os.Stat(ExpandUser(livePath)); err == nil {
		liveRaw, err := LoadPluginFile(livePath)
		if err != nil {
			return journal.ImportResult{}, err
		}
		liveOffers = ParsePluginJSON(liveRaw)
		n, err := repository.UpsertOffers(liveOffers, ts)
		if err != nil {
			return journal.ImportResult{}, err
		}
		total += n
	}

	return journal.ImportResult{ImportedAtMs: ts, OffersProcessed: total, LiveOfferCount: len(liveOffers)}, nil
}
