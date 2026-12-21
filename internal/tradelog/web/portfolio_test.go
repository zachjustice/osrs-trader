package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
)

// secondOwnerID is the other Account on the shared journal these tests use.
const secondOwnerID = auth.UserID("88888888-8888-4888-8888-888888888888")

// twoServers builds two servers over ONE journal.db with both Accounts
// seeded -- the shape the shared service actually runs in, and the only way
// to observe that a derived read cannot reach across the boundary. Two pools
// over one file is deliberate: a single pool would prove the scoping
// predicates and nothing about the connections.
func twoServers(t *testing.T) (*Server, *Server) {
	t.Helper()
	dir := t.TempDir()
	journalPath := dir + "/journal.db"
	seedCharacter(t, journalPath, secondOwnerID)
	build := func() *Server {
		return mustNewServer(t, Config{
			JournalPath: journalPath,
			Cfg:         (*config.Config)(nil),
		})
	}
	return build(), build()
}

// getOwnedJSON drives a personal read -- the owned Offer ledger or the
// derived history -- whose owner is the CALLER's Principal.
func getOwnedJSON[T any](t *testing.T, s *Server, path string, owner auth.UserID) T {
	t.Helper()
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, path, nil, owner))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET %s as %s = %d, body=%s", path, owner, rr.Code, rr.Body.String())
	}
	return decode[T](t, rr.Body.Bytes())
}

// flipSummary is the part of GET /api/flips' SummaryResult these tests read.
type flipSummary struct {
	Items []struct {
		ItemID int `json:"item_id"`
		Lots   []struct {
			BuyUUID  string `json:"buy_uuid"`
			SellUUID string `json:"sell_uuid"`
			Profit   int64  `json:"profit"`
		} `json:"lots"`
	} `json:"items"`
	Totals struct {
		Profit   int64 `json:"profit"`
		BuyCost  int64 `json:"buy_cost"`
		Qty      int64 `json:"qty"`
		LotCount int   `json:"lot_count"`
	} `json:"totals"`
}

