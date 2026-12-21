package journal

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"testing"
)

func i64(v int64) *int64 { return &v }

func parent(uuid, state string, filled int64) ParentRecord {
	return ParentRecord{
		OfferRecord: OfferRecord{
			UUID: uuid, ItemID: 561, ItemName: "Nature rune", IsBuy: true, Price: 145,
			QtyFilled: filled, QtyTotal: 100, State: state,
		},
		Origin: "posted",
	}
}

// mergeFixture is one Account with two Linked devices, each holding a live
// Plugin session.
type mergeFixture struct {
	j        *Journal
	u        *UserJournal
	a, b     ParentWriter
	sessions map[string]string
}

func newMergeFixture(t *testing.T) *mergeFixture {
	t.Helper()
	j := newTestJournal(t)
	u := newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	a := authenticatedSession(t, j, "alice", "device-a")
	seedDevice(t, j, "alice", "device-b")
	b := issuePluginSessionForDevice(t, j, "alice", "device-b", 1_200, 50_000)
	return &mergeFixture{j: j, u: u,
		a: ParentWriter{SessionID: a.Session.ID, DeviceID: "device-a"},
		b: ParentWriter{SessionID: b.Session.ID, DeviceID: "device-b"},
	}
}

func (f *mergeFixture) merge(t *testing.T, w ParentWriter, ps ...ParentRecord) ParentMergeResult {
	t.Helper()
	res, err := portfolioOf(t, f.u).Offers().MergeParents(context.Background(), w, ps, 2_000)
	if err != nil {
		t.Fatalf("MergeParents: %v", err)
	}
	return res
}

func (f *mergeFixture) row(t *testing.T, uuid string) (Offer, string) {
	t.Helper()
	var device string
	if err := f.j.db.QueryRow(`SELECT COALESCE(device_id, '') FROM ge_offers WHERE user_id='alice' AND uuid=?`, uuid).Scan(&device); err != nil {
		t.Fatalf("read device_id: %v", err)
	}
	all, err := portfolioOf(t, f.u).Offers().AllOffers()
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range all {
		if o.UUID == uuid {
			return o, device
		}
	}
	t.Fatalf("offer %s not found", uuid)
	return Offer{}, ""
}

func TestMergeParentsEstablishesThenAdvancesMonotonically(t *testing.T) {
	f := newMergeFixture(t)
	first := parent("o1", "BUYING", 10)
	first.Spent = i64(1450)
	if res := f.merge(t, f.a, first); !sameCounts(res, (ParentMergeResult{Accepted: 1})) {
		t.Fatalf("result = %+v", res)
	}
	o, dev := f.row(t, "o1")
	if o.Origin != "posted" || o.QtyFilled != 10 || dev != "device-a" || o.Departed || o.Pairing != "none" {
		t.Fatalf("established row = %+v dev=%s", o, dev)
	}

	// Behind: lower fill, lower spend. Accepted, no effect, device unchanged.
	stale := parent("o1", "BUYING", 5)
	stale.Spent = i64(700)
	if res := f.merge(t, f.b, stale); !sameCounts(res, (ParentMergeResult{Accepted: 1})) {
		t.Fatalf("stale result = %+v", res)
	}
	o, dev = f.row(t, "o1")
	if o.QtyFilled != 10 || *o.Spent != 1450 || dev != "device-a" {
		t.Fatalf("stale parent changed the offer: %+v dev=%s", o, dev)
	}

	// Ahead from the other device: advances and becomes latest writer.
	ahead := parent("o1", "BUYING", 40)
	ahead.Spent = i64(5800)
	ahead.Slot = i64(3)
	ahead.PostedAtMs = i64(111)
	f.merge(t, f.b, ahead)
	o, dev = f.row(t, "o1")
	if o.QtyFilled != 40 || *o.Spent != 5800 || *o.Slot != 3 || *o.PostedAtMs != 111 || dev != "device-b" {
		t.Fatalf("advanced row = %+v dev=%s", o, dev)
	}

	// Slot is set once from null; a timestamp keeps its earliest value, so a
	// later stamp changes nothing.
	later := parent("o1", "BUYING", 40)
	later.Slot = i64(5)
	later.PostedAtMs = i64(222)
	f.merge(t, f.a, later)
	o, dev = f.row(t, "o1")
	if *o.Slot != 3 || *o.PostedAtMs != 111 || dev != "device-b" {
		t.Fatalf("slot/posted rewritten: %+v dev=%s", o, dev)
	}

	// An earlier stamp replaces the stored one, whichever arrived first.
	earlier := parent("o1", "BUYING", 40)
	earlier.PostedAtMs = i64(99)
	f.merge(t, f.a, earlier)
	if o, _ = f.row(t, "o1"); *o.PostedAtMs != 99 {
		t.Fatalf("posted_at_ms = %d, want the earlier 99", *o.PostedAtMs)
	}
}

