package e2e

import (
	"database/sql"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// The owned-journal cutover's integration gate.
//
// Every other suite in this file's neighbourhood tests one track of the
// cutover against its own fixtures: the identity feature's bootstrap
// command, the conversion's preflight, the conversion's execution, the
// owned runtime, the closed web surface. Each of those tracks was built
// separately and each is green on its own. That is exactly the condition
// under which an integration conflict survives: two correct halves that
// disagree about the thing between them.
//
// So these tests deliberately use no fixture where a real artifact will do.
// The Account is the one `flip accounts bootstrap` creates, not a UUID
// written here. The conversion's planned counts are compared against the
// conversion's own converted counts, not against numbers typed into an
// expectation. The converted journal's schema is compared against a journal
// the ordinary create path produced, not against a copy of the schema.
//
// What a failure here means is narrower and more useful than "something
// broke": two independently verified halves of the cutover do not agree,
// and the combined binary is the first place that shows.

// cutoverNow is the frozen clock every case here runs under. It is
// bootstrapNow so the Account these tests convert carries exactly the
// timestamps cli_accounts_bootstrap_test.go pins.
const cutoverNow = bootstrapNow

// conversionTables are the personal tables the conversion reports on: the
// seven the source holds, plus plugin_devices, which is reported because
// "source=0 converted=0" is a real claim -- the target gains the table and
// no row invents a device that never existed.
var conversionTables = append(append([]string{}, harness.V6PersonalTables...), "plugin_devices")

// rehearsal is one completed operator rehearsal: the Account the identity
// feature created, the legacy source it owned, and the two recovery
// artifacts the conversion produced.
type rehearsal struct {
	w        *harness.Workdir
	userID   string
	identity identityRecord
	backup   string
	report   string

	// legacyRows is the source's personal record as it stood immediately
	// before the conversion, in SQLite's own quote() representation.
	legacyRows string
	// dryRun and convert are the two invocations' output, kept so a test
	// can reconcile what was planned against what happened.
	dryRun  harness.Result
	convert harness.Result
}

// bootstrapAnAccount runs the real identity feature in its own sandbox and
// returns the journal it wrote, together with the Account it created.
//
// The returned database is the identity feature's actual output. Nothing
// here edits it, and no other test shares it.
func bootstrapAnAccount(t *testing.T) (*sql.DB, identityRecord) {
	t.Helper()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	res := w.RunStdin(t, []byte(sentinelPassword), "", cutoverNow, bootstrapArgs()...)
	if res.ExitCode != 0 {
		t.Fatalf("bootstrap exit=%d\nstdout:\n%s\nstderr:\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	out := parseBootstrapOutput(t, res)
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	identity := readIdentity(t, db)
	assertIdentityIsTheBootstrappedAdmin(t, identity, out.UserID)
	return db, identity
}

// rehearseCutover performs the operator workflow up to and including the
// commit, and fails the test at the first step that does not succeed.
//
// The sequencing it encodes is the supported one, and is not arbitrary: an
// operator bootstrapped their Account while the journal was still the
// proof-of-concept schema plus the identity tables (version 7), and
// converts afterwards. See TestAccountsBootstrapRefusesTheProofOfConceptJournalWithoutTouchingIt
// for why no ordinary command, bootstrap included, may open that journal
// any more.
func rehearseCutover(t *testing.T) rehearsal {
	t.Helper()
	identityDB, identity := bootstrapAnAccount(t)

	// The operator's own machine: the version-6 personal record they have
	// been trading against for months, owned by the Account above.
	w := harness.NewWorkdir(t)
	userID := harness.SeedV7JournalWithAccount(t, w.JournalPath(), identityDB)
	if userID != identity.UserID {
		t.Fatalf("transplanted Account id = %q, want the bootstrapped %q", userID, identity.UserID)
	}
	seedConversionExtras(t, w)

	r := rehearsal{w: w, userID: userID, identity: identity}
	r.backup = filepath.Join(recoveryDir(t, w), "journal-before-owner.db")
	r.report = r.backup + migrationReportSuffix
	r.legacyRows = harness.PersonalRowSnapshot(t,
		harness.OpenJournalDBAsIs(t, w.JournalPath()), harness.V6PersonalTables)

	// Preflight, which must change nothing at all.
	before := snapshotDirectory(t, w.Dir)
	r.dryRun = w.RunRaw(t, "", cutoverNow, "accounts", "migrate-owner",
		"--user", userID, "--backup", r.backup, "--dry-run")
	if r.dryRun.ExitCode != 0 {
		t.Fatalf("dry-run exit=%d\nstdout:\n%s\nstderr:\n%s", r.dryRun.ExitCode, r.dryRun.Stdout, r.dryRun.Stderr)
	}
	if !strings.Contains(r.dryRun.Stdout, "Ownership migration preflight: READY") {
		t.Fatalf("preflight is not ready for a bootstrapped Account:\n%s", r.dryRun.Stdout)
	}
	if after := snapshotDirectory(t, w.Dir); after != before {
		t.Fatalf("dry-run changed the operator's filesystem\nbefore:\n%s\nafter:\n%s", before, after)
	}

	r.convert = w.RunRaw(t, "", cutoverNow, "accounts", "migrate-owner",
		"--user", userID, "--backup", r.backup)
	if r.convert.ExitCode != 0 {
		t.Fatalf("conversion exit=%d\nstdout:\n%s\nstderr:\n%s", r.convert.ExitCode, r.convert.Stdout, r.convert.Stderr)
	}
	if !strings.Contains(r.convert.Stdout, "Ownership migration: COMMITTED") {
		t.Fatalf("conversion did not commit:\n%s", r.convert.Stdout)
	}
	return r
}

// TestOwnedJournalCutoverRehearsal is the operator rehearsal the cutover
// cannot land without: a supported legacy source whose Account the identity
// feature created, previewed without writing, converted, and then
// reconciled fact by fact against the verified backup on one side and the
// converted journal on the other.
//
// The two halves are opened independently of the conversion that produced
// them -- this test never asks the converter whether it succeeded. It asks
// the two databases.
func TestOwnedJournalCutoverRehearsal(t *testing.T) {
	r := rehearseCutover(t)

	// -- the backup is the source that was converted, still legacy --------
	backupDB := harness.OpenJournalDBAsIs(t, r.backup)
	if version := queryInt(t, backupDB, "PRAGMA user_version"); version != 7 {
		t.Errorf("backup user_version = %d, want the legacy 7 that makes it a restore path", version)
	}
	if got := harness.PersonalRowSnapshot(t, backupDB, harness.V6PersonalTables); got != r.legacyRows {
		t.Errorf("backup is not the source that was converted\nsource:\n%s\nbackup:\n%s", r.legacyRows, got)
	}
	var integrity string
	if err := backupDB.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Errorf("backup integrity_check = %q (%v)", integrity, err)
	}
	if got := readIdentity(t, backupDB); got != r.identity {
		t.Errorf("backup does not carry the Account that owned the source\nwant: %+v\ngot:  %+v", r.identity, got)
	}
	assertPrivate(t, r.backup)
	assertPrivate(t, r.report)

	// -- the Account survives the conversion exactly ----------------------
	//
	// Field for field, including the Argon2id encoded hash. An operator
	// whose credential did not survive the conversion cannot log in to the
	// service this cutover exists to enable, and nothing else in the
	// pipeline would notice: every personal row would still be correctly
	// owned by an Account nobody can authenticate as.
	converted := harness.OpenJournalDBAsIs(t, r.w.JournalPath())
	got := readIdentity(t, converted)
	if got != r.identity {
		t.Errorf("the converted journal's Account is not the bootstrapped one\nwant: %+v\ngot:  %+v", r.identity, got)
	}
	assertIdentityIsTheBootstrappedAdmin(t, got, r.userID)
	if counts := identityCounts(t, converted); counts != [4]int{1, 1, 1, 1} {
		t.Errorf("identity row counts = %v, want the bootstrap's one of each", counts)
	}
	assertNoSecrets(t, "conversion stdout", r.convert.Stdout)
	assertNoSecrets(t, "conversion report", string(readReport(t, r.report)))

	// -- every personal row is owned, and owned by this Account -----------
	if version := queryInt(t, converted, "PRAGMA user_version"); version != harness.JournalSchemaVersion {
		t.Fatalf("converted user_version = %d, want the current %d", version, harness.JournalSchemaVersion)
	}
	for _, table := range harness.V6PersonalTables {
		if got := queryInt64(t, converted,
			`SELECT count(*) FROM "`+table+`" WHERE user_id <> ?`, r.userID); got != 0 {
			t.Errorf("%d converted %s row(s) are owned by somebody else", got, table)
		}
	}

	// -- every supported source fact, against its documented mapping ------
	//
	// These are the same facts docs/owner-migration.md's mapping table
	// names, read here from the two databases rather than from the report.
	assertRow(t, converted, `SELECT created_at_ms, score_generated_at_ms, source, git_sha, semantics
		FROM runs WHERE created_at_ms = 1750000000000`,
		int64(1750000000000), nil, "import", "abc123", int64(13))
	assertRow(t, converted, `SELECT created_at_ms, score_generated_at_ms, source, git_sha, semantics
		FROM runs WHERE created_at_ms = 1751000001000`,
		int64(1751000001000), int64(1751000000000), "import", "tick-sha", int64(14))
	if got := queryInt64(t, converted, `SELECT count(*) FROM runs WHERE run_id > 4`); got != 0 {
		t.Errorf("%d run(s) kept a legacy second-based identity", got)
	}
	assertRow(t, converted, `SELECT buy_price, sell_price, qty, p_buy_lcb, ess_sell, expected_hold_h
		FROM suggestions WHERE item_id = 561`,
		int64(94), int64(99), int64(12000), 0.62, 28.25, 1.25)
	assertRow(t, converted, `SELECT p_buy_lcb, p_sell_lcb, ess_buy, ess_sell, sell_window_hours, expected_hold_h
		FROM suggestions WHERE item_id = 565`, nil, nil, nil, nil, nil, nil)
	assertRow(t, converted, `SELECT imported_at_ms, posted_at_ms, completed_at_ms, spent, slot
		FROM ge_offers WHERE uuid = 'offer-nature-buy'`,
		int64(1750002000000), int64(1750000100000), int64(1750001800000), int64(1128000), int64(3))
	assertRow(t, converted, `SELECT observed_at_ms, imported_at_ms, qty_filled, spent, kind
		FROM ge_offer_observations WHERE event_id = 'event-2'`,
		int64(1750001800000), int64(1750002000000), int64(12000), int64(1128000), "terminal")
	assertRow(t, converted, `SELECT updated_at_ms FROM flip_overrides WHERE uuid = 'offer-nature-buy'`,
		int64(1750002100000))
	assertRow(t, converted, `SELECT notified_at_ms FROM notified_fills WHERE uuid = 'offer-nature-buy'`,
		int64(1750002200000))
	assertRow(t, converted, `SELECT decided_at_ms, offer_uuid, decision_id
		FROM decisions WHERE item_id = 561`,
		int64(1750000050000), "offer-nature-buy", "22222222-2222-4222-8222-222222222222")
	if got := queryInt64(t, converted, `SELECT count(DISTINCT decision_id) FROM decisions`); got != 4 {
		t.Errorf("distinct Decision ids = %d, want 4 (no record merged away)", got)
	}

	// -- and no provenance was invented -----------------------------------
	for _, table := range []string{"ge_offers", "ge_offer_observations", "decisions"} {
		if got := queryInt64(t, converted,
			`SELECT count(*) FROM "`+table+`" WHERE device_id IS NOT NULL`); got != 0 {
			t.Errorf("%s invented Linked-device provenance on %d row(s)", table, got)
		}
	}
}

// TestPreflightPlanMatchesWhatConversionProduces joins the two tracks that
// were developed independently and never had to agree until now.
//
// Preflight simulates the conversion against an in-memory copy of the
// target schema and reports what it WOULD produce; execution does the
// conversion and reports what it DID produce. An operator's whole decision
// to convert rests on the first number describing the second. For a source
// nothing changed between the two runs, "source", "target" and "converted"
// are three readings of one quantity, so any disagreement is a defect in
// one of the two tracks -- and a silent one, because both runs succeed.
//
// The counts are read out of the two commands' own output rather than
// compared against a constant, so this stays true when the fixture changes.
func TestPreflightPlanMatchesWhatConversionProduces(t *testing.T) {
	r := rehearseCutover(t)
	converted := harness.OpenJournalDBAsIs(t, r.w.JournalPath())
	backupDB := harness.OpenJournalDBAsIs(t, r.backup)

	for _, table := range conversionTables {
		planned := parseCountLine(t, r.dryRun.Stdout, table, "target")
		plannedSource := parseCountLine(t, r.dryRun.Stdout, table, "source")
		reported := parseCountLine(t, r.convert.Stdout, table, "converted")
		reportedSource := parseCountLine(t, r.convert.Stdout, table, "source")

		// What the target actually holds, and what the legacy backup
		// actually held -- neither command gets to answer this part.
		inTarget := queryInt64(t, converted, `SELECT count(*) FROM "`+table+`"`)
		var inBackup int64
		if table != "plugin_devices" {
			inBackup = queryInt64(t, backupDB, `SELECT count(*) FROM "`+table+`"`)
		}

		if planned != reported {
			t.Errorf("%s: preflight planned %d row(s), conversion reported %d -- "+
				"the preview an operator approves does not describe the conversion they get",
				table, planned, reported)
		}
		if plannedSource != reportedSource || plannedSource != inBackup {
			t.Errorf("%s: source counts disagree -- preflight=%d conversion=%d backup=%d",
				table, plannedSource, reportedSource, inBackup)
		}
		if reported != inTarget {
			t.Errorf("%s: conversion reported %d converted row(s), the converted journal holds %d -- "+
				"a successful conversion whose report cannot be audited against it",
				table, reported, inTarget)
		}
		if inBackup != inTarget {
			t.Errorf("%s: the source held %d row(s) and the target holds %d; an unchanged source "+
				"neither loses nor invents a record", table, inBackup, inTarget)
		}
	}
}

// countField matches one `name=<count>` pair inside a table's count line:
// "runs: source=4 target=4" in the preview, "runs: source=4 converted=4" in
// the conversion.
var countField = regexp.MustCompile(`\b(source|target|converted)=(\d+)`)

// parseCountLine reads one table's count out of a command's own report.
//
// Reading the number back out of the output, rather than asserting a
// constant, is what makes the comparison a comparison: the two commands are
// checked against each other and against the databases, and a fixture that
// grows a row does not need three expectations updated in step.
func parseCountLine(t *testing.T, output, table, field string) int64 {
	t.Helper()
	for _, line := range strings.Split(output, "\n") {
		name, rest, ok := strings.Cut(strings.TrimSpace(line), ": ")
		if !ok || name != table {
			continue
		}
		for _, match := range countField.FindAllStringSubmatch(rest, -1) {
			if match[1] != field {
				continue
			}
			n, err := strconv.ParseInt(match[2], 10, 64)
			if err != nil {
				t.Fatalf("parse %s %s=%q: %v", table, field, match[2], err)
			}
			return n
		}
	}
	t.Fatalf("no %s=<count> reported for %s:\n%s", field, table, output)
	return 0
}

// TestConvertedJournalIsAnOrdinaryOwnedJournal pins the structural half of
// the same join: preflight validates against the real target schema
// constants, and the conversion builds the target with them -- but the
// Account identity tables are neither. They are carried over from the
// version-7 writer, and `CREATE TABLE IF NOT EXISTS` would not correct a
// shape that had since changed.
//
// So "the conversion produces an ordinary owned journal" is a claim about
// the whole file, and the only honest way to check it is against a journal
// the ordinary create path produced. If the identity feature ever changes
// those tables without giving the conversion a way to bring them forward,
// this is where an operator's converted journal stops being the same
// database as everybody else's.
func TestConvertedJournalIsAnOrdinaryOwnedJournal(t *testing.T) {
	r := rehearseCutover(t)
	convertedDDL := harness.SchemaDDL(t, harness.OpenJournalDBAsIs(t, r.w.JournalPath()))

	fresh := harness.NewWorkdir(t)
	fresh.WriteConfig(t, harness.Config{})
	fresh.RunStdin(t, []byte(sentinelPassword), "", cutoverNow, bootstrapArgs()...)
	freshDDL := harness.SchemaDDL(t, harness.OpenJournalDBAsIs(t, fresh.JournalPath()))

	if convertedDDL != freshDDL {
		t.Errorf("a converted journal is not structurally a fresh owned journal:\n%s",
			harness.SchemaDDLDiff("a fresh journal", freshDDL, "the converted journal", convertedDDL))
	}
}

// TestConvertedJournalServesEveryScopedCommand closes the workflow an
// operator actually cares about: after the conversion, the journal they
// converted is the journal every ordinary command uses, under the Account
// they bootstrapped.
//
// Each command below is exercised for its own reason. `accounts list`
// proves the identity read path sees the carried-over Account. `grade` and
// `calibrate-fill` are the two historical-analysis commands, and they read
// the converted rows through the millisecond time fields the conversion
// wrote -- a command that still believed a run id was a timestamp would
// produce output here, just wrong output. `run --live` is both write paths
// at once: it imports the plugin's dump onto the converted Offer ledger and
// journals a new run beside the imported ones.
//
// The import is the part worth doing on a CONVERTED journal specifically
// rather than a fresh one. Its dump names an Offer the conversion itself
// produced, so the upsert has to find a row whose `imported_at_ms` was
// written by the converter out of a legacy seconds column -- which is
// exactly where a half-ported reader or a rename the import path never
// learned about would surface, and would surface as a duplicate row rather
// than an error.
func TestConvertedJournalServesEveryScopedCommand(t *testing.T) {
	r := rehearseCutover(t)
	w := r.w
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())
	w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))

	list := w.RunRaw(t, "", cutoverNow, "accounts", "list")
	if list.ExitCode != 0 || !strings.Contains(list.Stdout, r.userID) {
		t.Fatalf("accounts list does not see the converted Account\nexit=%d\nstdout:\n%s\nstderr:\n%s",
			list.ExitCode, list.Stdout, list.Stderr)
	}

	for _, args := range [][]string{
		{"grade", "--user", r.userID, "--json"},
		{"calibrate-fill", "--user", r.userID},
	} {
		res := w.RunRaw(t, "", cutoverNow, args...)
		if res.ExitCode != 0 {
			t.Errorf("flip %v on a converted journal exit=%d\nstdout:\n%s\nstderr:\n%s",
				args, res.ExitCode, res.Stdout, res.Stderr)
		}
	}

	// The plugin reports the converted journal's still-open Blood rune buy
	// as filled. It is the same uuid the conversion wrote.
	w.WriteTrades(t, harness.PluginJSON([]harness.TradeOffers{{
		ItemID: 565, Name: "Blood rune",
		Offers: []map[string]any{harness.PluginOffer(
			"offer-blood-open", true, 310, 4000, "BOUGHT", i64p(1787260000000),
			harness.PluginOfferOpts{TQIT: i64p(4000)},
		)},
	}}))

	// The historical record has four runs; a new one is the fifth, and its
	// identity is allocated rather than derived from the clock.
	before := queryInt64(t, harness.OpenJournalDBAsIs(t, w.JournalPath()), `SELECT count(*) FROM runs`)
	run := w.RunRaw(t, fw.BaseURL(), cutoverNow, "run", "--live", "--user", r.userID)
	if run.ExitCode != 0 {
		t.Fatalf("flip run --live on a converted journal exit=%d\nstdout:\n%s\nstderr:\n%s",
			run.ExitCode, run.Stdout, run.Stderr)
	}
	after := harness.OpenJournalDBAsIs(t, w.JournalPath())
	if got := queryInt64(t, after, `SELECT count(*) FROM runs`); got != before+1 {
		t.Errorf("runs = %d after one run, want %d", got, before+1)
	}

	// The import advanced the converted row in place. A second row for the
	// same uuid would mean the import could not see what the conversion
	// wrote -- two Offers where the operator has one.
	if got := queryInt64(t, after, `SELECT count(*) FROM ge_offers`); got != 2 {
		t.Errorf("ge_offers holds %d rows, want the converted 2: the import did not "+
			"recognize the Offer the conversion produced", got)
	}
	assertRow(t, after, `SELECT state, qty_filled, imported_at_ms, completed_at_ms
		FROM ge_offers WHERE uuid = 'offer-blood-open'`,
		"BOUGHT", int64(4000), int64(cutoverNow)*1000, int64(1787260000000))

	// And it touched only what the plugin reported: the Offer absent from
	// the dump still carries the millisecond the converter derived from its
	// legacy seconds column.
	assertRow(t, after, `SELECT state, imported_at_ms FROM ge_offers WHERE uuid = 'offer-nature-buy'`,
		"BOUGHT", int64(1750002000000))
	if got := queryInt64(t, after,
		`SELECT count(*) FROM runs WHERE source = 'cli' AND created_at_ms = ?`,
		int64(cutoverNow)*1000); got != 1 {
		t.Errorf("the new run did not record its own request time: %d matching row(s)", got)
	}
	if got := queryInt64(t, after, `SELECT count(*) FROM runs WHERE user_id <> ?`, r.userID); got != 0 {
		t.Errorf("%d run(s) belong to somebody other than the converting operator", got)
	}
}