// TestTwoPortfoliosNeverCombine is the derived-read half of the ownership
// boundary. FIFO matching is pure -- it flips whatever ledger it is handed
// -- so the entire guarantee that one operator's buy can never be matched
// against another's sell lives in WHICH rows reach it.
//
// The fixture makes that guarantee falsifiable rather than incidental: both
// Accounts hold the same offer uuids, for the same item id, at different
// prices. If a single query ever dropped its owner predicate, the matcher
// would receive four fills instead of two, pair them by FIFO across the
// boundary, and every number below would move.
//
// Each Account also holds one BUY that never sold -- inventory. That is the
// number a combined ledger moves most quietly: one operator's unsold stock
// can be consumed by another's sell, so the position simply disappears from
// both the holdings view and the cashflow that funded it.
func TestTwoPortfoliosNeverCombine(t *testing.T) {
	alice, bob := twoServers(t)

	// Same uuids, same item: alice buys at 100 and sells at 300; bob buys
	// at 1000 and sells at 1100. A combined ledger would pair alice's cheap
	// buy with bob's expensive sell.
	//
	// held-1 is the inventory leg: item 2, bought and never sold, at a
	// price that differs per Account.
	seedOffers(t, alice,
		offerRecord("buy-1", true, 100, 10, "BOUGHT", i64(1_000_000), 1, "Fire rune"),
		offerRecord("sell-1", false, 300, 10, "SOLD", i64(2_000_000), 1, "Fire rune"),
		offerRecord("held-1", true, 50, 4, "BOUGHT", i64(3_000_000), 2, "Nature rune"),
	)
	seedOffersFor(t, bob, secondOwnerID,
		offerRecord("buy-1", true, 1_000, 10, "BOUGHT", i64(1_000_000), 1, "Fire rune"),
		offerRecord("sell-1", false, 1_100, 10, "SOLD", i64(2_000_000), 1, "Fire rune"),
		offerRecord("held-1", true, 500, 4, "BOUGHT", i64(3_000_000), 2, "Nature rune"),
	)

	// Realized flips and cashflow: one lot each, priced from its own rows.
	// alice: (300*10 - floor(300*0.02)*10) - 100*10 = 2940 - 1000 = 1940.
	// bob:   (1100*10 - floor(1100*0.02)*10) - 1000*10 = 10780 - 10000 = 780.
	//
	// Every read below is scoped to the CALLER, so all of them run against
	// the SAME server: if a handler ever picked an owner of its own, both
	// callers would see one Account's numbers.
	for _, tc := range []struct {
		name       string
		owner      auth.UserID
		wantProfit int64
		wantCost   int64
	}{
		{"alice", testOwnerID, 1_940, 1_000},
		{"bob", secondOwnerID, 780, 10_000},
	} {
		got := getOwnedJSON[flipSummary](t, alice, charPath(tc.owner, "/flips"), tc.owner)
		if len(got.Items) != 1 || len(got.Items[0].Lots) != 1 {
			t.Fatalf("%s: flips = %+v, want exactly one item with one lot", tc.name, got)
		}
		if got.Totals.LotCount != 1 || got.Totals.Qty != 10 {
			t.Errorf("%s: totals = %+v, want 1 lot of 10 units", tc.name, got.Totals)
		}
		if got.Totals.Profit != tc.wantProfit || got.Totals.BuyCost != tc.wantCost {
			t.Errorf("%s: profit=%d buy_cost=%d, want %d/%d -- these are the numbers a combined ledger would move",
				tc.name, got.Totals.Profit, got.Totals.BuyCost, tc.wantProfit, tc.wantCost)
		}
	}

	// Offer histories: each Account's ledger holds its own three rows at its
	// own prices, even though the uuids are identical.
	for _, tc := range []struct {
		name      string
		owner     auth.UserID
		wantPrice map[string]int64
	}{
		{"alice", testOwnerID, map[string]int64{"buy-1": 100, "sell-1": 300, "held-1": 50}},
		{"bob", secondOwnerID, map[string]int64{"buy-1": 1_000, "sell-1": 1_100, "held-1": 500}},
	} {
		rows := getOwnedJSON[struct {
			Offers []struct {
				UUID  string `json:"uuid"`
				Price int64  `json:"price"`
			} `json:"offers"`
		}](t, alice, charPath(tc.owner, "/offers"), tc.owner).Offers
		if len(rows) != 3 {
			t.Fatalf("%s: offer history has %d rows, want 3: %+v", tc.name, len(rows), rows)
		}
		for _, row := range rows {
			if want := tc.wantPrice[row.UUID]; row.Price != want {
				t.Errorf("%s: offer %s price=%d, want %d", tc.name, row.UUID, row.Price, want)
			}
		}
	}

	// Last-buy price: the plugin's repricing hint is per Portfolio too, and
	// likewise chosen by the caller, not the server.
	for _, tc := range []struct {
		name  string
		owner auth.UserID
		want  float64
	}{
		{"alice", testOwnerID, 100},
		{"bob", secondOwnerID, 1_000},
	} {
		got := getOwnedJSON[map[string]any](t, alice, charPath(tc.owner, "/last-buy/1"), tc.owner)
		if got["last_buy_price"] != tc.want {
			t.Errorf("%s: last_buy_price = %v, want its own %v", tc.name, got["last_buy_price"], tc.want)
		}
	}

	// Inventory and the cashflow that funded it. held-1 never sold, so it is
	// an unmatched buy: gold spent, position still open. alice spent 50*4 =
	// 200 on hers, bob 500*4 = 2000 on his.
	//
	// This is the assertion a combined ledger fails most quietly. Pooled,
	// the two sells could consume the other Account's unsold buy, and a
	// held position would simply stop existing -- no error anywhere, just
	// one operator's stock absorbed into another's realized profit.
	for _, tc := range []struct {
		name          string
		owner         auth.UserID
		wantSpend     int64
		wantFlipDaily int64
	}{
		{"alice", testOwnerID, 200, 1_940},
		{"bob", secondOwnerID, 2_000, 780},
	} {
		ts := getOwnedJSON[struct {
			Days []struct {
				FlipProfit    int64 `json:"flip_profit"`
				NonFlipIncome int64 `json:"non_flip_income"`
				NonFlipSpend  int64 `json:"non_flip_spend"`
			} `json:"days"`
		}](t, alice, charPath(tc.owner, "/timeseries?tz=America/New_York"), tc.owner)

		var spend, income, flipProfit int64
		for _, day := range ts.Days {
			spend += day.NonFlipSpend
			income += day.NonFlipIncome
			flipProfit += day.FlipProfit
		}
		if spend != tc.wantSpend {
			t.Errorf("%s: unmatched buy spend = %d, want its own %d -- held inventory belongs to one Portfolio",
				tc.name, spend, tc.wantSpend)
		}
		if income != 0 {
			t.Errorf("%s: non-flip income = %d, want 0: every sell in this fixture matched its own buy", tc.name, income)
		}
		if flipProfit != tc.wantFlipDaily {
			t.Errorf("%s: daily flip profit = %d, want %d", tc.name, flipProfit, tc.wantFlipDaily)
		}
	}
}