func TestMergeParentsTerminalIsFinal(t *testing.T) {
	f := newMergeFixture(t)
	term := parent("o1", "BOUGHT", 100)
	term.CompletedAtMs = i64(900)
	f.merge(t, f.a, term)

	// Behind the terminal outcome: an open Parent is a no-op.
	if res := f.merge(t, f.b, parent("o1", "BUYING", 60)); !sameCounts(res, (ParentMergeResult{Accepted: 1})) {
		t.Fatalf("open-behind result = %+v", res)
	}
	// Equal terminal retry is a no-op too.
	if res := f.merge(t, f.b, term); !sameCounts(res, (ParentMergeResult{Accepted: 1})) {
		t.Fatalf("duplicate terminal result = %+v", res)
	}
	// Contradiction: a different final outcome.
	other := parent("o1", "CANCELLED_BUY", 100)
	if res := f.merge(t, f.b, other); !sameCounts(res, (ParentMergeResult{Unresolved: 1})) {
		t.Fatalf("other outcome result = %+v", res)
	}
	o, dev := f.row(t, "o1")
	if o.State != "BOUGHT" || o.QtyFilled != 100 || dev != "device-a" {
		t.Fatalf("terminal offer changed: %+v dev=%s", o, dev)
	}

	// Terminal fill below a fill already seen is inconsistent.
	f.merge(t, f.a, parent("o2", "BUYING", 50))
	if res := f.merge(t, f.b, parent("o2", "CANCELLED_BUY", 30)); !sameCounts(res, (ParentMergeResult{Unresolved: 1})) {
		t.Fatalf("under-filled terminal result = %+v", res)
	}
	// A genuine full completion from the other device, after that refused
	// cancellation, credits the device that completed it. Both devices share
	// the Account, so only device_id can tell them apart.
	done := parent("o2", "BOUGHT", 100)
	done.CompletedAtMs = i64(950)
	if res := f.merge(t, f.b, done); !sameCounts(res, (ParentMergeResult{Accepted: 1})) {
		t.Fatalf("completion result = %+v", res)
	}
	// Neither a repeat of the completion nor older open evidence from the
	// starting device takes the credit back.
	f.merge(t, f.a, done)
	f.merge(t, f.a, parent("o2", "BUYING", 50))
	if o, dev := f.row(t, "o2"); o.State != "BOUGHT" || o.QtyFilled != 100 || *o.CompletedAtMs != 950 || dev != "device-b" {
		t.Fatalf("completed o2 = %+v dev=%s, want BOUGHT 100 by device-b", o, dev)
	}
	// And open evidence past a final fill.
	f.merge(t, f.a, parent("o3", "CANCELLED_BUY", 30))
	if res := f.merge(t, f.b, parent("o3", "BUYING", 50)); !sameCounts(res, (ParentMergeResult{Unresolved: 1})) {
		t.Fatalf("open-past-terminal result = %+v", res)
	}
	if o, _ := f.row(t, "o3"); o.State != "CANCELLED_BUY" || o.QtyFilled != 30 {
		t.Fatalf("o3 changed: %+v", o)
	}
}

func TestMergeParentsIdentityIsFixed(t *testing.T) {
	f := newMergeFixture(t)
	base := parent("o1", "BUYING", 10)
	base.Slot = i64(2)
	f.merge(t, f.a, base)

	mutations := map[string]func(*ParentRecord){
		"item":  func(p *ParentRecord) { p.ItemID = 562 },
		"side":  func(p *ParentRecord) { p.IsBuy = false },
		"price": func(p *ParentRecord) { p.Price = 146 },
		"total": func(p *ParentRecord) { p.QtyTotal = 101 },
		"slot":  func(p *ParentRecord) { p.Slot = i64(4) },
	}
	for name, mutate := range mutations {
		p := parent("o1", "BUYING", 90)
		p.Slot = i64(2)
		mutate(&p)
		res, err := portfolioOf(t, f.u).Offers().MergeParents(context.Background(), f.b, []ParentRecord{p}, 3_000)
		if err != nil || !sameCounts(res, (ParentMergeResult{Unresolved: 1})) {
			t.Fatalf("%s: res=%+v err=%v", name, res, err)
		}
	}
	o, dev := f.row(t, "o1")
	if o.QtyFilled != 10 || o.ItemID != 561 || dev != "device-a" {
		t.Fatalf("identity-mismatch parents changed the offer: %+v dev=%s", o, dev)
	}
}

