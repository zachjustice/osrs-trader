package journal

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"testing"
)

func obsRecord(eventID, uuid string, seq, observedAt, filled int64, state, kind string) ObservationRecord {
	return ObservationRecord{EventID: eventID, OfferUUID: uuid, OfferSeq: seq,
		ObservedAtMs: observedAt, QtyFilled: filled, State: state, Kind: kind}
}

func (f *mergeFixture) batch(t *testing.T, w ParentWriter, parents []ParentRecord, observations ...ObservationRecord) []ObservationOutcome {
	t.Helper()
	res, err := portfolioOf(t, f.u).Offers().MergeObservationBatch(context.Background(), w, parents, observations, 2_000)
	if err != nil {
		t.Fatalf("MergeObservationBatch: %v", err)
	}
	if len(res.ParentReasons) != len(parents) {
		t.Fatalf("ParentReasons = %v for %d Parents", res.ParentReasons, len(parents))
	}
	return res.Outcomes
}

// storedObservationRow is one ledger row as the tests inspect it directly.
type storedObservationRow struct {
	EventID, Device, Reason string
	Seq, Filled             int64
	HasSubmitted            bool
}

func (f *mergeFixture) observationRows(t *testing.T, owner string) map[string]storedObservationRow {
	t.Helper()
	rows, err := f.j.db.Query(`SELECT event_id, COALESCE(device_id, ''), COALESCE(unresolved_reason, ''),
		offer_seq, COALESCE(qty_filled, -1), submitted_parent IS NOT NULL
		FROM ge_offer_observations WHERE user_id = ?`, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]storedObservationRow{}
	for rows.Next() {
		var r storedObservationRow
		if err := rows.Scan(&r.EventID, &r.Device, &r.Reason, &r.Seq, &r.Filled, &r.HasSubmitted); err != nil {
			t.Fatal(err)
		}
		out[r.EventID] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func dispositions(outcomes []ObservationOutcome) []ObservationDisposition {
	out := make([]ObservationDisposition, len(outcomes))
	for i, o := range outcomes {
		out[i] = o.Disposition
	}
	return out
}

// TestObservationBatchMixedOutcomesInInputOrder sends trusted, unresolved and
// rejected events together: outcomes come back parallel to the input, only
// retainable evidence is stored, and trusted progress advances the Offer.
func TestObservationBatchMixedOutcomesInInputOrder(t *testing.T) {
	f := newMergeFixture(t)
	f.merge(t, f.a, parent("final", "CANCELLED_BUY", 30))
	clash := parent("clash", "BUYING", 0)
	f.merge(t, f.a, clash)
	wrongPrice := parent("clash", "BUYING", 10)
	wrongPrice.Price = 1

	out := f.batch(t, f.b,
		[]ParentRecord{parent("new", "BUYING", 0), wrongPrice},
		obsRecord("trusted", "new", 0, 100, 0, "BUYING", "posted"),
		obsRecord("unknown-offer", "nowhere", 0, 100, 0, "BUYING", "posted"),
		obsRecord("identity", "clash", 0, 100, 10, "BUYING", "fill_change"),
		obsRecord("progress", "final", 0, 100, 100, "BOUGHT", "terminal"),
		obsRecord("over-total", "new", 1, 110, 101, "BUYING", "fill_change"),
		obsRecord("wrong-side", "new", 2, 120, 5, "SELLING", "fill_change"),
		obsRecord("advance", "new", 3, 130, 40, "BUYING", "fill_change"),
		obsRecord("seq-reuse", "new", 3, 140, 45, "BUYING", "fill_change"),
	)
	want := []ObservationDisposition{
		ObservationTrusted, ObservationRejected, ObservationUnresolved, ObservationUnresolved,
		ObservationRejected, ObservationRejected, ObservationTrusted, ObservationRejected,
	}
	if got := dispositions(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("dispositions = %v, want %v (outcomes %+v)", got, want, out)
	}
	if out[2].Reason != UnresolvedIdentityMismatch || out[3].Reason != UnresolvedInconsistentProgress {
		t.Fatalf("unresolved reasons = %q, %q", out[2].Reason, out[3].Reason)
	}
	for _, i := range []int{1, 4, 5, 7} {
		if out[i].Reason == "" {
			t.Errorf("rejection %d has no reason", i)
		}
	}

	again, err := portfolioOf(t, f.u).Offers().MergeObservationBatch(context.Background(), f.b,
		[]ParentRecord{parent("new", "BUYING", 0), wrongPrice}, nil, 2_000)
	if err != nil || !reflect.DeepEqual(again.ParentReasons, []string{"", UnresolvedIdentityMismatch}) {
		t.Fatalf("ParentReasons = %v (%v), want the contradicting Parent named", again.ParentReasons, err)
	}

	rows := f.observationRows(t, "alice")
	if len(rows) != 4 {
		t.Fatalf("stored rows = %+v, want only trusted, identity, progress, advance", rows)
	}
	if r := rows["identity"]; r.Reason != UnresolvedIdentityMismatch || !r.HasSubmitted || r.Device != "device-b" {
		t.Errorf("identity row = %+v, want unresolved with the submitted Parent", r)
	}
	if r := rows["progress"]; r.Reason != UnresolvedInconsistentProgress || r.HasSubmitted {
		t.Errorf("progress row = %+v, want unresolved without a submitted Parent (none in the envelope)", r)
	}
	if r := rows["advance"]; r.Reason != "" || r.Filled != 40 {
		t.Errorf("advance row = %+v", r)
	}
	if o, dev := f.row(t, "new"); o.QtyFilled != 40 || dev != "device-b" {
		t.Errorf("trusted progress did not advance the Offer: %+v dev=%s", o, dev)
	}
	if o, _ := f.row(t, "clash"); o.QtyFilled != 0 || o.Price != 145 {
		t.Errorf("unresolved evidence changed its Offer: %+v", o)
	}
	if o, _ := f.row(t, "final"); o.State != "CANCELLED_BUY" || o.QtyFilled != 30 {
		t.Errorf("contradicting terminal changed its Offer: %+v", o)
	}
	counted, err := portfolioOf(t, f.u).Offers().AllObservationsByOffer()
	if err != nil {
		t.Fatal(err)
	}
	if len(counted["clash"]) != 0 || len(counted["final"]) != 0 || len(counted["new"]) != 2 {
		t.Errorf("derived reads include unresolved evidence: %+v", counted)
	}
}

// TestObservationBatchRetryAfterLostResponse submits one batch twice: the
// retry is acknowledged from the stored rows with identical outcomes, and the
// ledger holds one row per event.
func TestObservationBatchRetryAfterLostResponse(t *testing.T) {
	f := newMergeFixture(t)
	f.merge(t, f.a, parent("done", "BOUGHT", 100))
	parents := []ParentRecord{parent("o1", "BUYING", 0)}
	observations := []ObservationRecord{
		obsRecord("e0", "o1", 0, 100, 0, "BUYING", "posted"),
		obsRecord("e1", "o1", 1, 200, 50, "BUYING", "fill_change"),
		obsRecord("conflict", "done", 0, 300, 100, "CANCELLED_BUY", "terminal"),
		obsRecord("orphan", "nowhere", 0, 300, 1, "BUYING", "fill_change"),
	}
	first := f.batch(t, f.a, parents, observations...)
	second := f.batch(t, f.a, parents, observations...)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("retry outcomes differ:\n first=%+v\nsecond=%+v", first, second)
	}
	if got := dispositions(first); !reflect.DeepEqual(got, []ObservationDisposition{
		ObservationTrusted, ObservationTrusted, ObservationUnresolved, ObservationRejected}) {
		t.Fatalf("dispositions = %v", got)
	}
	if rows := f.observationRows(t, "alice"); len(rows) != 3 {
		t.Fatalf("rows after retry = %+v, want exactly one per retained event", rows)
	}
}

// TestObservationBatchRefusesChangedEvidenceUnderUsedIdentifiers: a used
// event_id with changed content or device, or a used device sequence under a
// new event_id, is rejected and the stored row is untouched.
func TestObservationBatchRefusesChangedEvidenceUnderUsedIdentifiers(t *testing.T) {
	f := newMergeFixture(t)
	original := obsRecord("e1", "o1", 0, 100, 10, "BUYING", "fill_change")
	f.batch(t, f.a, []ParentRecord{parent("o1", "BUYING", 0)}, original)

	changed := map[string]ObservationRecord{}
	for name, mutate := range map[string]func(*ObservationRecord){
		"filled":    func(o *ObservationRecord) { o.QtyFilled = 20 },
		"timestamp": func(o *ObservationRecord) { o.ObservedAtMs = 101 },
		"seq":       func(o *ObservationRecord) { o.OfferSeq = 1 },
		"kind":      func(o *ObservationRecord) { o.Kind = "snapshot" },
		"spent":     func(o *ObservationRecord) { o.Spent = i64(1450) },
	} {
		o := original
		mutate(&o)
		changed[name] = o
	}
	for name, o := range changed {
		if out := f.batch(t, f.a, nil, o); out[0].Disposition != ObservationRejected {
			t.Errorf("%s changed under used event_id = %+v, want rejected", name, out[0])
		}
	}
	if out := f.batch(t, f.b, nil, original); out[0].Disposition != ObservationRejected {
		t.Errorf("same event from another device = %+v, want rejected", out[0])
	}
	if out := f.batch(t, f.a, nil, obsRecord("e2", "o1", 0, 100, 10, "BUYING", "fill_change")); out[0].Disposition != ObservationRejected {
		t.Errorf("reused device sequence = %+v, want rejected", out[0])
	}

	rows := f.observationRows(t, "alice")
	if len(rows) != 1 || rows["e1"] != (storedObservationRow{EventID: "e1", Device: "device-a", Seq: 0, Filled: 10}) {
		t.Fatalf("ledger after conflicts = %+v, want only the original e1", rows)
	}
	if o, _ := f.row(t, "o1"); o.QtyFilled != 10 {
		t.Fatalf("Offer after conflicts = %+v", o)
	}
}

// TestObservationBatchContinuationFromAnotherDevice: B continues A's Offer
// with its own sequence from 0; both devices' rows coexist and B becomes the
// latest writer.
func TestObservationBatchContinuationFromAnotherDevice(t *testing.T) {
	f := newMergeFixture(t)
	f.batch(t, f.a, []ParentRecord{parent("o1", "BUYING", 20)},
		obsRecord("a0", "o1", 0, 100, 0, "BUYING", "posted"),
		obsRecord("a1", "o1", 1, 200, 20, "BUYING", "fill_change"))
	out := f.batch(t, f.b, []ParentRecord{parent("o1", "BUYING", 60)},
		obsRecord("b0", "o1", 0, 300, 60, "BUYING", "snapshot"),
		obsRecord("b1", "o1", 1, 400, 100, "BOUGHT", "terminal"))
	if got := dispositions(out); !reflect.DeepEqual(got, []ObservationDisposition{ObservationTrusted, ObservationTrusted}) {
		t.Fatalf("continuation dispositions = %v (%+v)", got, out)
	}
	rows := f.observationRows(t, "alice")
	if len(rows) != 4 || rows["a0"].Device != "device-a" || rows["b0"].Device != "device-b" || rows["b0"].Seq != 0 {
		t.Fatalf("continuation rows = %+v", rows)
	}
	if o, dev := f.row(t, "o1"); o.State != "BOUGHT" || o.QtyFilled != 100 || dev != "device-b" {
		t.Fatalf("continued Offer = %+v dev=%s", o, dev)
	}
}

// TestObservationBatchCumulativeObservationsAreNotAdditive: repeated
// observations of 50 filled, across retries and devices, leave 50.
func TestObservationBatchCumulativeObservationsAreNotAdditive(t *testing.T) {
	f := newMergeFixture(t)
	p := parent("o1", "BUYING", 0)
	f.batch(t, f.a, []ParentRecord{p},
		obsRecord("a0", "o1", 0, 100, 50, "BUYING", "fill_change"),
		obsRecord("a1", "o1", 1, 200, 50, "BUYING", "snapshot"))
	f.batch(t, f.a, []ParentRecord{p}, obsRecord("a0", "o1", 0, 100, 50, "BUYING", "fill_change"))
	f.batch(t, f.b, []ParentRecord{parent("o1", "BUYING", 50)},
		obsRecord("b0", "o1", 0, 300, 50, "BUYING", "snapshot"))
	if o, _ := f.row(t, "o1"); o.QtyFilled != 50 {
		t.Fatalf("qty_filled = %d, want 50 (cumulative, not additive)", o.QtyFilled)
	}
	f.batch(t, f.b, nil, obsRecord("b1", "o1", 1, 400, 50, "CANCELLED_BUY", "terminal"))
	all, err := portfolioOf(t, f.u).Offers().AllOffers()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].QtyFilled != 50 || all[0].State != "CANCELLED_BUY" {
		t.Fatalf("Portfolio = %+v, want one CANCELLED_BUY Offer of 50", all)
	}
}