// TestOverridesCannotReachAnotherPortfolio pins the write half. An override
// is one operator's judgment about one of THEIR trades ("that wasn't a
// flip"), so it must neither be visible in, nor settable against, another
// Account's ledger -- even when both hold the uuid being judged.
func TestOverridesCannotReachAnotherPortfolio(t *testing.T) {
	alice, bob := twoServers(t)
	seedOffers(t, alice,
		offerRecord("buy-1", true, 100, 10, "BOUGHT", i64(1_000_000), 1, "Fire rune"),
		offerRecord("sell-1", false, 300, 10, "SOLD", i64(2_000_000), 1, "Fire rune"),
	)
	seedOffersFor(t, bob, secondOwnerID,
		offerRecord("buy-1", true, 100, 10, "BOUGHT", i64(1_000_000), 1, "Fire rune"),
		offerRecord("sell-1", false, 300, 10, "SOLD", i64(2_000_000), 1, "Fire rune"),
	)

	rr := ownedCSRFRequest(t, alice, http.MethodPut, charPath(testOwnerID, "/overrides/buy-1"),
		[]byte(`{"override":"not_flip"}`), testOwnerID)
	if rr.Code != http.StatusOK {
		t.Fatalf("alice PUT override = %d, body=%s", rr.Code, rr.Body.String())
	}

	// Alice's lot is gone; bob's is untouched.
	if got := getOwnedJSON[flipSummary](t, alice, charPath(testOwnerID, "/flips"), testOwnerID); got.Totals.LotCount != 0 {
		t.Errorf("alice still has %d lots after excluding her buy: %+v", got.Totals.LotCount, got.Totals)
	}
	if got := getOwnedJSON[flipSummary](t, alice, charPath(secondOwnerID, "/flips"), secondOwnerID); got.Totals.LotCount != 1 || got.Totals.Profit != 1_940 {
		t.Errorf("bob's flip changed when alice set HER override: %+v", got.Totals)
	}

	// Bob's own ledger reports no override on that uuid.
	rows := getOwnedJSON[struct {
		Offers []struct {
			UUID     string  `json:"uuid"`
			Override *string `json:"override"`
		} `json:"offers"`
	}](t, bob, charPath(secondOwnerID, "/offers"), secondOwnerID).Offers
	for _, row := range rows {
		if row.Override != nil {
			t.Errorf("bob's offer %s carries override %q from alice", row.UUID, *row.Override)
		}
	}
}

