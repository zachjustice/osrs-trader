package e2e

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// This file covers what the owned journal changed about `flip run --live`:
// the local import path reads and writes one operator's Portfolio, so it
// needs to know whose before it touches the plugin's dump at all.
//
// `--live` is the interesting case precisely because `--no-journal` is the
// escape hatch that frees an ordinary run from naming an owner. A live run
// is not browsing: it imports offers, computes a budget from them, and both
// of those are personal. `--no-journal --live` therefore still requires an
// account, and these tests pin that.

// secondAccountID is the other Account these tests seed. It is deliberately
// not harness.DefaultOwnerID, which the CLI helpers supply automatically.
const secondAccountID = "00000000-0000-4000-8000-000000000002"

// sharedTrades is the plugin dump both Accounts import: uuid `shared-1`
// (100 gp x 5) in slot 0, and `shared-2` (200 gp x 3, always still BUYING)
// in slot 1.
//
// Only the first offer varies, and only in the three fields that say whether
// it has completed -- because the first offer finishing BETWEEN the two
// imports is the entire experiment. One builder keeps that difference in the
// call, where the test can be read, instead of split across two near-copies.
func sharedTrades(firstState string, firstQtyFilled int64, firstCompletedAtMs *int64) []byte {
	first := harness.PluginOffer("shared-1", true, 100, firstQtyFilled, firstState, firstCompletedAtMs,
		harness.PluginOfferOpts{TQIT: i64p(5)})
	first["s"] = 0
	second := harness.PluginOffer("shared-2", true, 200, 0, "BUYING", nil, harness.PluginOfferOpts{TQIT: i64p(3)})
	second["s"] = 1
	return harness.PluginJSON([]harness.TradeOffers{
		{ItemID: 554, Name: "Fire rune", Offers: []map[string]any{first, second}},
	})
}

// bothOffersOpen: nothing has filled yet -- 100*5 + 200*3 = 1100 committed.
func bothOffersOpen() []byte { return sharedTrades("BUYING", 0, nil) }

// firstOfferFilled: the same two uuids a moment later, with `shared-1`
// complete -- only 200*3 = 600 is still committed.
func firstOfferFilled() []byte {
	return sharedTrades("BOUGHT", 5, i64p(1787260000000))
}

// TestRunLiveRequiresAnExplicitAccount pins that the live import path
// validates its owner FIRST. `--no-journal` suppresses the run record, not
// the import -- and an import that guessed an owner would file one
// operator's GE offers under another's Portfolio.
//
// The proof is not just the message: after each refusal, journal.db holds no
// ge_offers row at all, even though a perfectly readable trades.json is
// sitting there waiting to be imported.
func TestRunLiveRequiresAnExplicitAccount(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "omitted",
			args: []string{"run", "--live", "--no-journal"},
			want: "--user is required",
		},
		{
			name: "malformed",
			args: []string{"run", "--live", "--no-journal", "--user", "not-an-account"},
			want: "is not an account id",
		},
		{
			name: "nonexistent",
			args: []string{"run", "--live", "--no-journal", "--user", "11111111-2222-4333-8444-555555555555"},
			want: "no account",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			fw := harness.NewFakeWiki(t, "testdata/wiki")
			w.WriteConfig(t, runBaseCfg())
			w.SeedDefaultOwner(t) // an account exists; none of these names it
			w.WriteTrades(t, bothOffersOpen())

			res := w.RunRaw(t, fw.BaseURL(), runNow, tc.args...)
			if res.ExitCode == 0 {
				t.Fatalf("expected a nonzero exit, got 0\nstdout:\n%s", res.Stdout)
			}
			if !strings.Contains(res.Stderr, tc.want) {
				t.Errorf("stderr = %q, want it to contain %q", res.Stderr, tc.want)
			}
			if !strings.Contains(res.Stderr, "flip accounts list") {
				t.Errorf("stderr = %q, want it to point at `flip accounts list`", res.Stderr)
			}

			db := harness.OpenJournalDB(t, w.JournalPath())
			defer db.Close()
			if n := countJournalRows(t, db, "SELECT count(*) FROM ge_offers"); n != 0 {
				t.Errorf("a refused invocation imported %d offers; the owner is validated before any personal read or write", n)
			}
		})
	}
}

