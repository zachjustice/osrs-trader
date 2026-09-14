package offers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// This file holds test infrastructure shared by the store tests
// (offers_test.go, observations_test.go, portfolio_test.go) and the
// plugin-import tests (plugin_test.go): the Account every store here belongs
// to, a store constructor, the expected-output JSON fixture shape both sides
// replay against, and the OfferRecord table builder the monotonicity tests
// use.

const pluginDir = "../../../e2e/testdata/plugin"

// row is the JSON shape one fixture's "rows" entries decode into --
// matches OfferStore.all_offers()'s column set exactly, including SQLite's
// dynamically-typed is_buy (0/1) rather than a bool.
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

func rowsFromStore(t *testing.T, store *OfferStore) []fixtureRow {
	t.Helper()
	all, err := store.AllOffers()
	if err != nil {
		t.Fatalf("AllOffers: %v", err)
	}
	out := make([]fixtureRow, len(all))
	for i, o := range all {
		isBuy := int64(0)
		if o.IsBuy {
			isBuy = 1
		}
		out[i] = fixtureRow{
			UUID: o.UUID, ItemID: o.ItemID, ItemName: o.ItemName, IsBuy: isBuy,
			Price: o.Price, QtyFilled: o.QtyFilled, QtyTotal: o.QtyTotal,
			Slot: o.Slot, State: o.State, CompletedAtMs: o.CompletedAtMs,
			PostedAtMs: o.PostedAtMs, ImportedAtMs: o.ImportedAtMs,
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UUID < out[j].UUID })
	return out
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

// testOwnerID is the Account every store in these tests belongs to. The
// offer tables are Account-owned, so a store cannot exist without one; tests
// that care about two Portfolios seed a second account explicitly.
const testOwnerID = "11111111-1111-4111-8111-111111111111"

// newTestJournal opens a fresh journal and seeds one account, returning both
// the pool owner and that account's repository.
func newTestJournal(t *testing.T) (*journal.Journal, *journal.UserJournal) {
	t.Helper()
	return newTestJournalFor(t, testOwnerID)
}

func newTestJournalFor(t *testing.T, owners ...string) (*journal.Journal, *journal.UserJournal) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "journal.db")
	j, err := journal.Open(dbPath)
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	t.Cleanup(func() { _ = j.Close() })
	for _, owner := range owners {
		seedAccount(t, j, owner)
	}
	u, err := j.ForUser(auth.UserID(owners[0]))
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	return j, u
}

func seedAccount(t *testing.T, j *journal.Journal, userID string) {
	t.Helper()
	if _, err := j.DB().Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, 'Operator', 'active', 'user', 1, 1)`,
		userID, userID+"@example.com", userID+"@example.com",
	); err != nil {
		t.Fatalf("seed account %s: %v", userID, err)
	}
}

func newStore(t *testing.T) *OfferStore {
	t.Helper()
	_, u := newTestJournal(t)
	return NewOfferStore(u)
}

// offer is a terse OfferRecord builder for the monotonicity table below:
// only uuid/state/qty_filled/price actually participate in the upsert's
// conflict resolution, so everything else is held constant.
func offer(uuid, state string, qtyFilled, price int64) OfferRecord {
	return OfferRecord{
		UUID: uuid, ItemID: 561, ItemName: "Nature rune", IsBuy: true,
		Price: price, QtyFilled: qtyFilled, QtyTotal: 100, State: state,
	}
}

func writeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
