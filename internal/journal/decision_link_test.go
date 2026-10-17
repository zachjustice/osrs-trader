package journal

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

// recordAccepted saves a Recommendation suggesting itemID and records an
// accepted Decision about it from deviceID (empty: no Linked device).
func recordAccepted(t *testing.T, u *UserJournal, itemID int64, decisionID, deviceID, action string) {
	t.Helper()
	runID := mustRecordRecommendation(t, u, mkRun(1_000), mkSuggestion(itemID, "Item"))
	d := decisionFor(runID, itemID, decisionID, action)
	if deviceID != "" {
		d.DeviceID = &deviceID
	}
	if recorded, err := portfolioOf(t, u).RecordDecision(context.Background(), d); err != nil || !recorded {
		t.Fatalf("RecordDecision %s = %v, %v", decisionID, recorded, err)
	}
}

// decisionByID reads one stored Decision.
func decisionByID(t *testing.T, u *UserJournal, decisionID string) Decision {
	t.Helper()
	all, err := portfolioOf(t, u).AllDecisions()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range all {
		if d.DecisionID != nil && *d.DecisionID == decisionID {
			return d
		}
	}
	t.Fatalf("decision %s not found in %+v", decisionID, all)
	return Decision{}
}

// linkedOfferUUID is the Offer UUID of the Account's only linked Decision, or
// "" when none is linked.
func linkedOfferUUID(t *testing.T, u *UserJournal) string {
	t.Helper()
	all, err := portfolioOf(t, u).AllDecisions()
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, d := range all {
		if d.OfferUUID != nil {
			if got != "" {
				t.Fatalf("more than one linked Decision: %+v", all)
			}
			got = *d.OfferUUID
		}
	}
	return got
}

func wantLink(t *testing.T, u *UserJournal, decisionID, offerUUID, deviceID string) {
	t.Helper()
	d := decisionByID(t, u, decisionID)
	if offerUUID == "" && d.OfferUUID != nil {
		t.Errorf("decision %s linked to %q, want no link", decisionID, *d.OfferUUID)
	}
	if offerUUID != "" && (d.OfferUUID == nil || *d.OfferUUID != offerUUID) {
		t.Errorf("decision %s offer_uuid = %v, want %q", decisionID, d.OfferUUID, offerUUID)
	}
	if deviceID != "" && (d.DeviceID == nil || *d.DeviceID != deviceID) {
		t.Errorf("decision %s device_id = %v, want %q", decisionID, d.DeviceID, deviceID)
	}
}