// TestTwoAccountsImportingOneMachineKeepIndependentPortfolios is the local
// import's whole ownership story through the compiled binary: one operator
// machine, one plugin dump path, two Accounts on one journal.db.
//
// The two runs read the file at different moments, which is what makes the
// result falsifiable. The first Account imports both offers while they are
// open; the second imports the same uuids after one of them has completed.
// A shared ledger would give both runs the same budget (and the monotonic
// upsert would quietly advance the first Account's row to BOUGHT). Two
// Portfolios means two rows per uuid, two states, and two budgets.
func TestTwoAccountsImportingOneMachineKeepIndependentPortfolios(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())
	w.SeedDefaultOwner(t)
	seedSecondAccount(t, w)

	// First Account: both offers still open -> 1100 committed, 2 slots busy.
	w.WriteTrades(t, bothOffersOpen())
	first := liveSummaryFor(t, w, fw, harness.DefaultOwnerID)
	if first.OpenOffers != 2 || first.CommittedGold != 1100 || first.RemainingSlots != 6 {
		t.Fatalf("first Account's live summary = %+v, want 2 open offers / 1100 committed / 6 slots free", first)
	}

	// Second Account: the same uuids, one of them now filled -> 600
	// committed, 1 slot busy. Its budget is computed from ITS rows.
	w.WriteTrades(t, firstOfferFilled())
	second := liveSummaryFor(t, w, fw, secondAccountID)
	if second.OpenOffers != 1 || second.CommittedGold != 600 || second.RemainingSlots != 7 {
		t.Fatalf("second Account's live summary = %+v, want 1 open offer / 600 committed / 7 slots free", second)
	}

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()

	// One row per (Account, uuid): the same two uuids exist twice, and the
	// second Account's newer snapshot did not advance the first's rows.
	for _, want := range []struct {
		owner, uuid, state string
	}{
		{harness.DefaultOwnerID, "shared-1", "BUYING"},
		{harness.DefaultOwnerID, "shared-2", "BUYING"},
		{secondAccountID, "shared-1", "BOUGHT"},
		{secondAccountID, "shared-2", "BUYING"},
	} {
		var state string
		err := db.QueryRow(
			"SELECT state FROM ge_offers WHERE user_id = ? AND uuid = ?", want.owner, want.uuid,
		).Scan(&state)
		if err != nil {
			t.Fatalf("read %s/%s: %v", want.owner, want.uuid, err)
		}
		if state != want.state {
			t.Errorf("%s's %s is %q, want %q -- one Account's import moved another's row",
				want.owner, want.uuid, state, want.state)
		}
	}
	if n := countJournalRows(t, db, "SELECT count(*) FROM ge_offers"); n != 4 {
		t.Errorf("ge_offers holds %d rows, want 4 (two uuids, two Accounts)", n)
	}

	// Imported rows carry the invocation's own millisecond, not a second, a
	// float, or a value derived from anything else. FLIP_NOW pins both runs
	// to the same instant, so every row reads exactly runNow in ms.
	wantImportedAt := int64(runNow * 1000)
	rows, err := db.Query("SELECT user_id, uuid, imported_at_ms, device_id FROM ge_offers")
	if err != nil {
		t.Fatalf("read imported stamps: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var owner, uuid string
		var importedAt int64
		var deviceID *string
		if err := rows.Scan(&owner, &uuid, &importedAt, &deviceID); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if importedAt != wantImportedAt {
			t.Errorf("%s/%s imported_at_ms = %d, want the invocation clock in ms (%d)",
				owner, uuid, importedAt, wantImportedAt)
		}
		// A local import came off this machine's filesystem, not from a
		// Linked device, and says so.
		if deviceID != nil {
			t.Errorf("%s/%s claims device provenance %q for a local import", owner, uuid, *deviceID)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate imported stamps: %v", err)
	}
}

// liveSummaryFor runs one owner's `run --live` and returns its live summary.
func liveSummaryFor(t *testing.T, w *harness.Workdir, fw *harness.FakeWiki, owner string) runJSONLive {
	t.Helper()
	res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--live", "--no-journal", "--json", "--user", owner)
	out := parseRunJSON(t, res.Stdout)
	if out.Live == nil {
		t.Fatalf("owner %s: expected a live summary under --live, got:\n%s", owner, res.Stdout)
	}
	return *out.Live
}

// seedSecondAccount creates the other Account in the workdir's journal.
func seedSecondAccount(t *testing.T, w *harness.Workdir) {
	t.Helper()
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	harness.SeedAccountRow(t, db, secondAccountID)
}

func countJournalRows(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("count (%s): %v", query, err)
	}
	return n
}