// TestObservationBatchTwoDevicesEitherOrder delivers A's and B's batches for
// one Offer in both orders and expects the same merged Offer.
func TestObservationBatchTwoDevicesEitherOrder(t *testing.T) {
	deliveries := func(f *mergeFixture) []func() {
		return []func(){
			func() {
				f.batch(t, f.a, []ParentRecord{parent("o1", "BUYING", 30)},
					obsRecord("a0", "o1", 0, 100, 0, "BUYING", "posted"),
					obsRecord("a1", "o1", 1, 200, 30, "BUYING", "fill_change"))
			},
			func() {
				done := parent("o1", "BOUGHT", 100)
				done.Spent = i64(14_500)
				done.Slot = i64(2)
				f.batch(t, f.b, []ParentRecord{done},
					obsRecord("b0", "o1", 0, 300, 70, "BUYING", "snapshot"),
					obsRecord("b1", "o1", 1, 400, 100, "BOUGHT", "terminal"))
			},
		}
	}
	var want []any
	for _, order := range [][]int{{0, 1}, {1, 0}} {
		f := newMergeFixture(t)
		steps := deliveries(f)
		for _, i := range order {
			steps[i]()
		}
		o, _ := f.row(t, "o1")
		rows := f.observationRows(t, "alice")
		got := []any{o.OfferRecord, len(rows), rows["a1"].Reason, rows["b1"].Reason}
		if want == nil {
			want = got
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("order %v = %+v, want %+v", order, got, want)
		}
	}
	if o := want[0].(OfferRecord); o.State != "BOUGHT" || o.QtyFilled != 100 || *o.Spent != 14_500 || *o.Slot != 2 {
		t.Fatalf("converged Offer = %+v", o)
	}
}

