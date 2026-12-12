package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGE is one Character's Offers as the server keeps them for
// /offer-observations and /slots: a Parent establishes an Offer once, a
// `departed` Observation frees its slot, and every Offer stays in history.
// It records each Observation the server would reject.
type fakeGE struct {
	mu       sync.Mutex
	offers   []map[string]any
	byUUID   map[string]map[string]any
	departed map[string]bool
	seqs     map[string]bool
	rejected []string
	// failNext answers the next upload with 429 and writes nothing.
	failNext atomic.Bool
}

func newFakeGE() *fakeGE {
	return &fakeGE{byUUID: map[string]map[string]any{}, departed: map[string]bool{}, seqs: map[string]bool{}}
}

// stack establishes n open buys in slot, as earlier runs left them.
func (g *fakeGE) stack(slot, n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i := range n {
		uuid := fmt.Sprintf("load-earlier-slot-%d-offer-%d", slot, i)
		g.establish(map[string]any{"uuid": uuid, "is_buy": true, "slot": float64(slot), "state": "BUYING"})
	}
}

func (g *fakeGE) establish(p map[string]any) {
	uuid := p["uuid"].(string)
	if g.byUUID[uuid] == nil {
		g.byUUID[uuid] = p
		g.offers = append(g.offers, p)
	}
}

func (g *fakeGE) serve(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case strings.HasSuffix(r.URL.Path, "/offer-observations"):
		if g.failNext.CompareAndSwap(true, false) {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return true
		}
		var batch struct {
			Offers       []map[string]any `json:"offers"`
			Observations []map[string]any `json:"observations"`
		}
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return true
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, p := range batch.Offers {
			g.establish(p)
		}
		for _, o := range batch.Observations {
			uuid, _ := o["offer_uuid"].(string)
			seq := fmt.Sprintf("%s/%v", uuid, o["offer_seq"])
			p := g.byUUID[uuid]
			switch {
			case p == nil:
				g.rejected = append(g.rejected, fmt.Sprintf("%v names no Offer %s", o["event_id"], uuid))
			case g.seqs[seq]:
				g.rejected = append(g.rejected, fmt.Sprintf("%v reuses offer_seq %s", o["event_id"], seq))
			case o["kind"] == "departed" && buyState[o["state"].(string)] != p["is_buy"].(bool):
				g.rejected = append(g.rejected, fmt.Sprintf("%v departs %s with state %v of the other side", o["event_id"], uuid, o["state"]))
			default:
				g.seqs[seq] = true
				if o["kind"] == "departed" {
					g.departed[uuid] = true
				}
			}
		}
		fmt.Fprint(w, `{"acknowledged_event_ids":[],"unresolved_events":[],"rejected_events":[]}`)
		return true
	case strings.HasSuffix(r.URL.Path, "/slots"):
		g.mu.Lock()
		defer g.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"character_id": "c", "slots": g.occupancy()})
		return true
	}
	return false
}

var buyState = map[string]bool{"BUYING": true, "BOUGHT": true, "CANCELLED_BUY": true}

// occupancy is /slots' answer: per slot, the Offers that have not departed,
// oldest first.
func (g *fakeGE) occupancy() []map[string]any {
	slots := make([]map[string]any, 8)
	for s := range slots {
		held := []map[string]any{}
		for _, p := range g.offers {
			if slot, ok := p["slot"].(float64); ok && int(slot) == s && !g.departed[p["uuid"].(string)] {
				held = append(held, p)
			}
		}
		slots[s] = map[string]any{"slot": s, "offers": held}
	}
	return slots
}

// checkOneOfferPerSlot fails t when a slot holds more than one Offer or the
// harness sent an Observation the server would reject.
func (g *fakeGE) checkOneOfferPerSlot(t *testing.T) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, s := range g.occupancy() {
		if held := s["offers"].([]map[string]any); len(held) > 1 {
			var uuids []string
			for _, p := range held {
				uuids = append(uuids, p["uuid"].(string))
			}
			t.Errorf("slot %v holds %d Offers: %v", s["slot"], len(held), uuids)
		}
	}
	for _, r := range g.rejected {
		t.Errorf("rejected: %s", r)
	}
}

func (g *fakeGE) historySize() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.offers)
}

