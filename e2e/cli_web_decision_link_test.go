package e2e

// An accepted Decision gains the Offer UUID it produced when the
// matching Offer evidence arrives over the authenticated upload routes, within
// one Account, while keeping the Linked device that actually decided. Driven
// against the compiled `flip web` over HTTPS with real Plugin bearer
// credentials; internal/journal's decision_link_test.go pins the rules and the
// takeover race at the repository.

import (
	"database/sql"
	"net/http"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

type decisionLink struct {
	offerUUID, deviceID sql.NullString
}

// persistedDecisionLinks reads every stored Decision's Offer link and deciding
// device, keyed by Account then decision id.
func persistedDecisionLinks(t *testing.T, w *harness.Workdir) map[[2]string]decisionLink {
	t.Helper()
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	rows, err := db.Query(`SELECT user_id, decision_id, offer_uuid, device_id FROM decisions`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[[2]string]decisionLink{}
	for rows.Next() {
		var user, id string
		var l decisionLink
		if err := rows.Scan(&user, &id, &l.offerUUID, &l.deviceID); err != nil {
			t.Fatal(err)
		}
		out[[2]string{user, id}] = l
	}
	return out
}

// offerWriter is the Linked device that last wrote one stored Offer.
func offerWriter(t *testing.T, w *harness.Workdir, userID, uuid string) string {
	t.Helper()
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var device sql.NullString
	if err := db.QueryRow(`SELECT device_id FROM ge_offers WHERE user_id = ? AND uuid = ?`, userID, uuid).Scan(&device); err != nil {
		t.Fatalf("read Offer %s/%s: %v", userID, uuid, err)
	}
	return device.String
}

func deviceOf(t *testing.T, f *decisionsFixture, token string) string {
	t.Helper()
	status, body := meAsPluginE2E(t, f.proc, token)
	if status != http.StatusOK {
		t.Fatalf("GET /api/me = %d: %s", status, body)
	}
	return pluginDeviceIDFromMe(t, body)
}

func uploadOffer(t *testing.T, f *decisionsFixture, token string, itemID int64, uuid string, overrides ...map[string]any) {
	t.Helper()
	p := e2eParent(uuid, "BUYING", 0, map[string]any{"item_id": itemID})
	for _, o := range overrides {
		for k, v := range o {
			p[k] = v
		}
	}
	mustUploadParents(t, f.proc, token, p)
}

func wantDecisionLink(t *testing.T, f *decisionsFixture, user, id, offerUUID, deviceID string) {
	t.Helper()
	l, ok := persistedDecisionLinks(t, f.w)[[2]string{user, id}]
	if !ok {
		t.Fatalf("no Decision %s/%s", user, id)
	}
	if offerUUID == "" && l.offerUUID.Valid {
		t.Errorf("Decision %s linked to %q, want no link", id, l.offerUUID.String)
	}
	if offerUUID != "" && l.offerUUID.String != offerUUID {
		t.Errorf("Decision %s offer_uuid = %v, want %q", id, l.offerUUID, offerUUID)
	}
	if deviceID != "" && l.deviceID.String != deviceID {
		t.Errorf("Decision %s device_id = %v, want %q", id, l.deviceID, deviceID)
	}
}

func TestWebDecisionLinksToOfferUploadedByAnotherDevice(t *testing.T) {
	t.Parallel()
	f := newDecisionsFixture(t)
	item := f.recA.Items[0]
	tokenA := issuePluginBearerFrom(t, f.proc, f.a, pluginBearerRequest{email: recEmailA, scope: "offers:write decisions:write"})
	tokenB := issuePluginBearerFrom(t, f.proc, f.a, pluginBearerRequest{email: recEmailA, scope: "offers:write"})
	deviceA, deviceB := deviceOf(t, f, tokenA), deviceOf(t, f, tokenB)
	if deviceA == deviceB {
		t.Fatalf("both credentials name device %s", deviceA)
	}

	status, raw, _ := postDecisionPlugin(t, f, tokenA, decisionPayload("e2e-link", f.recA.RecommendationID, item, "accept"))
	wantRecordedE2E(t, status, raw, true)
	wantDecisionLink(t, f, recUserA, "e2e-link", "", deviceA)

	// Capture moves to device B: it uploads the Offer, then device A writes it
	// again, and the Decision keeps naming device A throughout.
	uploadOffer(t, f, tokenB, item.ItemID, "offer-link")
	if got := offerWriter(t, f.w, recUserA, "offer-link"); got != deviceB {
		t.Fatalf("Offer latest writer = %s, want device B %s", got, deviceB)
	}
	wantDecisionLink(t, f, recUserA, "e2e-link", "offer-link", deviceA)

	uploadOffer(t, f, tokenA, item.ItemID, "offer-link", map[string]any{"qty_filled": 40})
	if got := offerWriter(t, f.w, recUserA, "offer-link"); got != deviceA {
		t.Fatalf("Offer latest writer = %s, want device A %s", got, deviceA)
	}
	wantDecisionLink(t, f, recUserA, "e2e-link", "offer-link", deviceA)
}

func TestWebDecisionLinkRequiresAnAcceptedMatchWithinTheAccount(t *testing.T) {
	t.Parallel()
	f := newDecisionsFixture(t)
	accepted, skipped := f.recA.Items[0], f.recA.Items[1]
	tokenA := issuePluginBearerFrom(t, f.proc, f.a, pluginBearerRequest{email: recEmailA, scope: "offers:write decisions:write"})
	tokenB := issuePluginBearerAs(t, f.proc, pluginBearerRequest{email: recEmailB, scope: "offers:write"})
	deviceA := deviceOf(t, f, tokenA)

	// A skipped Decision and an accepted one for a different item.
	status, raw, _ := postDecisionPlugin(t, f, tokenA, decisionPayload("e2e-skip", f.recA.RecommendationID, skipped, "skip"))
	wantRecordedE2E(t, status, raw, true)
	status, raw, _ = postDecisionPlugin(t, f, tokenA, decisionPayload("e2e-accept", f.recA.RecommendationID, accepted, "accept"))
	wantRecordedE2E(t, status, raw, true)

	uploadOffer(t, f, tokenA, skipped.ItemID, "offer-skipped") // only a skip exists for it
	uploadOffer(t, f, tokenA, 4151, "offer-unmatched")         // no Decision names this item
	uploadOffer(t, f, tokenA, accepted.ItemID, "offer-sell", map[string]any{"is_buy": false, "state": "SELLING"})
	// Another Account's Offer with this item and a UUID A will later use.
	uploadOffer(t, f, tokenB, accepted.ItemID, "offer-shared")
	wantDecisionLink(t, f, recUserA, "e2e-skip", "", deviceA)
	wantDecisionLink(t, f, recUserA, "e2e-accept", "", deviceA)

	// A's own Offer under the colliding UUID links A's Decision, never B's.
	uploadOffer(t, f, tokenA, accepted.ItemID, "offer-shared")
	wantDecisionLink(t, f, recUserA, "e2e-accept", "offer-shared", deviceA)
	wantDecisionLink(t, f, recUserA, "e2e-skip", "", deviceA)
}

func TestWebDecisionLinkSkipsAmbiguousDuplicateOffers(t *testing.T) {
	t.Parallel()
	f := newDecisionsFixture(t)
	item := f.recA.Items[0]
	tokenA := issuePluginBearerFrom(t, f.proc, f.a, pluginBearerRequest{email: recEmailA, scope: "offers:write decisions:write"})
	tokenB := issuePluginBearerFrom(t, f.proc, f.a, pluginBearerRequest{email: recEmailA, scope: "offers:write"})
	deviceA := deviceOf(t, f, tokenA)

	// Two adopted Offers in one slot, then a posted Offer either could duplicate.
	slot := map[string]any{"slot": 6}
	uploadOffer(t, f, tokenB, item.ItemID, "adopted-1", slot, map[string]any{"origin": "adopted", "qty_filled": 10})
	uploadOffer(t, f, tokenB, item.ItemID, "adopted-2", slot, map[string]any{"origin": "adopted", "qty_filled": 20})
	status, raw, _ := postDecisionPlugin(t, f, tokenA, decisionPayload("e2e-ambiguous", f.recA.RecommendationID, item, "accept"))
	wantRecordedE2E(t, status, raw, true)
	uploadOffer(t, f, tokenA, item.ItemID, "posted", slot, map[string]any{"qty_filled": 5})

	db := harness.OpenJournalDB(t, f.w.JournalPath())
	defer db.Close()
	var pairing string
	if err := db.QueryRow(`SELECT pairing FROM ge_offers WHERE uuid = 'posted'`).Scan(&pairing); err != nil || pairing != "ambiguous" {
		t.Fatalf("posted Offer pairing = %q (%v), want ambiguous", pairing, err)
	}
	wantDecisionLink(t, f, recUserA, "e2e-ambiguous", "", deviceA)
}