// TestObservationBatchIsolatesAccounts: Bob uses Alice's UUIDs, event IDs and
// sequences; neither collides with nor reveals the other.
func TestObservationBatchIsolatesAccounts(t *testing.T) {
	f := newMergeFixture(t)
	bob := newTestAccount(t, f.j, "bob")
	markVerifiedActive(t, f.j, "bob")
	bobSession := authenticatedSession(t, f.j, "bob", "bob-device")
	bobWriter := ParentWriter{SessionID: bobSession.Session.ID, DeviceID: "bob-device"}

	f.batch(t, f.a, []ParentRecord{parent("shared", "BUYING", 10)},
		obsRecord("e0", "shared", 0, 100, 10, "BUYING", "fill_change"))
	bobParent := parent("shared", "SELLING", 0)
	bobParent.IsBuy = false
	out, err := portfolioOf(t, bob).Offers().MergeObservationBatch(context.Background(), bobWriter, []ParentRecord{bobParent},
		[]ObservationRecord{obsRecord("e0", "shared", 0, 100, 0, "SELLING", "posted")}, 2_000)
	if err != nil || out.Outcomes[0].Disposition != ObservationTrusted {
		t.Fatalf("Bob's equal identifiers = %+v err=%v, want trusted", out, err)
	}
	// Bob cannot name Alice's Offer without a Parent of his own.
	out, err = portfolioOf(t, bob).Offers().MergeObservationBatch(context.Background(), bobWriter, nil,
		[]ObservationRecord{obsRecord("e1", "only-alice", 0, 100, 0, "BUYING", "posted")}, 2_000)
	f.batch(t, f.a, []ParentRecord{parent("only-alice", "BUYING", 0)})
	if err != nil || out.Outcomes[0].Disposition != ObservationRejected {
		t.Fatalf("Bob naming an Offer he lacks = %+v err=%v", out, err)
	}
	if alice := f.observationRows(t, "alice"); len(alice) != 1 || alice["e0"].Filled != 10 {
		t.Fatalf("Alice's ledger = %+v", alice)
	}
	if o, _ := f.row(t, "shared"); !o.IsBuy || o.QtyFilled != 10 {
		t.Fatalf("Alice's Offer = %+v", o)
	}
	// Alice's session cannot write through Bob's repository.
	if _, err := portfolioOf(t, bob).Offers().MergeObservationBatch(context.Background(), f.a, nil, nil, 2_000); !errors.Is(err, ErrParentWriterRevoked) {
		t.Fatalf("cross-Account writer err = %v", err)
	}
}

