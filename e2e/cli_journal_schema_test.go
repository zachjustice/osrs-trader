package e2e

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// TestHarnessJournalMatchesTheBinary checks, at the process boundary, that a
// journal the harness builds by executing internal/journal's golden schema
// behaves like one the binary creates. The binary creates one empty journal;
// the harness creates another. Their ge_offers columns, v14 first-progress
// CHECKs and write-once trigger, and user_version must agree before tests use
// the harness's journal to seed one for the binary.
func TestHarnessJournalMatchesTheBinary(t *testing.T) {
	t.Parallel()
	binaryWorkdir := harness.NewWorkdir(t)
	result := binaryWorkdir.RunRaw(t, "", 0, "accounts", "list")
	if result.ExitCode != 0 {
		t.Fatalf("flip accounts list creating journal: exit=%d stdout=%s stderr=%s", result.ExitCode, result.Stdout, result.Stderr)
	}
	binaryDB := harness.OpenJournalDBAsIs(t, binaryWorkdir.JournalPath())

	harnessWorkdir := harness.NewWorkdir(t)
	harnessDB := harness.OpenJournalDB(t, harnessWorkdir.JournalPath())
	defer harnessDB.Close()

	if got, want := geOfferColumns(t, harnessDB), geOfferColumns(t, binaryDB); !reflect.DeepEqual(got, want) {
		t.Fatalf("harness ge_offers columns = %v, want binary's %v", got, want)
	}
	if got, want := userVersion(t, harnessDB), userVersion(t, binaryDB); got != want {
		t.Fatalf("harness user_version = %d, want binary's %d", got, want)
	}

	for _, db := range []*sql.DB{binaryDB, harnessDB} {
		seedSchemaCheckUser(t, db)
	}
	for _, tc := range []struct {
		name   string
		origin string
		state  any
		qty    any
		accept bool
	}{
		{name: "posted without first progress", origin: "posted", accept: true},
		{name: "adopted without first progress", origin: "adopted", accept: false},
		{name: "posted with first progress", origin: "posted", state: "BUYING", qty: 0, accept: false},
		{name: "adopted with half first progress", origin: "adopted", state: "BUYING", accept: false},
		{name: "adopted with first progress", origin: "adopted", state: "BUYING", qty: 0, accept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binaryAccepted := insertV14CheckedOffer(t, binaryDB, tc.origin, tc.state, tc.qty)
			harnessAccepted := insertV14CheckedOffer(t, harnessDB, tc.origin, tc.state, tc.qty)
			if binaryAccepted != harnessAccepted {
				t.Fatalf("binary accepted=%t, harness accepted=%t", binaryAccepted, harnessAccepted)
			}
			if binaryAccepted != tc.accept {
				t.Fatalf("accepted=%t, want %t", binaryAccepted, tc.accept)
			}
		})
	}
	for _, schema := range []struct {
		name string
		db   *sql.DB
	}{{"binary", binaryDB}, {"harness", harnessDB}} {
		t.Run(schema.name+" first progress write-once", func(t *testing.T) {
			assertV14FirstProgressSetOnce(t, schema.db)
		})
	}
}

func assertV14FirstProgressSetOnce(t *testing.T, db *sql.DB) {
	t.Helper()
	offerID := "adopted-" + t.Name()
	if !insertV14CheckedOffer(t, db, "adopted", "BUYING", 2) {
		t.Fatal("insert adopted Offer with establishing progress")
	}
	for _, tc := range []struct {
		name   string
		query  string
		value  any
		accept bool
	}{
		{name: "change state", query: `UPDATE ge_offers SET first_state = ? WHERE user_id = 'schema-check' AND uuid = ?`, value: "BOUGHT"},
		{name: "change fill", query: `UPDATE ge_offers SET first_qty_filled = ? WHERE user_id = 'schema-check' AND uuid = ?`, value: 3},
		{name: "reassert state", query: `UPDATE ge_offers SET first_state = ? WHERE user_id = 'schema-check' AND uuid = ?`, value: "BUYING", accept: true},
		{name: "reassert fill", query: `UPDATE ge_offers SET first_qty_filled = ? WHERE user_id = 'schema-check' AND uuid = ?`, value: 2, accept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := db.Exec(tc.query, tc.value, offerID)
			if tc.accept && err != nil {
				t.Fatalf("unchanged first progress rejected: %v", err)
			}
			if !tc.accept && (err == nil || !strings.Contains(err.Error(), "first_progress is set once")) {
				t.Fatalf("changed first progress error = %v, want write-once trigger refusal", err)
			}
			if tc.accept {
				rows, err := result.RowsAffected()
				if err != nil || rows != 1 {
					t.Fatalf("unchanged first progress updated %d rows, error = %v; want one", rows, err)
				}
			}
		})
	}
}

func geOfferColumns(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_table_info('ge_offers') ORDER BY cid`)
	if err != nil {
		t.Fatalf("read ge_offers columns: %v", err)
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			t.Fatalf("scan ge_offers column: %v", err)
		}
		columns = append(columns, column)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ge_offers columns: %v", err)
	}
	return columns
}

func userVersion(t *testing.T, db *sql.DB) int {
	t.Helper()
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	return version
}

func seedSchemaCheckUser(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO users
		(user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		VALUES ('schema-check', 'schema-check@example.com', 'schema-check@example.com', 'Schema check', 'active', 'user', 0, 0, 0)`); err != nil {
		t.Fatalf("seed schema-check user: %v", err)
	}
	harness.SeedCharacterRows(t, db, "schema-check")
}

func insertV14CheckedOffer(t *testing.T, db *sql.DB, origin string, firstState, firstQty any) bool {
	t.Helper()
	_, err := db.Exec(`INSERT INTO ge_offers
		(user_id, character_id, uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, state, imported_at_ms,
		 origin, first_state, first_qty_filled)
		VALUES ('schema-check', ?, ?, 561, 'Nature rune', 1, 100, 0, 100, 'BUYING', 0, ?, ?, ?)`,
		harness.CharacterOf("schema-check"), origin+"-"+t.Name(), origin, firstState, firstQty)
	return err == nil
}
