package journal

import (
	"context"
	"errors"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// One account and another each own two Characters. All four trade the same
// item and reuse the same client identifiers, so a missing Character predicate
// changes both the accepted writes and the read results.
func TestCharacterPortfoliosReuseIdentifiersWithoutSharingEvidence(t *testing.T) {
	j := newTestJournal(t)
	for _, account := range []string{"alice", "bob"} {
		u := newTestAccount(t, j, account)
		for _, character := range []string{account + "-main", account + "-alt"} {
			pf := characterPortfolio(t, u, character)
			if _, err := pf.RecordServedRecommendation(context.Background(), mkServedKeyed(1_000, "same-request", "hash"),
				[]Suggestion{mkSuggestion(554, "Fire rune")}, renderID); err != nil {
				t.Fatalf("%s/%s Recommendation: %v", account, character, err)
			}
			price := int64(100)
			if character == account+"-alt" {
				price = 900
			}
			if err := pf.Offers().seedOffers([]OfferRecord{{
				UUID: "same-offer", ItemID: 554, ItemName: "Fire rune", IsBuy: true,
				Price: price, QtyFilled: 10, QtyTotal: 10, State: "BOUGHT",
			}}, 1_000); err != nil {
				t.Fatalf("%s/%s Offer: %v", account, character, err)
			}
			if _, err := j.db.Exec(`INSERT INTO ge_offer_observations
				(user_id, character_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, state, kind, received_at_ms)
				VALUES (?, ?, 'same-event', 'same-offer', 0, 1000, 10, 'BOUGHT', 'fill_change', 1001)`,
				account, character); err != nil {
				t.Fatalf("%s/%s Observation: %v", account, character, err)
			}
			if err := pf.Offers().MarkNotified("same-offer", 2_000); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, account := range []string{"alice", "bob"} {
		u, _ := j.ForUser(auth.UserID(account))
		for _, character := range []string{account + "-main", account + "-alt"} {
			pf, err := u.CharacterPortfolio(context.Background(), character)
			if err != nil {
				t.Fatal(err)
			}
			recs, err := pf.AllRecommendations()
			if err != nil || len(recs) != 1 {
				t.Fatalf("%s/%s Recommendations = %v (%v)", account, character, recs, err)
			}
			offers, err := pf.Offers().AllOffers()
			if err != nil || len(offers) != 1 {
				t.Fatalf("%s/%s Offers = %v (%v)", account, character, offers, err)
			}
			want := int64(100)
			if character == account+"-alt" {
				want = 900
			}
			if offers[0].Price != want {
				t.Errorf("%s/%s price = %d, want %d", account, character, offers[0].Price, want)
			}
			observations, err := pf.Offers().ObservationsForOffer("same-offer")
			if err != nil || len(observations) != 1 {
				t.Errorf("%s/%s evidence = %v (%v)", account, character, observations, err)
			}
			holdings, err := pf.Offers().HoldingQuantities()
			if err != nil || holdings[554] != 10 {
				t.Errorf("%s/%s Holdings = %v (%v), want 10", account, character, holdings, err)
			}
			notified, err := pf.Offers().AlreadyNotified([]string{"same-offer"})
			if err != nil || !notified["same-offer"] {
				t.Errorf("%s/%s notified = %v (%v)", account, character, notified, err)
			}
		}
	}
	alice, _ := j.ForUser("alice")
	if _, err := alice.CharacterPortfolio(context.Background(), "bob-main"); !errors.Is(err, ErrCharacterNotFound) {
		t.Errorf("foreign Character = %v, want not found", err)
	}
}

func TestCrossCharacterForeignKeysRejectRawSQL(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "alice")
	main := characterPortfolio(t, u, "alice-main")
	characterPortfolio(t, u, "alice-alt")
	id, err := main.RecordRecommendation(mkRun(1_000), nil)
	if err != nil {
		t.Fatal(err)
	}
	alt := characterPortfolio(t, u, "alice-alt")
	altID, err := alt.RecordRecommendation(mkRun(1_000), nil)
	if err != nil {
		t.Fatal(err)
	}
	seedOfferFor(t, j, "alice", "alice-main", "parent")
	if _, err := j.db.Exec(`INSERT INTO decisions (user_id, character_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, decision_id)
		VALUES ('alice','alice-alt',1,?,554,'accept',100,110,10,8,'valid-alt-decision')`, altID); err != nil {
		t.Fatalf("Decision with the target Character's Recommendation: %v", err)
	}
	for name, query := range map[string]string{
		"suggestion":              `INSERT INTO suggestions (user_id, character_id, recommendation_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit, p_buy, p_sell, q, horizon_hours) VALUES ('alice','alice-alt',?,554,'Fire rune',100,110,10,8,80,.9,.9,.1,4)`,
		"decision Recommendation": `INSERT INTO decisions (user_id, character_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, decision_id) VALUES ('alice','alice-alt',1,?,554,'accept',100,110,10,8,'decision')`,
		"decision Offer":          `INSERT INTO decisions (user_id, character_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id) VALUES ('alice','alice-alt',1,?,554,'accept',100,110,10,8,'parent','decision-offer')`,
		"observation":             `INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, state, kind, received_at_ms) VALUES ('alice','alice-alt','event','parent',0,1,0,'BUYING','posted',1)`,
		"override":                `INSERT INTO flip_overrides (user_id, character_id, uuid, override, updated_at_ms) VALUES ('alice','alice-alt','parent','not_flip',1)`,
		"notified fill":           `INSERT INTO notified_fills (user_id, character_id, uuid, notified_at_ms) VALUES ('alice','alice-alt','parent',1)`,
		"duplicate parent":        `INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, state, imported_at_ms, pairing, duplicate_of) VALUES ('alice','alice-alt','duplicate',554,'Fire rune',1,100,0,10,'BUYING',1,'paired','parent')`,
	} {
		var args []any
		if name == "suggestion" || name == "decision Recommendation" {
			args = []any{id}
		} else if name == "decision Offer" {
			args = []any{altID}
		}
		if _, err := j.db.Exec(query, args...); err == nil {
			t.Errorf("%s attached across Characters", name)
		}
	}
}