// TestObservationBatchRechecksWriterInsideTransaction: a revoked or expired
// writer gets the error and no acknowledgement, and evidence it delivered
// earlier is retained.
func TestObservationBatchRechecksWriterInsideTransaction(t *testing.T) {
	f := newMergeFixture(t)
	f.batch(t, f.a, []ParentRecord{parent("o1", "BUYING", 0)}, obsRecord("before", "o1", 0, 100, 5, "BUYING", "fill_change"))
	if _, err := f.j.db.Exec(`UPDATE plugin_devices SET revoked_at_ms = 5 WHERE device_id = 'device-a'`); err != nil {
		t.Fatal(err)
	}
	out, err := portfolioOf(t, f.u).Offers().MergeObservationBatch(context.Background(), f.a, []ParentRecord{parent("o2", "BUYING", 0)},
		[]ObservationRecord{obsRecord("after", "o1", 1, 200, 9, "BUYING", "fill_change")}, 2_000)
	if !errors.Is(err, ErrParentWriterRevoked) || out.Outcomes != nil {
		t.Fatalf("revoked writer = %+v, %v; want ErrParentWriterRevoked and no outcomes", out, err)
	}
	rows := f.observationRows(t, "alice")
	if len(rows) != 1 || rows["before"].Filled != 5 {
		t.Fatalf("ledger after revocation = %+v, want the earlier evidence only", rows)
	}
	if _, err := portfolioOf(t, f.u).Offers().MergeObservationBatch(context.Background(), f.b, nil, nil, 50_000); !errors.Is(err, ErrParentWriterRevoked) {
		t.Fatalf("expired session err = %v", err)
	}
}

