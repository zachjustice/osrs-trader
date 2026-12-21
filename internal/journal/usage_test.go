package journal

import (
	"context"
	"strings"
	"sync"
	"testing"
)

// usageFixture is two Accounts whose Characters share item ids, with alice's
// main Character on the free slot, her alt unassigned and bob's main on a
// purchased slot.
type usageFixture struct {
	j          *Journal
	alice, bob *UserJournal
	main, alt  *Portfolio
	writer     ParentWriter
}

func newUsageFixture(t *testing.T) *usageFixture {
	t.Helper()
	j := newTestJournal(t)
	alice, bob := newTestAccount(t, j, "alice"), newTestAccount(t, j, "bob")
	markVerifiedActive(t, j, "alice")
	f := &usageFixture{j: j, alice: alice, bob: bob, main: portfolioOf(t, alice), alt: characterPortfolio(t, alice, "alice-alt")}
	portfolioOf(t, bob)
	assignSlot(t, j, "alice", "alice-main", "free")
	assignSlot(t, j, "bob", "bob-main", "purchased")
	seedDevice(t, j, "alice", "device-a")
	session := issuePluginSessionForDevice(t, j, "alice", "device-a", 0, 100*day)
	f.writer = ParentWriter{SessionID: session.Session.ID, DeviceID: "device-a"}
	return f
}

func assignSlot(t *testing.T, j *Journal, userID, characterID, kind string) {
	t.Helper()
	slot := characterID + "-slot"
	for _, stmt := range []string{
		`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES (?1, ?2, ?3, 0)`,
		`INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES (?1, ?2, ?1, ?4, 0)`,
	} {
		if _, err := j.db.Exec(stmt, slot, userID, kind, characterID); err != nil {
			t.Fatalf("assign %s slot: %v", kind, err)
		}
	}
}

func meter(t *testing.T, pf *Portfolio, atMs int64, ideas ...int64) *FreeUsage {
	t.Helper()
	usage, err := pf.MeterAdvice(context.Background(), AdviceMeter{ServedAtMs: atMs, Ideas: ideas})
	if err != nil {
		t.Fatalf("MeterAdvice: %v", err)
	}
	return usage
}

func buy(uuid string, item int64, slot int64) ParentRecord {
	p := parent(uuid, "BUYING", 0)
	p.ItemID, p.Slot = item, &slot
	return p
}

func (f *usageFixture) upload(t *testing.T, pf *Portfolio, atMs int64, ps ...ParentRecord) {
	t.Helper()
	if _, err := pf.Offers().MergeParents(context.Background(), f.writer, ps, atMs); err != nil {
		t.Fatalf("MergeParents: %v", err)
	}
}

func (f *usageFixture) usage(t *testing.T, atMs int64) FreeUsage {
	t.Helper()
	listed, err := f.alice.Characters().List(context.Background(), atMs)
	if err != nil {
		t.Fatal(err)
	}
	return listed.FreeUsage
}