// geSetupHost is fakeSetupHost with g answering the Character's Offer
// routes.
func geSetupHost(t *testing.T, g *fakeGE) *httptest.Server {
	t.Helper()
	setup, _ := fakeSetupHost(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.serve(w, r) {
			setup.Config.Handler.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// setUp runs a rehearsal's setup alone against srv: the interrupt ends it
// before any load.
func setUp(t *testing.T, srv *httptest.Server, age int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	opts := defaultOptions()
	opts.Accounts, opts.Age, opts.Log = 1, age, io.Discard
	if _, err := rehearseOn(ctx, fakeTarget{srv.URL}, opts); err == nil || !strings.Contains(err.Error(), "interrupted after") {
		t.Fatalf("rehearseOn = %v, want setup to finish and the interrupt to end the run", err)
	}
}

// TestSetupDepartsOffersStackedByEarlierRuns: a reused Test Account whose
// slots hold several Offers each is reconciled on setup the way a Plugin
// reconciles on game login, and those Offers stay in history.
func TestSetupDepartsOffersStackedByEarlierRuns(t *testing.T) {
	g := newFakeGE()
	g.stack(0, 3)
	g.stack(3, 5)
	g.stack(7, 1)
	setUp(t, geSetupHost(t, g), 0)
	g.checkOneOfferPerSlot(t)
	if got, want := g.historySize(), 9+2; got != want {
		t.Errorf("history holds %d Offers, want %d", got, want)
	}
}

// TestAgedHistoryHoldsOneOfferPerSlot: -age places each earlier run's buys
// as a player would, departing a slot's Offer before reusing it, and keeps
// every one in history.
func TestAgedHistoryHoldsOneOfferPerSlot(t *testing.T) {
	g := newFakeGE()
	g.stack(1, 2)
	setUp(t, geSetupHost(t, g), 3)
	g.checkOneOfferPerSlot(t)
	if got, want := g.historySize(), 2+3*agedOffersPerRun+2; got != want {
		t.Errorf("history holds %d Offers, want %d", got, want)
	}
}

// signedInAccount is an Account already linked to Character c on base.
func signedInAccount(t *testing.T, base string) *account {
	t.Helper()
	a, err := newAccount(0, nil, base, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	a.character, a.quotePool = "c", []int{2, 4, 6}
	a.devices[0] = &device{access: "access", expiresAt: time.Now().Add(time.Hour)}
	return a
}

// TestSlotChangesDepartTheSlotsPreviousOffer: each slot-change departs the
// Offer already in its slot before placing a buy there, so the GE never
// holds more than one Offer per slot, even after an upload that failed.
func TestSlotChangesDepartTheSlotsPreviousOffer(t *testing.T) {
	g := newFakeGE()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.serve(w, r) {
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	a := signedInAccount(t, srv.URL)
	for n := range 30 {
		if n == 11 {
			g.failNext.Store(true)
		}
		req, k, settle, err := a.request(event{Kind: kindSlotChange})
		if err != nil || k != kindSlotChange {
			t.Fatalf("slot-change %d: kind %s, err %v", n, k, err)
		}
		resp, err := a.do(a.plugin, req)
		if err != nil {
			t.Fatal(err)
		}
		settle(resp.status)
	}
	g.checkOneOfferPerSlot(t)
	if got := g.historySize(); got != 29 {
		t.Errorf("history holds %d Offers, want the 29 uploads that succeeded", got)
	}
}

// Two failed uploads can settle in either order without making later
// evidence name a Parent that neither upload established.
func TestOverlappingFailedSlotChangesLeaveNoEvidenceParent(t *testing.T) {
	a := signedInAccount(t, "http://example.invalid")
	_, _, settleA, err := a.request(event{Kind: kindSlotChange})
	if err != nil {
		t.Fatal(err)
	}
	_, _, settleB, err := a.request(event{Kind: kindSlotChange})
	if err != nil {
		t.Fatal(err)
	}
	settleA(http.StatusTooManyRequests)
	settleB(http.StatusTooManyRequests)
	if a.offer != "" || a.slots[1] != nil || a.slots[2] != nil {
		t.Fatalf("failed uploads left offer %q and slots %v, %v", a.offer, a.slots[1], a.slots[2])
	}
	req, _, _, err := a.request(event{Kind: kindEvidence})
	if err != nil {
		t.Fatal(err)
	}
	var batch struct {
		Observations []map[string]any `json:"observations"`
	}
	if err := json.NewDecoder(req.Body).Decode(&batch); err != nil {
		t.Fatal(err)
	}
	if len(batch.Observations) != 0 {
		t.Errorf("later evidence names an unstored Offer: %v", batch.Observations)
	}
}

// The server can commit a batch while the client sees no response. The next
// buy in that slot must consult /slots before deciding what to depart.
func TestLostSlotUploadResponseReconcilesBeforeNextBuy(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprint("committed=", committed), func(t *testing.T) {
			g := newFakeGE()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !g.serve(w, r) {
					w.WriteHeader(http.StatusTeapot)
				}
			}))
			t.Cleanup(srv.Close)
			a := signedInAccount(t, srv.URL)
			req, _, settle, err := a.request(event{Kind: kindSlotChange})
			if err != nil {
				t.Fatal(err)
			}
			first := a.id("offer-1")
			if committed {
				if _, err := a.do(a.plugin, req); err != nil {
					t.Fatal(err)
				}
			}
			settle(0)
			if a.slots[1] == nil || a.slots[1].uuid != first || a.pending[1] == nil || a.offer != "" {
				t.Fatalf("lost response: slot %v, pending %v, evidence parent %q", a.slots[1], a.pending[1], a.offer)
			}
			// Return to the same GE Slot as the scheduled interaction stream.
			a.seq.Store(8)
			next, _, settleNext, err := a.request(event{Kind: kindSlotChange})
			if err != nil {
				t.Fatal(err)
			}
			if got := a.offer; (got == first) != committed {
				t.Errorf("reconciled evidence parent = %q, committed = %v", got, committed)
			}
			var batch struct {
				Observations []struct {
					UUID string `json:"offer_uuid"`
					Kind string `json:"kind"`
				} `json:"observations"`
			}
			if err := json.NewDecoder(next.Body).Decode(&batch); err != nil {
				t.Fatal(err)
			}
			departed := false
			for _, o := range batch.Observations {
				departed = departed || o.Kind == "departed" && o.UUID == first
			}
			if departed != committed {
				t.Errorf("departed uncertain Offer = %v, committed = %v", departed, committed)
			}
			// The body was consumed above; rebuild it for the server.
			body, err := next.GetBody()
			if err != nil {
				t.Fatal(err)
			}
			next.Body = body
			resp, err := a.do(a.plugin, next)
			if err != nil {
				t.Fatal(err)
			}
			settleNext(resp.status)
			g.checkOneOfferPerSlot(t)
			if a.pending[1] != nil {
				t.Fatal("reconciled slot is still pending")
			}
		})
	}
}