// TestUploadLinksAcceptedDecisionKeepingTheDecidingDevice: device A decides,
// device B uploads the matching Offer (becoming its latest writer); the
// Decision gains the Offer UUID in that upload and still names device A.
func TestUploadLinksAcceptedDecisionKeepingTheDecidingDevice(t *testing.T) {
	for name, upload := range map[string]func(*testing.T, *mergeFixture, ParentRecord){
		"MergeParents": func(t *testing.T, f *mergeFixture, p ParentRecord) { f.merge(t, f.b, p) },
		"MergeObservationBatch": func(t *testing.T, f *mergeFixture, p ParentRecord) {
			f.batch(t, f.b, []ParentRecord{p}, obsRecord("e0", p.UUID, 0, 100, 0, "BUYING", "posted"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMergeFixture(t)
			recordAccepted(t, f.u, 561, "click-1", "device-a", "accept")
			upload(t, f, parent("o1", "BUYING", 0))

			wantLink(t, f.u, "click-1", "o1", "device-a")
			if _, dev := f.row(t, "o1"); dev != "device-b" {
				t.Errorf("Offer latest writer = %q, want device-b", dev)
			}
			// Later evidence from A takes the Offer back; the Decision does not move.
			f.merge(t, f.a, parent("o1", "BUYING", 30))
			wantLink(t, f.u, "click-1", "o1", "device-a")
			if _, dev := f.row(t, "o1"); dev != "device-a" {
				t.Errorf("Offer latest writer = %q, want device-a", dev)
			}
		})
	}
}

// TestUploadNeverLinksWithoutAMatch covers each way evidence can fail to
// justify a link: nothing is written to the Decision.
func TestUploadNeverLinksWithoutAMatch(t *testing.T) {
	t.Run("skipped decision", func(t *testing.T) {
		f := newMergeFixture(t)
		recordAccepted(t, f.u, 561, "skip-1", "device-a", "skip")
		f.merge(t, f.b, parent("o1", "BUYING", 0))
		wantLink(t, f.u, "skip-1", "", "device-a")
	})
	t.Run("unmatched item", func(t *testing.T) {
		f := newMergeFixture(t)
		recordAccepted(t, f.u, 554, "click-1", "device-a", "accept")
		f.merge(t, f.b, parent("o1", "BUYING", 0)) // item 561
		wantLink(t, f.u, "click-1", "", "device-a")
	})
	t.Run("sell offer", func(t *testing.T) {
		f := newMergeFixture(t)
		recordAccepted(t, f.u, 561, "click-1", "device-a", "accept")
		sell := parent("o1", "SELLING", 0)
		sell.IsBuy = false
		f.merge(t, f.b, sell)
		wantLink(t, f.u, "click-1", "", "device-a")
	})
	t.Run("contradicting parent", func(t *testing.T) {
		f := newMergeFixture(t)
		f.merge(t, f.a, parent("o1", "BUYING", 0))
		mismatch := parent("o1", "BUYING", 0)
		mismatch.ItemID = 554
		recordAccepted(t, f.u, 554, "click-1", "device-a", "accept")
		if res := f.merge(t, f.b, mismatch); res.Unresolved != 1 {
			t.Fatalf("result = %+v, want the Parent unresolved", res)
		}
		wantLink(t, f.u, "click-1", "", "device-a")
	})
	t.Run("ambiguous duplicate", func(t *testing.T) {
		f := newMergeFixture(t)
		f.merge(t, f.b, slotted("d1", "adopted", "BUYING", 10, 6), slotted("d2", "adopted", "BUYING", 20, 6))
		recordAccepted(t, f.u, 561, "click-1", "device-a", "accept")
		f.batch(t, f.a, []ParentRecord{slotted("p", "posted", "BUYING", 5, 6)},
			obsRecord("a-0", "p", 0, 100, 0, "BUYING", "posted"))
		if p, _ := f.pairingOf(t, "p"); p != "ambiguous" {
			t.Fatalf("p = %s, want ambiguous", p)
		}
		wantLink(t, f.u, "click-1", "", "device-a")
	})
	t.Run("imported history", func(t *testing.T) {
		f := newMergeFixture(t)
		recordAccepted(t, f.u, 561, "click-1", "device-a", "accept")
		if _, err := portfolioOf(t, f.u).Offers().MergeImported(context.Background(), []OfferRecord{parent("o1", "BUYING", 0).OfferRecord}, 2_000); err != nil {
			t.Fatal(err)
		}
		wantLink(t, f.u, "click-1", "", "device-a")
	})
}

// TestUploadLinkStaysWithinTheAccount: another Account's Offer, sharing both
// item and UUID with this Account's, neither links this Account's Decision nor
// is linked by it; each Account links only its own.
func TestUploadLinkStaysWithinTheAccount(t *testing.T) {
	f := newMergeFixture(t)
	bob := newTestAccount(t, f.j, "bob")
	markVerifiedActive(t, f.j, "bob")
	bobSession := authenticatedSession(t, f.j, "bob", "bob-device")
	bobWriter := ParentWriter{SessionID: bobSession.Session.ID, DeviceID: "bob-device"}

	recordAccepted(t, f.u, 561, "alice-click", "device-a", "accept")
	if _, err := portfolioOf(t, bob).Offers().MergeParents(context.Background(), bobWriter, []ParentRecord{parent("shared", "BUYING", 0)}, 2_000); err != nil {
		t.Fatal(err)
	}
	wantLink(t, f.u, "alice-click", "", "device-a")

	recordAccepted(t, bob, 561, "bob-click", "bob-device", "accept")
	f.merge(t, f.a, parent("shared", "BUYING", 0))
	wantLink(t, f.u, "alice-click", "shared", "device-a")
	if d := decisionByID(t, bob, "bob-click"); d.OfferUUID != nil {
		t.Errorf("Bob's Decision linked by Alice's upload: %+v", d)
	}
}

// TestUploadDecisionLinkIsAtomicWithTheEvidence: a failure after the link is
// written rolls back the Offer too, and a retry then links it.
func TestUploadDecisionLinkIsAtomicWithTheEvidence(t *testing.T) {
	for name, upload := range map[string]func(*mergeFixture) error{
		"MergeParents": func(f *mergeFixture) error {
			_, err := portfolioOf(t, f.u).Offers().MergeParents(context.Background(), f.b, []ParentRecord{parent("o1", "BUYING", 0)}, 2_000)
			return err
		},
		"MergeObservationBatch": func(f *mergeFixture) error {
			_, err := portfolioOf(t, f.u).Offers().MergeObservationBatch(context.Background(), f.b, []ParentRecord{parent("o1", "BUYING", 0)},
				[]ObservationRecord{obsRecord("e0", "o1", 0, 100, 0, "BUYING", "posted")}, 2_000)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMergeFixture(t)
			recordAccepted(t, f.u, 561, "click-1", "device-a", "accept")

			injected := errors.New("injected failure")
			observationStageHook = func(stage string) error {
				if stage == "decision_link" {
					return injected
				}
				return nil
			}
			t.Cleanup(func() { observationStageHook = nil })
			if err := upload(f); !errors.Is(err, injected) {
				t.Fatalf("upload err = %v, want the injected failure", err)
			}
			observationStageHook = nil

			var offers int
			if err := f.j.db.QueryRow(`SELECT count(*) FROM ge_offers`).Scan(&offers); err != nil || offers != 0 {
				t.Fatalf("offers after failed upload = %d (%v), want none", offers, err)
			}
			wantLink(t, f.u, "click-1", "", "device-a")

			if err := upload(f); err != nil {
				t.Fatal(err)
			}
			wantLink(t, f.u, "click-1", "o1", "device-a")
		})
	}
}