// TestMergeParentsKeepsFirstOrigin: origin is not part of the compared
// identity. An Offer first stored as imported keeps that origin when the
// Plugin re-uploads it as posted, and the Parent still advances the fill.
func TestMergeParentsKeepsFirstOrigin(t *testing.T) {
	f := newMergeFixture(t)
	first := parent("o1", "BUYING", 10)
	first.Origin = "imported"
	f.merge(t, f.a, first)

	later := parent("o1", "BUYING", 40)
	later.Origin = "posted"
	if res := f.merge(t, f.b, later); !sameCounts(res, (ParentMergeResult{Accepted: 1})) {
		t.Fatalf("different-origin result = %+v", res)
	}
	o, dev := f.row(t, "o1")
	if o.QtyFilled != 40 || dev != "device-b" {
		t.Fatalf("different-origin parent did not advance: %+v dev=%s", o, dev)
	}
	var origin string
	if err := f.j.db.QueryRow(`SELECT origin FROM ge_offers WHERE user_id='alice' AND uuid='o1'`).Scan(&origin); err != nil {
		t.Fatal(err)
	}
	if origin != "imported" {
		t.Fatalf("stored origin = %q, want imported", origin)
	}
}

// TestMergeParentsIsOrderAndDeviceIndependent delivers the same consistent
// set in every order from alternating devices and expects identical Offers.
func TestMergeParentsIsOrderAndDeviceIndependent(t *testing.T) {
	mk := func() []ParentRecord {
		p1 := parent("o1", "BUYING", 0)
		p1.PostedAtMs = i64(100)
		p1.Slot = i64(1)
		p2 := parent("o1", "BUYING", 30)
		p2.Spent = i64(4350)
		p3 := parent("o1", "BOUGHT", 100)
		p3.Spent = i64(14500)
		p3.CompletedAtMs = i64(900)
		return []ParentRecord{p1, p2, p3}
	}
	perms := [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	var want []OfferRecord
	for _, perm := range perms {
		f := newMergeFixture(t)
		ps := mk()
		for n, idx := range perm {
			w := f.a
			if n%2 == 1 {
				w = f.b
			}
			if res := f.merge(t, w, ps[idx]); res.Unresolved != 0 {
				t.Fatalf("perm %v unresolved %+v", perm, res)
			}
		}
		o, _ := f.row(t, "o1")
		got := []OfferRecord{o.OfferRecord}
		if want == nil {
			want = got
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("perm %v = %+v, want %+v", perm, got, want)
		}
	}
	if want[0].State != "BOUGHT" || want[0].QtyFilled != 100 || *want[0].Spent != 14500 || *want[0].PostedAtMs != 100 || *want[0].CompletedAtMs != 900 {
		t.Fatalf("converged to %+v", want[0])
	}
}

func TestMergeParentsRechecksWriterInsideTransaction(t *testing.T) {
	revokers := map[string]string{
		"session": `UPDATE plugin_sessions SET revoked_at_ms = 5 WHERE session_id = '%s'`,
		"device":  `UPDATE plugin_devices SET revoked_at_ms = 5 WHERE device_id = 'device-a'`,
		"account": `UPDATE users SET status = 'disabled' WHERE user_id = 'alice'`,
	}
	names := make([]string, 0, len(revokers))
	for n := range revokers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		g := newMergeFixture(t)
		stmt := revokers[name]
		if name == "session" {
			stmt = `UPDATE plugin_sessions SET revoked_at_ms = 5 WHERE session_id = '` + g.a.SessionID + `'`
		}
		_, err := portfolioOf(t, g.u).Offers().MergeParents(context.Background(), g.a, []ParentRecord{parent("o1", "BUYING", 1)}, 100)
		if err != nil {
			t.Fatalf("%s: live writer refused: %v", name, err)
		}
		if _, err := g.j.db.Exec(stmt); err != nil {
			t.Fatalf("%s: revoke: %v", name, err)
		}
		_, err = portfolioOf(t, g.u).Offers().MergeParents(context.Background(), g.a, []ParentRecord{parent("o2", "BUYING", 1)}, 200)
		if !errors.Is(err, ErrParentWriterRevoked) {
			t.Fatalf("%s: err = %v, want ErrParentWriterRevoked", name, err)
		}
		var n int
		_ = g.j.db.QueryRow(`SELECT COUNT(*) FROM ge_offers WHERE uuid='o2'`).Scan(&n)
		if n != 0 {
			t.Fatalf("%s: revoked writer wrote a row", name)
		}
	}

	// Expiry is part of the recheck too.
	g := newMergeFixture(t)
	if _, err := portfolioOf(t, g.u).Offers().MergeParents(context.Background(), g.a, []ParentRecord{parent("o1", "BUYING", 1)}, 50_000); !errors.Is(err, ErrParentWriterRevoked) {
		t.Fatalf("expired session err = %v", err)
	}
}

