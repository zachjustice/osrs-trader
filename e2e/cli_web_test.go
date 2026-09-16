package e2e

import (
	"os"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// `flip web` used to bind a port and serve one Account's whole Portfolio --
// its offer ledger, decisions, overrides, realized flips -- to anything that
// could reach the bind address, with the Account chosen by whoever started
// the process. Under a shared, Account-owned journal that is an
// authorization hole wearing the shape of a feature: the rows know whose
// they are, but the server has no way to know whose request this is.
//
// So the server is closed until browser authentication exists. These tests
// hold that closure at the compiled-binary boundary, where an operator
// actually meets it, and check the two things a refusal has to get right:
// the operator learns which stage is missing, and the refusal lands before
// the server does anything at all.

// webRefusalArgvs are the ways an operator (or a script written against the
// previous build) reaches this command. Each must produce the same refusal:
// the flags that used to configure a running server, `--user` above all,
// must not be the difference between refusing and serving.
var webRefusalArgvs = [][]string{
	{"web"},
	{"web", "--user", harness.DefaultOwnerID},
	{"web", "--port", "8123"},
	{"web", "--host", "0.0.0.0", "--port", "8123", "--user", harness.DefaultOwnerID},
}

// assertWebRefused runs one argv and returns its result after checking the
// parts every refusal shares: a non-zero exit, guidance naming the missing
// authentication stage and the CLI that still works, and no sign that the
// server ever announced itself on a port.
func assertWebRefused(t *testing.T, w *harness.Workdir, argv []string) harness.Result {
	t.Helper()
	res := w.RunRaw(t, "", 0, argv...)
	if res.ExitCode == 0 {
		t.Fatalf("`flip %s` exited 0; the web server must refuse to start\nstdout:\n%s\nstderr:\n%s",
			strings.Join(argv, " "), res.Stdout, res.Stderr)
	}
	for _, want := range []string{"authentication", "flip accounts list", "--user"} {
		if !contains(res.Stderr, want) {
			t.Errorf("`flip %s` stderr does not mention %q, so the operator cannot tell what is missing "+
				"or what to use instead:\n%s", strings.Join(argv, " "), want, res.Stderr)
		}
	}
	if contains(res.Stdout, "Serving on") {
		t.Errorf("`flip %s` announced a bound port before refusing:\n%s", strings.Join(argv, " "), res.Stdout)
	}
	return res
}

// TestWebRefusesToStartAndCreatesNoJournal is the strongest form of "before
// any side effect": run the command where no journal exists at all and prove
// none appears.
//
// Opening a journal is the very first thing every other personal command
// does, and on a fresh install it CREATES the file. So an empty working
// directory afterwards means the refusal came before the journal open, which
// in turn comes before the startup Offer History File import, before the
// scheduler that journals scored runs, and before the listener.
func TestWebRefusesToStartAndCreatesNoJournal(t *testing.T) {
	for _, argv := range webRefusalArgvs {
		t.Run(strings.Join(argv, " "), func(t *testing.T) {
			w := harness.NewWorkdir(t)
			w.WriteConfig(t, harness.Config{})
			// A plugin Offer History File is sitting right there, holding an
			// offer no journal has ever seen. Starting the old server
			// imported it on construction, so its continued absence below is
			// direct evidence the import never ran.
			w.WriteTrades(t, harness.PluginJSON([]harness.TradeOffers{{
				ItemID: 561, Name: "Nature rune",
				Offers: []map[string]any{
					harness.PluginOffer("never-imported", true, 145, 100, "BOUGHT", int64Ptr(1000), harness.PluginOfferOpts{}),
				},
			}}))

			assertWebRefused(t, w, argv)

			if _, err := os.Stat(w.JournalPath()); !os.IsNotExist(err) {
				t.Errorf("a refused `flip web` created %s (stat error: %v); the refusal must come before "+
					"the journal is opened", w.JournalPath(), err)
			}
		})
	}
}

// TestWebRefusalLeavesAnOwnedPortfolioUntouched is the same guarantee
// against the database that actually matters: a populated, owned journal.
//
// The fixture is deliberately the one the old startup path would have
// changed. The Account exists, its ledger already holds offers, and the
// plugin's Offer History File holds a further offer the journal has never
// seen -- so a server that got as far as construction would import it, write
// ge_offers rows, and move the snapshot. Byte-identical personal tables
// afterwards mean nothing ran.
func TestWebRefusalLeavesAnOwnedPortfolioUntouched(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	w.SeedDefaultOwner(t)
	w.SeedOffers(t, []harness.GEOffer{
		harness.OfferRow("already-held", true, 140, 50, "BOUGHT", int64Ptr(500),
			harness.OfferRowOpts{ItemID: 561, ItemName: "Nature rune"}),
	})
	w.WriteTrades(t, harness.PluginJSON([]harness.TradeOffers{{
		ItemID: 561, Name: "Nature rune",
		Offers: []map[string]any{
			harness.PluginOffer("pending-import", true, 145, 100, "BOUGHT", int64Ptr(1000), harness.PluginOfferOpts{}),
		},
	}}))

	snapshot := func() string {
		db := harness.OpenJournalDBAsIs(t, w.JournalPath())
		defer db.Close()
		return harness.PersonalRowSnapshot(t, db, harness.V6PersonalTables)
	}
	before := snapshot()

	for _, argv := range webRefusalArgvs {
		assertWebRefused(t, w, argv)
	}

	after := snapshot()
	if after != before {
		t.Errorf("a refused `flip web` changed the owner's records\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if contains(after, "pending-import") {
		t.Error("the plugin's Offer History File was imported by a `flip web` that refused to start")
	}
}

func int64Ptr(v int64) *int64 { return &v }