// TestOverridingAnOfferThisAccountDoesNotHoldIs404 is the same rule seen
// from the other side: the uuid exists in journal.db, but not in this
// operator's Portfolio, and the handler must answer as it would for a uuid
// nobody has ever held -- not silently write a row whose parent belongs to
// someone else.
func TestOverridingAnOfferThisAccountDoesNotHoldIs404(t *testing.T) {
	alice, bob := twoServers(t)
	seedOffers(t, alice,
		offerRecord("alice-only", true, 100, 10, "BOUGHT", i64(1_000_000), 1, "Fire rune"),
	)

	rr := ownedCSRFRequest(t, bob, http.MethodPut, charPath(secondOwnerID, "/overrides/alice-only"),
		[]byte(`{"override":"not_flip"}`), secondOwnerID)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("bob PUT override on alice's uuid = %d, want 404\nbody: %s", rr.Code, rr.Body.String())
	}
	// The refusal says nothing beyond "not found" -- in particular it does
	// not echo the uuid back, so a caller probing another operator's ledger
	// gets a response byte-identical to one for a uuid nobody has ever held.
	if strings.Contains(rr.Body.String(), "alice-only") {
		t.Errorf("404 body echoes the probed uuid: %s", rr.Body.String())
	}

	raw, err := alice.rawJournal()
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	scoped, err := raw.ForUser(testOwnerID)
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	aliceOverrides, err := mustTestPortfolio(t, scoped).Overrides().AllOverrides()
	if err != nil {
		t.Fatalf("AllOverrides: %v", err)
	}
	if len(aliceOverrides) != 0 {
		t.Errorf("bob's refused request still wrote against alice's offer: %+v", aliceOverrides)
	}
}

// Each Account has two Characters using identical Offer UUIDs, item IDs and
// quantities. FIFO must read only one Character's offers before matching.
func TestTwoServersKeepFourCharacterPortfoliosSeparate(t *testing.T) {
	first, second := twoServers(t)
	for _, owner := range []auth.UserID{testOwnerID, secondOwnerID} {
		seedCharacter(t, first.journalPath, owner)
		alt := seedAlternateCharacter(t, first.journalPath, owner)
		for i, character := range []string{characterOf(owner), alt} {
			buy, sell := int64(100), int64(300)
			if i == 1 {
				buy, sell = 1000, 1100
			}
			seedOffersForCharacter(t, first, owner, character,
				offerRecord("buy", true, buy, 10, "BOUGHT", i64(1_000_000), 1, "Fire rune"),
				offerRecord("sell", false, sell, 10, "SOLD", i64(2_000_000), 1, "Fire rune"),
			)
		}
	}
	for _, server := range []*Server{first, second} {
		for _, owner := range []auth.UserID{testOwnerID, secondOwnerID} {
			for i, character := range []string{characterOf(owner), alternateCharacterOf(owner)} {
				path := "/api/characters/" + character
				got := getOwnedJSON[flipSummary](t, server, path+"/flips", owner)
				want := int64(1940)
				if i == 1 {
					want = 780
				}
				if got.Totals.LotCount != 1 || got.Totals.Profit != want || got.Totals.Qty != 10 {
					t.Errorf("%s/%s flips = %+v, want one lot and profit %d", owner, character, got.Totals, want)
				}
				price := getOwnedJSON[map[string]any](t, server, path+"/last-buy/1", owner)
				wantBuy := float64(100)
				if i == 1 {
					wantBuy = 1000
				}
				if price["last_buy_price"] != wantBuy {
					t.Errorf("%s/%s last buy = %v, want %v", owner, character, price, wantBuy)
				}
			}
		}
	}
	seedOffersForCharacter(t, first, testOwnerID, characterOf(testOwnerID),
		offerRecord("main-only", true, 50, 1, "BOUGHT", i64(3_000_000), 1, "Fire rune"))
	request := func(uuid string) *httptest.ResponseRecorder {
		return ownedCSRFRequest(t, first, http.MethodPut,
			"/api/characters/"+alternateCharacterOf(testOwnerID)+"/overrides/"+uuid,
			[]byte(`{"override":"not_flip"}`), testOwnerID)
	}
	foreign, absent := request("main-only"), request("missing")
	if foreign.Code != http.StatusNotFound || foreign.Body.String() != absent.Body.String() {
		t.Errorf("same Account's other Character = %d %s, absent = %d %s", foreign.Code, foreign.Body.String(), absent.Code, absent.Body.String())
	}
}