func TestMergeParentsIsScopedToTheWritersAccount(t *testing.T) {
	f := newMergeFixture(t)
	bob := newTestAccount(t, f.j, "bob")
	markVerifiedActive(t, f.j, "bob")
	// Alice's session cannot write through Bob's repository.
	if _, err := portfolioOf(t, bob).Offers().MergeParents(context.Background(), f.a, []ParentRecord{parent("o1", "BUYING", 1)}, 2_000); !errors.Is(err, ErrParentWriterRevoked) {
		t.Fatalf("cross-Account writer err = %v", err)
	}
	f.merge(t, f.a, parent("o1", "BUYING", 1))
	rows, _ := portfolioOf(t, bob).Offers().AllOffers()
	if len(rows) != 0 {
		t.Fatalf("bob sees %+v", rows)
	}
}

func sameCounts(got, want ParentMergeResult) bool {
	return got.Accepted == want.Accepted && got.Unresolved == want.Unresolved
}

// TestMergeImportedWritesDevicelessImportedOffersIdempotently pins the
// one-time Offer History File import's write path: origin=imported, no
// device, monotonic against Offers already stored, and a repeat changes
// nothing.
func TestMergeImportedWritesDevicelessImportedOffersIdempotently(t *testing.T) {
	f := newMergeFixture(t)
	f.merge(t, f.a, parent("posted", "BUYING", 10))

	recs := []OfferRecord{
		parent("fresh", "BOUGHT", 100).OfferRecord,
		parent("posted", "BUYING", 5).OfferRecord, // behind: changes nothing
	}
	for run := 0; run < 2; run++ {
		res, err := portfolioOf(t, f.u).Offers().MergeImported(context.Background(), recs, 9_000)
		if err != nil || res.Accepted != 2 || res.Unresolved != 0 {
			t.Fatalf("run %d: MergeImported = %+v, %v; want 2 accepted", run, res, err)
		}
	}

	fresh, device := f.row(t, "fresh")
	if fresh.Origin != "imported" || device != "" || fresh.QtyFilled != 100 {
		t.Errorf("fresh = origin %q device %q filled %d; want imported, no device, 100", fresh.Origin, device, fresh.QtyFilled)
	}
	posted, device := f.row(t, "posted")
	if posted.Origin != "posted" || device != "device-a" || posted.QtyFilled != 10 {
		t.Errorf("posted = origin %q device %q filled %d; want untouched", posted.Origin, device, posted.QtyFilled)
	}

	// An imported advance keeps the device that last wrote the Offer.
	if _, err := portfolioOf(t, f.u).Offers().MergeImported(context.Background(), []OfferRecord{parent("posted", "BOUGHT", 100).OfferRecord}, 9_500); err != nil {
		t.Fatal(err)
	}
	posted, device = f.row(t, "posted")
	if posted.QtyFilled != 100 || device != "device-a" {
		t.Errorf("advanced posted = filled %d device %q; want 100, device-a", posted.QtyFilled, device)
	}
}