// TestConvertedJournalStillDeniesUnprotectedWebAccess pins the boundary the
// cutover must not quietly reopen. A converted journal is exactly the
// database `flip web` used to serve without asking who was calling, and the
// conversion is what makes the ownership visible -- which is the argument
// for keeping it denied, not against it.
//
// `flip web` no longer refuses to start outright (issue #28 replaced that
// blanket refusal with a route registry that denies every personal route
// by policy -- see internal/tradelog/web/policy.go); what this test pins
// instead is that starting it for real, with the operator's own converted
// journal sitting right there, still never exposes it: every personal
// route the old server used to serve for this exact Account answers 401,
// and the journal file itself is byte-identical afterwards, proving those
// requests never even opened it (see NewServer's doc comment on why a
// healthy T1 deployment never touches journal.db at all).
func TestConvertedJournalStillDeniesUnprotectedWebAccess(t *testing.T) {
	r := rehearseCutover(t)
	before := snapshotDirectory(t, r.w.Path("data"))

	proc := r.w.StartWeb(t, nil)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/offers"},
		{http.MethodGet, "/api/flips"},
		{http.MethodGet, "/api/last-buy/1"},
	} {
		req, err := http.NewRequest(tc.method, proc.BaseURL+tc.path, nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		resp, err := proc.Client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s against the converted journal = %d, want 401", tc.method, tc.path, resp.StatusCode)
		}
	}

	if after := snapshotDirectory(t, r.w.Path("data")); after != before {
		t.Error("requesting `flip web`'s denied personal routes changed the converted journal")
	}
}