// TestObservationBatchFailureAtEveryStageLeavesNothing forces a failure after
// each Parent merge, pairing, observation write and progress write; the call
// returns no outcomes and a fresh connection to the file sees no partial
// state -- in particular the earlier adopted Offer the batch's Parent pairs
// with is exactly as it was.
func TestObservationBatchFailureAtEveryStageLeavesNothing(t *testing.T) {
	for _, stage := range []string{"parent", "pairing", "observation", "progress"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "journal.db")
			j, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			u := newTestAccount(t, j, "alice")
			markVerifiedActive(t, j, "alice")
			s := authenticatedSession(t, j, "alice", "device-a")
			w := ParentWriter{SessionID: s.Session.ID, DeviceID: "device-a"}
			adopted := parent("d", "BUYING", 10)
			adopted.Origin, adopted.Slot = "adopted", i64(0)
			if _, err := portfolioOf(t, u).Offers().MergeParents(context.Background(), w, []ParentRecord{adopted}, 1_000); err != nil {
				t.Fatal(err)
			}
			posted := parent("o1", "BUYING", 0)
			posted.Slot = i64(0)

			injected := errors.New("injected failure")
			observationStageHook = func(reached string) error {
				if reached == stage {
					return injected
				}
				return nil
			}
			t.Cleanup(func() { observationStageHook = nil })
			out, err := portfolioOf(t, u).Offers().MergeObservationBatch(context.Background(), w,
				[]ParentRecord{posted},
				[]ObservationRecord{obsRecord("e0", "o1", 0, 100, 10, "BUYING", "fill_change")}, 2_000)
			if !errors.Is(err, injected) || out.Outcomes != nil {
				t.Fatalf("outcomes=%+v err=%v, want the injected failure and no outcomes", out, err)
			}
			observationStageHook = nil
			j.Close()

			reopened, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			var offers, observations, filled int
			var pairing string
			if err := reopened.db.QueryRow(`SELECT (SELECT count(*) FROM ge_offers), (SELECT count(*) FROM ge_offer_observations),
					(SELECT qty_filled FROM ge_offers WHERE uuid = 'd'), (SELECT pairing FROM ge_offers WHERE uuid = 'd')`).
				Scan(&offers, &observations, &filled, &pairing); err != nil {
				t.Fatal(err)
			}
			if offers != 1 || observations != 0 || filled != 10 || pairing != "none" {
				t.Fatalf("after failed batch: %d offers, %d observations, d filled %d pairing %s; want only the untouched adopted Offer",
					offers, observations, filled, pairing)
			}
		})
	}
}

