package panel_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/experiment/panel"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// seedIsolationAccount inserts one `users` row through a test-owned
// connection to the journal file, so this test can furnish the two
// Portfolios it needs without depending on internal/journal's write paths.
func seedIsolationAccount(t *testing.T, journalPath string, userID auth.UserID, email string) {
	t.Helper()
	db, err := sql.Open("sqlite", journalPath+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open journal file: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, ?, 'active', 'user', 1, 1, 1)`, string(userID), email, email, email,
	); err != nil {
		t.Fatalf("seed account %s: %v", userID, err)
	}
	if _, err := db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, display_name, membership, linked_at_ms)
		VALUES (?, ?, 1, 'Fixture', 'unknown', 1)`, string(userID)+"-main", string(userID)); err != nil {
		t.Fatal(err)
	}
}

func mustTestPortfolio(t *testing.T, u *journal.UserJournal) *journal.Portfolio {
	t.Helper()
	pf, err := u.SelectCharacter(context.Background(), "--character", "")
	if err != nil {
		t.Fatal(err)
	}
	return pf
}

func testPortfolioOwner(owner auth.UserID) journal.PortfolioOwner {
	return journal.PortfolioOwner{UserID: owner, CharacterID: string(owner) + "-main"}
}

// TestLoadTicksIsolatesOverlappingAccounts proves that LoadTicks for one
// Account never reads another Account's suggestions, even when both
// journaled a recommendation for the exact same item at the exact same
// tick. The legacy run_id field is a global AUTOINCREMENT and cannot collide across
// Accounts, so the coincidence worth exercising on purpose is the one that
// genuinely can: two Accounts scoring the same item at the same instant.
func TestLoadTicksIsolatesOverlappingAccounts(t *testing.T) {
	const ourAccount = auth.UserID("11111111-1111-4111-8111-111111111111")
	const otherAccount = auth.UserID("99999999-9999-4999-8999-999999999999")

	journalPath := filepath.Join(t.TempDir(), "journal.db")
	j, err := journal.Open(journalPath)
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	defer j.Close()

	seedIsolationAccount(t, journalPath, ourAccount, "ours@example.com")
	seedIsolationAccount(t, journalPath, otherAccount, "theirs@example.com")

	u, err := j.ForUser(ourAccount)
	if err != nil {
		t.Fatalf("ForUser(ours): %v", err)
	}
	u2, err := j.ForUser(otherAccount)
	if err != nil {
		t.Fatalf("ForUser(theirs): %v", err)
	}

	if _, err := mustTestPortfolio(t, u).RecordRecommendation(journal.RecommendationRecord{
		CreatedAtMs: 1_000_000, Source: journal.SourceCLI, GitSHA: "ours", Semantics: 6,
	}, []journal.Suggestion{
		{ItemID: 42, Name: "ours", BuyPrice: 100, SellPrice: 110, Qty: 10, HorizonHours: 4},
	}); err != nil {
		t.Fatalf("record our Recommendation: %v", err)
	}
	// The other Account scores the SAME item at the SAME instant, plus an
	// item we never touched -- a leak would either merge item 42's
	// candidate or let item 43 leak into our tick's item set.
	if _, err := mustTestPortfolio(t, u2).RecordRecommendation(journal.RecommendationRecord{
		CreatedAtMs: 1_000_000, Source: journal.SourceCLI, GitSHA: "theirs", Semantics: 6,
	}, []journal.Suggestion{
		{ItemID: 42, Name: "theirs", BuyPrice: 999, SellPrice: 999, Qty: 999, HorizonHours: 4},
		{ItemID: 43, Name: "theirs-only", BuyPrice: 1, SellPrice: 2, Qty: 1, HorizonHours: 4},
	}); err != nil {
		t.Fatalf("record their Recommendation: %v", err)
	}

	cfg := pathsConfig(journalPath, "")
	ticks, err := panel.LoadTicks(cfg, testPortfolioOwner(ourAccount), 6, 1, 8, 0)
	if err != nil {
		t.Fatalf("LoadTicks: %v", err)
	}
	if len(ticks) != 1 {
		t.Fatalf("ticks = %d, want 1 (one tick at second 1000, ours alone)", len(ticks))
	}
	if len(ticks[0].ItemIDs) != 1 || ticks[0].ItemIDs[0] != 42 {
		t.Fatalf("tick item ids = %v, want [42] -- not the other Account's item 43, and not a merged candidate set", ticks[0].ItemIDs)
	}
}

// TestLoadTicksSkipsServedRecommendations: a poll served on request is not
// a scoring moment, so even a minSemantics below its semantics does not turn
// it into a tick.
func TestLoadTicksSkipsServedRecommendations(t *testing.T) {
	const owner = auth.UserID("11111111-1111-4111-8111-111111111111")
	journalPath := filepath.Join(t.TempDir(), "journal.db")
	j, err := journal.Open(journalPath)
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	defer j.Close()
	seedIsolationAccount(t, journalPath, owner, "owner@example.com")
	u, err := j.ForUser(owner)
	if err != nil {
		t.Fatal(err)
	}
	scoreMs := int64(900_000)
	for _, rec := range []journal.RecommendationRecord{
		{CreatedAtMs: 1_000_000, ScoreGeneratedAtMs: &scoreMs, Source: journal.SourceRecommendation, GitSHA: "sha", Semantics: 14},
		{CreatedAtMs: 2_000_000, ScoreGeneratedAtMs: &scoreMs, Source: journal.SourceRecommendation, GitSHA: "sha",
			Semantics: journal.SemanticsServedRecommendation},
	} {
		if _, err := mustTestPortfolio(t, u).RecordRecommendation(rec, []journal.Suggestion{
			{ItemID: 42, Name: "item", BuyPrice: 100, SellPrice: 110, Qty: 10, HorizonHours: 4},
		}); err != nil {
			t.Fatal(err)
		}
	}
	ticks, err := panel.LoadTicks(pathsConfig(journalPath, ""), testPortfolioOwner(owner), 6, 1, 8, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(ticks) != 1 || ticks[0].RunTS != 1000 {
		t.Fatalf("ticks = %+v, want only the scheduler tick at second 1000", ticks)
	}
}

// pathsConfig is a resolved default configuration pointing at the test's own
// journal and market cache. Opening the journal takes the whole operator
// configuration, so a test cannot
// hand over a bare struct with only its paths set.
func pathsConfig(journalPath, dbPath string) *config.Config {
	cfg := config.Default()
	cfg.JournalPath, cfg.DBPath = journalPath, dbPath
	return &cfg
}