// TestHarnessOwnedSchemaReplicaMatchesTheBinary guards the one piece of
// this suite that is a copy of the product rather than an observation of
// it.
//
// e2e/harness keeps a hand-maintained replica of the owned schema, because
// this module must exercise the compiled binary and may not import
// internal/journal. OpenJournalDB already refuses a journal stamped ahead
// of the replica, but a schema change that does NOT bump the version --
// a new column, a widened CHECK, a dropped index -- is invisible to that
// guard, and every test that seeds through the replica would keep passing
// against a schema the product no longer has.
func TestHarnessOwnedSchemaReplicaMatchesTheBinary(t *testing.T) {
	product := harness.NewWorkdir(t)
	product.WriteConfig(t, harness.Config{})
	product.RunStdin(t, []byte(sentinelPassword), "", cutoverNow, bootstrapArgs()...)
	productDDL := harness.SchemaDDL(t, harness.OpenJournalDBAsIs(t, product.JournalPath()))

	replica := harness.NewWorkdir(t)
	replicaDDL := harness.SchemaDDL(t, harness.OpenJournalDB(t, replica.JournalPath()))

	if productDDL != replicaDDL {
		t.Errorf("e2e/harness's owned-schema replica has drifted from the binary's schema; "+
			"update journalSchema in e2e/harness/seed.go:\n%s",
			harness.SchemaDDLDiff("the binary", productDDL, "the replica", replicaDDL))
	}
}