// TestObservationBatchConcurrentRetriesStoreOnce delivers one batch from two
// physical connections at once -- an original and its retry racing -- and
// expects both acknowledged with one row per event.
func TestObservationBatchConcurrentRetriesStoreOnce(t *testing.T) {
	f := newMergeFixture(t)
	other, err := Open(f.j.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	otherAlice, err := other.ForUser("alice")
	if err != nil {
		t.Fatal(err)
	}
	repos := []*Offers{portfolioOf(t, f.u).Offers(), portfolioOf(t, otherAlice).Offers()}

	parents := []ParentRecord{parent("o1", "BUYING", 0)}
	observations := []ObservationRecord{
		obsRecord("e0", "o1", 0, 100, 0, "BUYING", "posted"),
		obsRecord("e1", "o1", 1, 200, 25, "BUYING", "fill_change"),
	}
	results := make([]ObservationMergeResult, len(repos))
	errs := make([]error, len(repos))
	var start, done sync.WaitGroup
	start.Add(1)
	for i, repo := range repos {
		done.Add(1)
		go func(i int, repo *Offers) {
			defer done.Done()
			start.Wait()
			results[i], errs[i] = repo.MergeObservationBatch(context.Background(), f.a, parents, observations, 2_000)
		}(i, repo)
	}
	start.Done()
	done.Wait()
	for i := range repos {
		if errs[i] != nil {
			t.Fatalf("connection %d: %v", i, errs[i])
		}
		if got := dispositions(results[i].Outcomes); !reflect.DeepEqual(got, []ObservationDisposition{ObservationTrusted, ObservationTrusted}) {
			t.Fatalf("connection %d dispositions = %v", i, got)
		}
	}
	if rows := f.observationRows(t, "alice"); len(rows) != 2 {
		t.Fatalf("rows = %+v, want one per event", rows)
	}
	if o, _ := f.row(t, "o1"); o.QtyFilled != 25 {
		t.Fatalf("Offer = %+v", o)
	}
}

// departedRecord is a `departed` Observation; absent leaves its cumulative
// fields out, as a device that only saw the slot empty would.
func departedRecord(eventID, uuid string, seq, observedAt int64, state string, absent bool) ObservationRecord {
	r := obsRecord(eventID, uuid, seq, observedAt, 0, state, "departed")
	r.QtyFilledAbsent = absent
	return r
}

// TestDepartedObservationSetsDepartureAndNothingElse pins that a departure,
// with or without cumulative fields, flips only the departed fact: progress,
// outcome, slot and timestamps are untouched, the Offer's latest writer does
// not move, and the row is retained with its fields exactly as sent.
func TestDepartedObservationSetsDepartureAndNothingElse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		absent bool
		filled int64
	}{{"without cumulative fields", true, 0}, {"with cumulative fields", false, 99}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMergeFixture(t)
			open := parent("o1", "BUYING", 40)
			open.Slot = i64(2)
			open.Spent = i64(5800)
			f.merge(t, f.a, open)

			rec := departedRecord("gone", "o1", 0, 500, "BUYING", tc.absent)
			rec.QtyFilled = tc.filled
			if tc.filled > 0 {
				rec.Spent = i64(14000)
			}
			out := f.batch(t, f.b, nil, rec)
			if out[0].Disposition != ObservationTrusted {
				t.Fatalf("outcome = %+v, want trusted", out[0])
			}

			o, dev := f.row(t, "o1")
			if !o.Departed {
				t.Fatalf("Offer not departed: %+v", o)
			}
			if o.QtyFilled != 40 || *o.Spent != 5800 || o.State != "BUYING" || *o.Slot != 2 || o.CompletedAtMs != nil || dev != "device-a" {
				t.Errorf("departure changed progress, outcome or writer: %+v dev=%s", o, dev)
			}
			row := f.observationRows(t, "alice")["gone"]
			wantFilled := tc.filled
			if tc.absent {
				wantFilled = -1
			}
			if row.Reason != "" || row.Filled != wantFilled || row.Device != "device-b" {
				t.Errorf("stored row = %+v, want trusted, qty_filled %d, device-b", row, wantFilled)
			}
			if counted, err := portfolioOf(t, f.u).Offers().AllObservationsByOffer(); err != nil || len(counted["o1"]) != 0 {
				t.Errorf("a departure is not counted progress evidence: %+v (%v)", counted, err)
			}

			// An identical retry is acknowledged from the stored row.
			again := f.batch(t, f.b, nil, rec)
			if again[0].Disposition != ObservationTrusted {
				t.Errorf("retry = %+v", again[0])
			}
			// The same event with the cumulative field presence flipped is a
			// different content under a used event_id.
			changed := rec
			changed.QtyFilledAbsent = !tc.absent
			if r := f.batch(t, f.b, nil, changed); r[0].Disposition != ObservationRejected {
				t.Errorf("changed presence = %+v, want rejected", r[0])
			}
		})
	}
}