func (f *usageFixture) allocated(t *testing.T) map[string]int64 {
	t.Helper()
	rows, err := f.j.db.Query(`SELECT character_id || '/' || offer_uuid, window_opened_at_ms FROM usage_allocated_buys`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var key string
		var window int64
		if err := rows.Scan(&key, &window); err != nil {
			t.Fatal(err)
		}
		out[key] = window
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestUsageWindowOpensOnceAndIsNeverExtended(t *testing.T) {
	f := newUsageFixture(t)
	if got := f.usage(t, 100); got.WindowEndMs != nil || got.Uses != 0 {
		t.Fatalf("usage before any advice = %+v, want no window", got)
	}
	if got := meter(t, portfolioOf(t, f.bob), 100, 561); got != nil {
		t.Errorf("paid Character's usage = %+v, want unmetered", got)
	}
	if n := countRowsIn(t, f.j, "usage_windows"); n != 0 {
		t.Fatalf("paid advice opened %d windows", n)
	}
	first := meter(t, f.main, 1_000)
	if first == nil || first.WindowEndMs == nil || *first.WindowEndMs != 1_000+7*day {
		t.Fatalf("first advice usage = %+v, want a window ending at %d", first, 1_000+7*day)
	}
	f.upload(t, f.main, 2_000) // an empty upload is no use
	if again := meter(t, f.main, 1_000+7*day-1, 561); *again.WindowEndMs != 1_000+7*day {
		t.Errorf("a later request moved the window end to %d", *again.WindowEndMs)
	}
	if got := f.usage(t, 1_000+7*day); got.WindowEndMs != nil {
		t.Errorf("usage at the window end = %+v, want none open", got)
	}
	if next := meter(t, f.main, 5_000+7*day); *next.WindowEndMs != 5_000+14*day {
		t.Errorf("request after expiry window end = %d, want a fresh window ending at %d", *next.WindowEndMs, 5_000+14*day)
	}
}

func TestConcurrentFirstAdviceOpensOneWindow(t *testing.T) {
	f := newUsageFixture(t)
	var wg sync.WaitGroup
	ends := make([]*FreeUsage, 8)
	errs := make([]error, len(ends))
	for i := range ends {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ends[i], errs[i] = f.main.MeterAdvice(context.Background(), AdviceMeter{ServedAtMs: int64(1_000 + i), Ideas: []int64{561}})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if n := countRowsIn(t, f.j, "usage_windows"); n != 1 {
		t.Fatalf("concurrent first requests opened %d windows", n)
	}
	for i, u := range ends {
		if u == nil || *u.WindowEndMs != *ends[0].WindowEndMs {
			t.Errorf("request %d usage = %+v, want the one window", i, u)
		}
	}
}

func TestAnIdeaActedOnIsOneUseInItsOwnWindow(t *testing.T) {
	f := newUsageFixture(t)
	meter(t, f.main, 1_000, 561, 562)
	meter(t, f.main, 2_000, 561) // a poll repeats the idea
	f.upload(t, f.main, 3_000, buy("o1", 561, 0))
	f.upload(t, f.main, 4_000, buy("o1", 561, 0), parent("o1", "BOUGHT", 100)) // fills and repeats
	f.upload(t, f.main, 5_000, buy("o2", 561, 1))                              // a second buy following the same idea
	f.upload(t, f.main, 6_000, buy("o3", 999, 2))                              // a buy no advice suggested
	if got := f.usage(t, 7_000); got.Uses != 1 {
		t.Errorf("uses = %d, want 1", got.Uses)
	}
	want := map[string]int64{"alice-main/o1": 1_000, "alice-main/o2": 1_000}
	if got := f.allocated(t); !sameWindows(got, want) {
		t.Errorf("allocated = %v, want %v", got, want)
	}

	// After the window ends, a buy following its idea still counts there.
	meter(t, f.main, 1_000+7*day-10, 562)
	f.upload(t, f.main, 1_000+7*day+5, buy("o4", 562, 3))
	if n := countRowsIn(t, f.j, "usage_uses"); n != 2 {
		t.Errorf("late evidence recorded %d uses, want 2", n)
	}
	if got := f.allocated(t)["alice-main/o4"]; got != 1_000 {
		t.Errorf("late buy allocated to window %d, want 1000", got)
	}
	if got := f.usage(t, 1_000+7*day+5); got.WindowEndMs != nil {
		t.Errorf("late evidence opened a window: %+v", got)
	}
}

func TestOnlyEvidenceFirstReceivedAfterAnIdeaWithinADayFollowsIt(t *testing.T) {
	f := newUsageFixture(t)
	f.upload(t, f.main, 500, buy("early", 561, 0))
	meter(t, f.main, 1_000, 561, 562, 563)
	f.upload(t, f.main, 1_500, parent("early", "BOUGHT", 100)) // known before the idea: never attributed
	f.upload(t, f.alt, 1_600, buy("alt", 561, 0))              // another Character's buy
	f.upload(t, f.main, 1_000+day+1, buy("stale", 562, 1))     // more than a day after the idea
	if n := countRowsIn(t, f.j, "usage_uses"); n != 0 {
		t.Fatalf("recorded %d uses, want none", n)
	}
	meter(t, f.main, 2_000+7*day, 563)
	f.upload(t, f.main, 3_000+7*day, buy("latest", 563, 2))
	if got := f.allocated(t); !sameWindows(got, map[string]int64{"alice-main/latest": 2_000 + 7*day}) {
		t.Errorf("allocated = %v, want the latest idea's window", got)
	}
}

func TestADuplicateOfACountedBuyAllocatesNothing(t *testing.T) {
	f := newUsageFixture(t)
	meter(t, f.main, 1_000, 561)
	f.upload(t, f.main, 2_000, buy("posted", 561, 4))
	adopted := buy("adopted", 561, 4)
	adopted.Origin = "adopted"
	f.upload(t, f.main, 2_500, adopted)
	var pairing string
	if err := f.j.db.QueryRow(`SELECT pairing FROM ge_offers WHERE uuid = 'adopted'`).Scan(&pairing); err != nil || pairing != PairingPaired {
		t.Fatalf("adopted pairing = %q, %v; want paired", pairing, err)
	}
	if got := f.allocated(t); !sameWindows(got, map[string]int64{"alice-main/posted": 1_000}) {
		t.Errorf("allocated = %v, want only the counted Offer", got)
	}
}

func TestObservationBatchesAllocateLikeParentUploads(t *testing.T) {
	f := newUsageFixture(t)
	meter(t, f.main, 1_000, 561)
	obs := ObservationRecord{EventID: "e1", OfferUUID: "o1", OfferSeq: 0, ObservedAtMs: 900, State: "BUYING", Kind: "posted"}
	for range 2 {
		if _, err := f.main.Offers().MergeObservationBatch(context.Background(), f.writer, []ParentRecord{buy("o1", 561, 0)}, []ObservationRecord{obs}, 2_000); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.allocated(t); !sameWindows(got, map[string]int64{"alice-main/o1": 1_000}) {
		t.Errorf("allocated = %v", got)
	}
	if got := f.usage(t, 2_000); got.Uses != 1 {
		t.Errorf("uses = %d, want 1", got.Uses)
	}
}

func TestUsageConstraintsHoldAgainstHandWrittenSQL(t *testing.T) {
	f := newUsageFixture(t)
	meter(t, f.main, 1_000, 561, 562)
	meter(t, f.alt, 1_000, 561)
	for _, stmt := range []string{
		`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES ('x', 'alice', 'purchased', 0)`,
	} {
		if _, err := f.j.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	seedOfferFor(t, f.j, "alice", "alice-main", "main-buy")
	seedOfferFor(t, f.j, "bob", "bob-main", "bob-buy")
	if _, err := f.j.db.Exec(`UPDATE ge_offers SET item_id = 561`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.j.db.Exec(`INSERT INTO usage_uses VALUES ('alice', 1000, 'alice-main', 561, 2000)`); err != nil {
		t.Fatalf("seed use: %v", err)
	}
	for name, stmt := range map[string]string{
		"an overlapping window":            `INSERT INTO usage_windows VALUES ('alice', 2000, 2000 + 604800000)`,
		"a second use of one idea":         `INSERT INTO usage_uses VALUES ('alice', 1000, 'alice-main', 561, 3000)`,
		"a use with no idea":               `INSERT INTO usage_uses VALUES ('alice', 1000, 'alice-main', 999, 3000)`,
		"another Account's Character":      `INSERT INTO usage_ideas VALUES ('alice', 1000, 'bob-main', 561, 1000, 1000)`,
		"an idea outside its window":       `INSERT INTO usage_ideas VALUES ('alice', 1000, 'alice-main', 700, 1000, 1000 + 604800000)`,
		"another Character's Offer":        `INSERT INTO usage_allocated_buys VALUES ('alice', 'alice-alt', 'main-buy', 1000, 561, 3000)`,
		"another Account's Offer":          `INSERT INTO usage_allocated_buys VALUES ('alice', 'alice-main', 'bob-buy', 1000, 561, 3000)`,
		"an Offer of another item":         `INSERT INTO usage_allocated_buys VALUES ('alice', 'alice-main', 'main-buy', 1000, 562, 3000)`,
		"a use of another Character":       `INSERT INTO usage_allocated_buys VALUES ('alice', 'alice-main', 'main-buy', 1000, 561, 3000), ('alice', 'alice-alt', 'main-buy', 1000, 561, 3000)`,
		"an Offer allocated a second time": `INSERT INTO usage_allocated_buys VALUES ('alice', 'alice-main', 'main-buy', 1000, 561, 3000), ('alice', 'alice-main', 'main-buy', 1000, 561, 3001)`,
	} {
		if _, err := f.j.db.Exec(stmt); err == nil {
			t.Errorf("%s was stored", name)
		}
	}
	if _, err := f.j.db.Exec(`UPDATE ge_offers SET is_buy = 0 WHERE uuid = 'main-buy'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.j.db.Exec(`INSERT INTO usage_allocated_buys VALUES ('alice', 'alice-main', 'main-buy', 1000, 561, 3000)`); err == nil ||
		!strings.Contains(err.Error(), "counted buy") {
		t.Errorf("a sell Offer was allocated: %v", err)
	}
}

func sameWindows(got, want map[string]int64) bool {
	if len(got) != len(want) {
		return false
	}
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

func countRowsIn(t *testing.T, j *Journal, table string) int {
	t.Helper()
	var n int
	if err := j.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *usageFixture) allocatedHoldings(t *testing.T, pf *Portfolio, live ...LiveOffer) map[int64]AllocatedHolding {
	t.Helper()
	got, err := pf.Offers().AllocatedHoldings(live)
	if err != nil {
		t.Fatalf("AllocatedHoldings: %v", err)
	}
	return got
}

func sell(uuid string, item, slot, filled, total int64, state string) ParentRecord {
	p := parent(uuid, state, filled)
	p.ItemID, p.Slot, p.IsBuy, p.QtyTotal = item, &slot, false, total
	return p
}

// Sales consume the oldest units first, so allocated units end only as FIFO
// matching reaches them, in whatever window; units an active sell Offer of the
// live read will sell need no instruction, and an allocated buy still active
// in that read is guidance of its own.
func TestAllocatedHoldingsEndAsFIFOSalesReachThem(t *testing.T) {
	f := newUsageFixture(t)
	early := buy("early", 561, 0)
	early.State, early.QtyFilled, early.QtyTotal = "BOUGHT", 30, 30
	f.upload(t, f.main, 500, early)
	meter(t, f.main, 1_000, 561)
	f.upload(t, f.main, 2_000, buy("alloc", 561, 1))
	if got := f.allocatedHoldings(t, f.main, LiveOffer{Slot: 1, ItemID: 561, IsBuy: true}); got[561].Units != 0 || got[561].ActiveBuys != 1 {
		t.Fatalf("active allocated buy = %+v, want one active buy and no units", got)
	}
	f.upload(t, f.main, 3_000, parent("alloc", "BOUGHT", 100))
	if got := f.allocatedHoldings(t, f.main); got[561].Units != 100 || got[561].ActiveBuys != 0 || got[561].ItemName != "Nature rune" {
		t.Fatalf("filled allocated buy = %+v, want 100 units", got)
	}

	// A later window's sale reaches the unallocated 30 first.
	f.upload(t, f.main, 14*day, sell("sold", 561, 2, 50, 50, "SOLD"))
	if got := f.allocatedHoldings(t, f.main); got[561].Units != 80 {
		t.Fatalf("after selling 50 = %+v, want 80 allocated units", got)
	}
	f.upload(t, f.main, 14*day+1, sell("selling", 561, 3, 10, 70, "SELLING"))
	if got := f.allocatedHoldings(t, f.main, LiveOffer{Slot: 3, ItemID: 561}); got[561].Units != 10 {
		t.Errorf("with 60 units pending in an active sell = %+v, want 10 needing action", got)
	}
	if got := f.allocatedHoldings(t, f.main, LiveOffer{Slot: 5, ItemID: 561}); len(got) != 0 {
		t.Errorf("with an active sell the journal has not seen = %+v, want every unit covered", got)
	}
	if got := f.allocatedHoldings(t, f.main, LiveOffer{Slot: 3, ItemID: 562}); got[561].Units != 70 {
		t.Errorf("with another item's sell = %+v, want 70", got)
	}
	f.upload(t, f.main, 14*day+2, sell("selling", 561, 3, 70, 70, "SOLD"))
	if got := f.allocatedHoldings(t, f.main); got[561].Units != 10 {
		t.Errorf("after the sell completed = %+v, want 10", got)
	}
	f.upload(t, f.main, 14*day+3, sell("last", 561, 4, 10, 10, "SOLD"))
	if got := f.allocatedHoldings(t, f.main); len(got) != 0 {
		t.Errorf("after the allocated units sold = %+v, want none", got)
	}

	// Another Character's identical item and another Account's are their own.
	f.upload(t, f.alt, 21*day, buy("alt-buy", 561, 0))
	if got := f.allocatedHoldings(t, f.alt, LiveOffer{Slot: 0, ItemID: 561, IsBuy: true}); len(got) != 0 {
		t.Errorf("unallocated buy = %+v, want none", got)
	}
}

func serveGate(t *testing.T, pf *Portfolio, atMs int64, ideas ...int64) (AdviceGate, *FreeUsage) {
	t.Helper()
	var gate AdviceGate
	usage, err := pf.ServeAdvice(context.Background(), func() int64 { return atMs }, func(g AdviceGate) ([]int64, error) {
		gate = g
		return ideas, nil
	})
	if err != nil {
		t.Fatalf("ServeAdvice: %v", err)
	}
	return gate, usage
}

// The gate is the usage before this response, read in the transaction that
// records the response's ideas: an unopened window reads as no uses, uses
// acted on since count at once, and a Character off the free slot is ungated.
func TestServeAdviceGatesOnUsageReadInItsTransaction(t *testing.T) {
	f := newUsageFixture(t)
	gate, usage := serveGate(t, f.main, 1_000, 561)
	if gate.FreeUsage == nil || gate.FreeUsage.Uses != 0 || gate.FreeUsage.WindowEndMs != nil || gate.ServedAtMs != 1_000 ||
		gate.Assignment != (AdviceAssignment{State: AdviceFree, ID: "alice-main-slot"}) {
		t.Fatalf("first gate = %+v, want the free assignment with no window yet", gate)
	}
	if usage == nil || usage.WindowEndMs == nil || *usage.WindowEndMs != 1_000+7*day {
		t.Fatalf("usage after = %+v, want the window it opened", usage)
	}
	f.upload(t, f.main, 2_000, buy("o1", 561, 0))
	if gate, _ := serveGate(t, f.main, 3_000); gate.FreeUsage.Uses != 1 {
		t.Errorf("gate after a use = %+v", gate.FreeUsage)
	}
	if gate, usage := serveGate(t, portfolioOf(t, f.bob), 3_000, 561); gate.FreeUsage != nil || usage != nil ||
		gate.Assignment != (AdviceAssignment{State: AdvicePaid, ID: "bob-main-slot"}) {
		t.Errorf("paid gate = %+v, usage %+v, want ungated on its assignment", gate, usage)
	}
	if gate, usage := serveGate(t, f.alt, 3_000, 561); gate.FreeUsage != nil || usage != nil ||
		gate.Assignment != (AdviceAssignment{State: AdviceInactive}) {
		t.Errorf("inactive gate = %+v, usage %+v, want ungated without an assignment", gate, usage)
	}
}