// TestDecisionBackfillRacesCaptureTakeover runs, on separate connections, two
// devices uploading the same Offer (each becoming its latest writer in turn)
// alongside a direct backfill. Whatever the interleaving, the Decision is
// linked exactly once to an Offer that exists and still names the deciding
// device. Run with -race.
func TestDecisionBackfillRacesCaptureTakeover(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	u := newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	a := authenticatedSession(t, j, "alice", "device-a")
	seedDevice(t, j, "alice", "device-b")
	b := issuePluginSessionForDevice(t, j, "alice", "device-b", 1_200, 50_000)
	seedDevice(t, j, "alice", "device-c")
	c := issuePluginSessionForDevice(t, j, "alice", "device-c", 1_200, 50_000)
	writers := map[string]ParentWriter{
		"device-a": {SessionID: a.Session.ID, DeviceID: "device-a"},
		"device-b": {SessionID: b.Session.ID, DeviceID: "device-b"},
		"device-c": {SessionID: c.Session.ID, DeviceID: "device-c"},
	}
	var handles []*UserJournal
	for i := 0; i < 3; i++ {
		other, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { other.Close() })
		h, err := other.ForUser("alice")
		if err != nil {
			t.Fatal(err)
		}
		handles = append(handles, h)
	}

	for i := 0; i < 25; i++ {
		uuid := fmt.Sprintf("o%d", i)
		decisionID := fmt.Sprintf("click-%d", i)
		recordAccepted(t, u, 561, decisionID, "device-a", "accept")

		var start, done sync.WaitGroup
		start.Add(1)
		errs := make([]error, 3)
		run := func(n int, fn func() error) {
			done.Add(1)
			go func() {
				defer done.Done()
				start.Wait()
				errs[n] = fn()
			}()
		}
		run(0, func() error {
			_, err := portfolioOf(t, handles[0]).Offers().MergeParents(context.Background(), writers["device-b"], []ParentRecord{parent(uuid, "BUYING", 10)}, 2_000)
			return err
		})
		run(1, func() error {
			_, err := portfolioOf(t, handles[1]).Offers().MergeObservationBatch(context.Background(), writers["device-c"],
				[]ParentRecord{parent(uuid, "BUYING", 20)},
				[]ObservationRecord{obsRecord(fmt.Sprintf("e%d", i), uuid, 0, 100, 20, "BUYING", "fill_change")}, 2_000)
			return err
		})
		run(2, func() error {
			_, err := backfill(t, handles[2], 561, uuid)
			return err
		})
		start.Done()
		done.Wait()
		for n, err := range errs {
			// The direct backfill may run before any upload creates the Offer:
			// that is a refused link (the foreign key), not a partial one.
			if err != nil && n != 2 {
				t.Fatalf("round %d writer %d: %v", i, n, err)
			}
		}

		d := decisionByID(t, u, decisionID)
		if d.DeviceID == nil || *d.DeviceID != "device-a" {
			t.Fatalf("round %d: deciding device = %v, want device-a", i, d.DeviceID)
		}
		if d.OfferUUID == nil || *d.OfferUUID != uuid {
			t.Fatalf("round %d: offer_uuid = %v, want %s", i, d.OfferUUID, uuid)
		}
		var linked int
		var writer string
		if err := j.db.QueryRow(`SELECT (SELECT count(*) FROM decisions WHERE user_id='alice' AND offer_uuid = ?),
				COALESCE((SELECT device_id FROM ge_offers WHERE user_id='alice' AND uuid = ?), '')`, uuid, uuid).Scan(&linked, &writer); err != nil {
			t.Fatal(err)
		}
		if linked != 1 || (writer != "device-b" && writer != "device-c") {
			t.Fatalf("round %d: %d Decisions linked, Offer writer %q", i, linked, writer)
		}
	}
}