// TestTerminalAfterDepartureStillFinalizes is the crash-and-return rule: an
// Offer another device saw depart still accepts terminal evidence, and no
// later evidence of any kind returns it to its slot.
func TestTerminalAfterDepartureStillFinalizes(t *testing.T) {
	f := newMergeFixture(t)
	open := parent("o1", "BUYING", 0)
	open.Slot = i64(1)
	f.merge(t, f.a, open)
	f.batch(t, f.b, nil, departedRecord("gone", "o1", 0, 500, "BUYING", true))

	done := parent("o1", "BOUGHT", 100)
	done.Slot = i64(1)
	done.Spent = i64(14500)
	done.CompletedAtMs = i64(450)
	out := f.batch(t, f.a, []ParentRecord{done},
		obsRecord("fill", "o1", 0, 400, 100, "BUYING", "fill_change"),
		obsRecord("term", "o1", 1, 450, 100, "BOUGHT", "terminal"))
	if got := dispositions(out); !reflect.DeepEqual(got, []ObservationDisposition{ObservationTrusted, ObservationTrusted}) {
		t.Fatalf("dispositions = %v (%+v)", got, out)
	}
	o, _ := f.row(t, "o1")
	if !o.Departed || o.State != "BOUGHT" || o.QtyFilled != 100 || *o.Spent != 14500 || *o.CompletedAtMs != 450 {
		t.Fatalf("Offer = %+v, want departed, BOUGHT, fully filled", o)
	}

	// A stale open Parent, a fresh snapshot, a repeated departure and a Parent
	// replay all leave it departed.
	f.merge(t, f.b, parent("o1", "BUYING", 0))
	f.batch(t, f.a, nil, obsRecord("snap", "o1", 2, 460, 100, "BOUGHT", "snapshot"),
		departedRecord("gone-again", "o1", 1, 600, "BOUGHT", false))
	if o, _ := f.row(t, "o1"); !o.Departed {
		t.Fatalf("later evidence returned a departed Offer to its slot: %+v", o)
	}
}