// TestMergeImportedPairsWithAnAdoptedOffer: an imported Offer goes through
// the same pairing as a posted one, so an Offer History File record of an
// order a device already adopted is counted once, and a repeat import
// changes nothing.
func TestMergeImportedPairsWithAnAdoptedOffer(t *testing.T) {
	f := newMergeFixture(t)
	f.merge(t, f.b, slotted("adopted-uuid", "adopted", "BUYING", 40, 3))

	rec := slotted("history-uuid", "posted", "BUYING", 30, 3).OfferRecord
	for run := 0; run < 2; run++ {
		res, err := portfolioOf(t, f.u).Offers().MergeImported(context.Background(), []OfferRecord{rec}, 9_000)
		if err != nil || res.Accepted != 1 || res.Unresolved != 0 {
			t.Fatalf("run %d: MergeImported = %+v, %v; want 1 accepted", run, res, err)
		}
	}

	if p, dup := f.pairingOf(t, "history-uuid"); p != "paired" || dup != "adopted-uuid" {
		t.Fatalf("imported pairing = %s/%q, want paired with adopted-uuid", p, dup)
	}
	if got := countedUUIDs(t, f); !reflect.DeepEqual(got, []string{"adopted-uuid"}) {
		t.Fatalf("counted Offers = %v, want the physical order once", got)
	}
	if o := f.rawOffer(t, "history-uuid"); o.Origin != "imported" {
		t.Errorf("imported row origin = %q, want imported", o.Origin)
	}
}

// TestMergeImportedRefusesMalformedRecords: the legacy parser lets a record
// through with no state or a side that contradicts it; the import stores
// neither, reports each as invalid, and still merges the good ones.
func TestMergeImportedRefusesMalformedRecords(t *testing.T) {
	f := newMergeFixture(t)
	stateless := parent("stateless", "BUYING", 10).OfferRecord
	stateless.State = ""
	wrongSide := parent("wrong-side", "BOUGHT", 100).OfferRecord
	wrongSide.IsBuy = false
	shortFilled := parent("short-filled", "BOUGHT", 99).OfferRecord
	openCompleted := parent("open-completed", "BUYING", 40).OfferRecord
	openCompleted.CompletedAtMs = i64(8_000)
	good := parent("good", "BOUGHT", 100).OfferRecord
	cancelled := parent("cancelled", "CANCELLED_BUY", 40).OfferRecord
	cancelled.CompletedAtMs = i64(8_000)

	res, err := portfolioOf(t, f.u).Offers().MergeImported(context.Background(),
		[]OfferRecord{stateless, good, wrongSide, shortFilled, openCompleted, cancelled}, 9_000)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{ImportInvalidRecord, "", ImportInvalidRecord, ImportInvalidRecord, ImportInvalidRecord, ""}
	if res.Accepted != 2 || res.Unresolved != 4 || !reflect.DeepEqual(res.Reasons, want) {
		t.Fatalf("MergeImported = %+v, want 2 accepted and reasons %v", res, want)
	}
	if got := countedUUIDs(t, f); !reflect.DeepEqual(got, []string{"cancelled", "good"}) {
		t.Fatalf("stored Offers = %v, want only the well-formed records", got)
	}
}

// Two Linked devices may report cumulative progress for the same Character
// while another Character reuses every client identifier. Each Portfolio
// counts its own latest physical fill once.
func TestLinkedDevicesMergeOnlyWithinTheirCharacter(t *testing.T) {
	f := newMergeFixture(t)
	main := portfolioOf(t, f.u)
	alt := characterPortfolio(t, f.u, "alice-alt")
	merge := func(pf *Portfolio, writer ParentWriter, filled int64, event string) {
		t.Helper()
		res, err := pf.Offers().MergeObservationBatch(context.Background(), writer,
			[]ParentRecord{parent("shared", "BUYING", filled)},
			[]ObservationRecord{obsRecord(event, "shared", 0, 100+filled, filled, "BUYING", "fill_change")}, 2_000)
		if err != nil || len(res.Outcomes) != 1 || res.Outcomes[0].Disposition != ObservationTrusted {
			t.Fatalf("%s fill %d = %+v (%v)", pf.CharacterID(), filled, res, err)
		}
	}
	merge(main, f.a, 10, "same-event")
	merge(main, f.b, 20, "other-device")
	merge(alt, f.b, 10, "same-event")
	for _, tc := range []struct {
		pf   *Portfolio
		want int64
	}{{main, 20}, {alt, 10}} {
		holdings, err := tc.pf.Offers().HoldingQuantities()
		if err != nil || holdings[561] != tc.want {
			t.Errorf("%s Holdings = %v (%v), want %d", tc.pf.CharacterID(), holdings, err, tc.want)
		}
	}
}