// TestObservationBatchChecksPhaseSpecificProgress pins the Plugin's
// legitimate evidence for an Offer first seen complete -- a synthetic open
// posted Parent and Observation already fully filled, then the terminal
// one -- against terminal evidence that claims a BOUGHT or SOLD outcome short
// of the Offer's total, which is rejected and never finalizes the Offer.
func TestObservationBatchChecksPhaseSpecificProgress(t *testing.T) {
	f := newMergeFixture(t)
	posted := parent("instant", "BUYING", 100)
	posted.PostedAtMs = i64(400)
	done := parent("instant", "BOUGHT", 100)
	done.PostedAtMs, done.CompletedAtMs = i64(400), i64(400)
	out := f.batch(t, f.a, []ParentRecord{posted, done},
		obsRecord("posted", "instant", 0, 400, 100, "BUYING", "posted"),
		obsRecord("terminal", "instant", 1, 400, 100, "BOUGHT", "terminal"))
	if got := dispositions(out); !reflect.DeepEqual(got, []ObservationDisposition{ObservationTrusted, ObservationTrusted}) {
		t.Fatalf("posted-then-terminal dispositions = %v (%+v)", got, out)
	}
	if o, _ := f.row(t, "instant"); o.State != "BOUGHT" || o.QtyFilled != 100 || *o.PostedAtMs != 400 || *o.CompletedAtMs != 400 {
		t.Fatalf("Offer = %+v, want BOUGHT and fully filled with both stamps", o)
	}

	f.merge(t, f.a, parent("open", "BUYING", 30))
	out = f.batch(t, f.a, nil,
		obsRecord("short", "open", 0, 500, 40, "BOUGHT", "terminal"),
		obsRecord("short-snapshot", "open", 1, 510, 40, "BOUGHT", "snapshot"),
		obsRecord("cancelled", "open", 2, 520, 40, "CANCELLED_BUY", "terminal"))
	want := []ObservationDisposition{ObservationRejected, ObservationRejected, ObservationTrusted}
	if got := dispositions(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("dispositions = %v, want %v (%+v)", got, want, out)
	}
	if o, _ := f.row(t, "open"); o.State != "CANCELLED_BUY" || o.QtyFilled != 40 {
		t.Fatalf("Offer = %+v, want the partial cancellation, not a short BOUGHT", o)
	}
}

// TestDepartedObservationTaintedByIdentityMismatch pins that a departure whose
// envelope Parent contradicts the stored Offer is retained unresolved and
// does not depart it.
func TestDepartedObservationTaintedByIdentityMismatch(t *testing.T) {
	f := newMergeFixture(t)
	f.merge(t, f.a, parent("o1", "BUYING", 0))
	wrong := parent("o1", "BUYING", 0)
	wrong.Price = 1
	out := f.batch(t, f.b, []ParentRecord{wrong}, departedRecord("gone", "o1", 0, 500, "BUYING", true))
	if out[0].Disposition != ObservationUnresolved || out[0].Reason != UnresolvedIdentityMismatch {
		t.Fatalf("outcome = %+v", out[0])
	}
	if o, _ := f.row(t, "o1"); o.Departed {
		t.Fatalf("an unresolved departure departed the Offer: %+v", o)
	}
}

// TestSlotOccupantsListsUndepartedUnpairedOffers pins the read: eight slots,
// terminal-but-uncollected Offers occupy, departed, slotless and duplicate
// Offers do not, and two occupants of one slot are both listed.
func TestSlotOccupantsListsUndepartedUnpairedOffers(t *testing.T) {
	f := newMergeFixture(t)
	at := func(uuid, state string, filled, slot int64) ParentRecord {
		p := parent(uuid, state, filled)
		p.Slot = i64(slot)
		return p
	}
	f.merge(t, f.a,
		at("open", "BUYING", 10, 0),
		at("uncollected", "BOUGHT", 100, 3),
		at("left", "BOUGHT", 100, 3),
		at("first", "BUYING", 0, 5),
		parent("slotless", "BUYING", 0),
	)
	f.batch(t, f.a, nil, departedRecord("gone", "left", 0, 500, "BOUGHT", true))
	f.merge(t, f.b, at("second", "SELLING", 0, 5))
	if _, err := f.j.db.Exec(`UPDATE ge_offers SET pairing = 'paired', duplicate_of = 'first' WHERE uuid = 'second'`); err != nil {
		t.Fatal(err)
	}
	f.merge(t, f.b, at("third", "BUYING", 0, 5))

	got, err := portfolioOf(t, f.u).Offers().SlotOccupants()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 8 {
		t.Fatalf("got %d slots, want 8", len(got))
	}
	uuids := func(os []Offer) []string {
		out := []string{}
		for _, o := range os {
			out = append(out, o.UUID)
		}
		return out
	}
	want := [][]string{{"open"}, {}, {}, {"uncollected"}, {}, {"first", "third"}, {}, {}}
	for i := range want {
		g := uuids(got[i])
		sort.Strings(g)
		if !reflect.DeepEqual(g, want[i]) {
			t.Errorf("slot %d = %v, want %v", i, g, want[i])
		}
	}
	for _, o := range got[3] {
		if o.Origin != "posted" || o.State != "BOUGHT" || o.Departed {
			t.Errorf("occupant = %+v", o)
		}
	}
}
