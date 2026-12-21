package web

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing/stripefake"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal/journaltest"
)

// graceFixture is a paid Account with three purchased slots: the target Alt
// and the Primary character hold two, and two more Characters are linked
// without an assignment.
type graceFixture struct {
	s                       *Server
	fake                    *stripefake.Fake
	client                  *authClient
	main, alt, third, spare string
	subscription            string
	provider                string
	periodEndMs, deadlineMs int64
	post                    func(path, body string) *httptest.ResponseRecorder
	// intercept, when set, sees every request before the fake answers it.
	intercept func(*http.Request)
}

func newGraceFixture(t *testing.T) *graceFixture {
	t.Helper()
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
	f := &graceFixture{fake: fake}
	api := fake.Handler()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.intercept != nil {
			f.intercept(r)
		}
		api.ServeHTTP(w, r)
	}))
	t.Cleanup(provider.Close)
	fake.SetPublicURL(provider.URL)
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
	client := verifiedRenewalClient(t, s)
	f.s, f.client, f.provider = s, client, provider.URL
	f.main, f.alt = characterOf(testOwnerID), seedAlternateCharacter(t, s.journalPath, testOwnerID)
	f.third, f.spare = "e3420000-0000-4000-8000-000000000003", "e3420000-0000-4000-8000-000000000004"
	for i, id := range []string{f.third, f.spare} {
		if _, err := openJournalFile(t, s.journalPath).Exec(`INSERT INTO characters(character_id,user_id,account_hash,display_name,membership,linked_at_ms) VALUES(?,?,?,?,'unknown',?)`, id, testOwnerID, 3420+i, []string{"Third", "Spare"}[i], 3+i); err != nil {
			t.Fatal(err)
		}
	}
	// Browser requests only happen before the fake clock moves: a Browser
	// session does not outlive the months these tests cross, so later reads
	// use the raw Handler with the owner's Principal.
	f.post = func(path, body string) *httptest.ResponseRecorder {
		return client.do(http.MethodPost, path, []byte(body), map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
	}
	if rr := f.post("/api/billing/checkout", fmt.Sprintf(`{"characters":3,"interval":"monthly","mutation_key":"grace-purchase","target_character_id":%q}`, f.alt)); rr.Code != http.StatusOK {
		t.Fatalf("checkout: %d %s", rr.Code, rr.Body.String())
	}
	if err := fake.Pay(fake.Snapshot().Sessions[0].ID, stripefake.Paid); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	paid := billingOfRaw(t, s)
	if paid.Capacity != 3 || paid.PeriodEndMs == 0 {
		t.Fatalf("purchase: %+v", paid)
	}
	f.subscription = fake.Snapshot().Subscriptions[0].ID
	f.periodEndMs = paid.PeriodEndMs
	// Stripe creates the renewal invoice at the period boundary.
	f.deadlineMs = f.periodEndMs + access.RenewalGraceMs
	return f
}

func (f *graceFixture) at(t *testing.T, ms int64) {
	t.Helper()
	t.Setenv("FLIP_NOW", fmt.Sprintf("%d.%03d", ms/1000, ms%1000))
	f.fake.SetNow(time.UnixMilli(ms))
}

// replace cancels the Subscription and starts another for the same
// Customer whose first payment is still processing, as the Dashboard could.
// It returns the replacement's id.
func (f *graceFixture) replace(t *testing.T) string {
	t.Helper()
	if err := f.fake.Cancel(f.subscription); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"mode": {"subscription"}, "customer": {f.fake.Snapshot().Sessions[0].Customer},
		"line_items[0][price]": {"price_test_monthly"}, "line_items[0][quantity]": {"2"}}
	req, err := http.NewRequest(http.MethodPost, f.provider+"/v1/checkout/sessions", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer sk_test_flip")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var session struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&session); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("replacement session: %d %v", resp.StatusCode, err)
	}
	if err := f.fake.Pay(session.ID, stripefake.Processing); err != nil {
		t.Fatal(err)
	}
	for _, sub := range f.fake.Snapshot().Subscriptions {
		if sub.Status == "incomplete" {
			return sub.ID
		}
	}
	t.Fatal("no replacement Subscription")
	return ""
}

// lapse fails the renewal and lets the deadline pass unpaid.
func (f *graceFixture) lapse(t *testing.T) {
	t.Helper()
	f.failRenewal(t)
	f.at(t, f.deadlineMs)
	f.s.reconcileAllBilling(t.Context())
	if grace := billingOfRaw(t, f.s).RenewalGrace; grace == nil || !grace.Expired {
		t.Fatalf("lapse: %+v", grace)
	}
}

// failRenewal declines the renewal at the period boundary and lets a sweep
// one minute later observe it.
func (f *graceFixture) failRenewal(t *testing.T) {
	t.Helper()
	f.at(t, f.periodEndMs)
	if err := f.fake.FailRenewal(f.subscription); err != nil {
		t.Fatal(err)
	}
	f.at(t, f.periodEndMs+60_000)
	f.s.reconcileAllBilling(t.Context())
}

func (f *graceFixture) characters(t *testing.T) map[string]characterJSON {
	t.Helper()
	rr := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(rr, asPrincipal(httptest.NewRequest(http.MethodGet, "/api/characters", nil), testOwnerID))
	if rr.Code != http.StatusOK {
		t.Fatalf("characters: %d %s", rr.Code, rr.Body.String())
	}
	var body struct {
		Characters []characterJSON `json:"characters"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	out := map[string]characterJSON{}
	for _, c := range body.Characters {
		out[c.CharacterID] = c
	}
	return out
}

func slotKindOf(c characterJSON) string {
	if c.SlotKind == nil {
		return ""
	}
	return *c.SlotKind
}

// slotClocks is every purchased slot's cooldown, retired or not.
func (f *graceFixture) slotClocks(t *testing.T) map[string]int64 {
	t.Helper()
	rows, err := openJournalFile(t, f.s.journalPath).Query(`SELECT slot_id,coalesce(cooldown_ends_at_ms,0) FROM character_slots WHERE user_id=? AND kind='purchased'`, testOwnerID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at); err != nil {
			t.Fatal(err)
		}
		out[id] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func wantGraceNotice(t *testing.T, where string, got *access.BillingNotice, deadlineMs int64) {
	t.Helper()
	if got == nil || got.Kind != "renewal_grace" || got.DeadlineMs == nil || *got.DeadlineMs != deadlineMs {
		t.Fatalf("%s billing notice = %+v, want renewal_grace until %d", where, got, deadlineMs)
	}
}

func TestFailedRenewalKeepsPaidAccessForExactlySevenDays(t *testing.T) {
	f := newGraceFixture(t)
	f.failRenewal(t)
	plan := billingOfRaw(t, f.s)
	if plan.Plan != "paid" || plan.Capacity != 3 || plan.PeriodEndMs <= f.periodEndMs || plan.RenewalGrace == nil || plan.RenewalGrace.DeadlineMs != f.deadlineMs || plan.RenewalGrace.Expired {
		t.Fatalf("plan in grace: %+v", plan)
	}
	wantGraceNotice(t, "billing", plan.BillingNotice, f.deadlineMs)
	for _, id := range []string{f.main, f.alt} {
		c := f.characters(t)[id]
		if c.AccessDecision.State != access.StatePaid {
			t.Fatalf("%s in grace: %+v", c.DisplayLabel, c.AccessDecision)
		}
		wantGraceNotice(t, c.DisplayLabel, c.BillingNotice, f.deadlineMs)
	}
	second, _ := billing.ParsePlan(1, "monthly")
	if _, err := ownerOf(t, f.s.journalPath).Billing().StartPurchase(t.Context(), "second-subscription", second, "", "https://example.com", nowMS()); err != journal.ErrBillingPaymentOverdue {
		t.Fatalf("second purchase in grace = %v", err)
	}

	// Stripe's retries, a redelivered event and later sweeps keep the deadline.
	f.at(t, f.periodEndMs+3*24*60*60*1000)
	if err := f.fake.RetryInvoice(f.subscription); err != nil {
		t.Fatal(err)
	}
	owner := ownerOf(t, f.s.journalPath)
	for range 2 {
		if err := f.s.reconcileBilling(t.Context(), owner, "evt_test_retry"); err != nil {
			t.Fatal(err)
		}
	}
	f.s.reconcileAllBilling(t.Context())
	wantGraceNotice(t, "after retries", billingOfRaw(t, f.s).BillingNotice, f.deadlineMs)

	f.at(t, f.deadlineMs-1)
	if c := f.characters(t)[f.alt]; c.AccessDecision.State != access.StatePaid {
		t.Fatalf("one millisecond before the deadline: %+v", c.AccessDecision)
	}

	// No sweep and no webhook: the next request observes the fallback.
	f.at(t, f.deadlineMs)
	after := f.characters(t)
	if c := after[f.main]; slotKindOf(c) != "free" || c.AccessDecision.State != access.StateFree || c.BillingNotice == nil || c.BillingNotice.Kind != "payment_failed" {
		t.Fatalf("Primary at the deadline: %+v %+v", c.AccessDecision, c.BillingNotice)
	}
	for _, id := range []string{f.alt, f.third, f.spare} {
		if c := after[id]; c.AccessDecision.State != access.StateInactive {
			t.Fatalf("%s at the deadline: %+v", c.DisplayLabel, c.AccessDecision)
		}
	}
	if plan := billingOfRaw(t, f.s); plan.Plan != "free" || plan.Capacity != 0 || plan.BillingNotice == nil || plan.BillingNotice.Kind != "payment_failed" || plan.RenewalGrace == nil || !plan.RenewalGrace.Expired {
		t.Fatalf("plan after the deadline: %+v", plan)
	}
}

func TestOpenRenewalInvoiceKeepsNewPeriodCapacityUntilFailure(t *testing.T) {
	for _, reduced := range []bool{false, true} {
		t.Run(fmt.Sprintf("reduced=%t", reduced), func(t *testing.T) {
			f := newGraceFixture(t)
			want := 3
			if reduced {
				plan := billingOfRaw(t, f.s)
				if rr := f.post("/api/billing/reductions", fmt.Sprintf(`{"characters":1,"kept_character_ids":[%q],"revision":%d,"mutation_key":"open-invoice-reduction"}`, f.alt, plan.FutureRevision)); rr.Code != http.StatusOK {
					t.Fatalf("schedule reduction: %d %s", rr.Code, rr.Body.String())
				}
				want = 1
			}
			f.at(t, f.periodEndMs)
			if err := f.fake.OpenInvoice(f.subscription); err != nil {
				t.Fatal(err)
			}
			f.s.reconcileAllBilling(t.Context())
			open := billingOfRaw(t, f.s)
			if open.Capacity != want || open.Plan != "paid" || open.PeriodEndMs <= f.periodEndMs || open.RenewalGrace != nil {
				t.Fatalf("open renewal invoice: %+v", open)
			}
			if reduced {
				chars := f.characters(t)
				if chars[f.alt].AccessDecision.State != access.StatePaid || chars[f.main].AccessDecision.State != access.StateInactive {
					t.Fatalf("open reduced invoice: alt %+v, main %+v", chars[f.alt], chars[f.main])
				}
			}
			if err := f.fake.FailRenewal(f.subscription); err != nil {
				t.Fatal(err)
			}
			f.s.reconcileAllBilling(t.Context())
			failed := billingOfRaw(t, f.s)
			if failed.Capacity != want || failed.RenewalGrace == nil || failed.RenewalGrace.Expired || failed.RenewalGrace.DeadlineMs != f.deadlineMs {
				t.Fatalf("failed after open renewal invoice: %+v", failed)
			}
		})
	}
}

func TestPaymentAtGraceDeadlineRestoresWithoutPriorSettlement(t *testing.T) {
	f := newGraceFixture(t)
	f.failRenewal(t)
	f.at(t, f.deadlineMs)
	if err := f.fake.PayInvoice(f.subscription); err != nil {
		t.Fatal(err)
	}
	// Reconcile directly so no sweep or access request expires grace first.
	if err := f.s.reconcileBilling(t.Context(), ownerOf(t, f.s.journalPath), ""); err != nil {
		t.Fatal(err)
	}
	plan := billingOfRaw(t, f.s)
	if plan.Plan != "paid" || plan.Capacity != 3 || plan.Restored == nil || plan.Restored.RestoredAtMs != f.deadlineMs || len(plan.Restored.Characters) != 2 || plan.RenewalGrace != nil {
		t.Fatalf("payment at deadline: %+v", plan)
	}
	chars := f.characters(t)
	for _, id := range []string{f.main, f.alt} {
		if chars[id].AccessDecision.State != access.StatePaid {
			t.Fatalf("%s after recovery: %+v", id, chars[id])
		}
	}
}

// A restoration committing while GET /api/billing reads lands wholly after
// the response: the lapsed grace is never paired with the restored plan.
func TestBillingReadIsWhollyBeforeOrAfterARestoration(t *testing.T) {
	f := newGraceFixture(t)
	f.lapse(t)
	f.at(t, f.deadlineMs+24*60*60*1000)
	if err := f.fake.PayInvoice(f.subscription); err != nil {
		t.Fatal(err)
	}
	var restoreErr error
	f.s.billingViewRead = func() {
		f.s.billingViewRead = nil
		restoreErr = f.s.reconcileBilling(t.Context(), ownerOf(t, f.s.journalPath), "")
	}
	before := billingOfRaw(t, f.s)
	if restoreErr != nil {
		t.Fatal(restoreErr)
	}
	if f.s.billingViewRead != nil {
		t.Fatal("the restoration did not interleave with the read")
	}
	if before.Plan != "free" || before.Capacity != 0 || before.Restored != nil || before.RenewalGrace == nil || !before.RenewalGrace.Expired {
		t.Fatalf("read mixed the lapse with the restoration: %+v", before)
	}
	after := billingOfRaw(t, f.s)
	if after.Plan != "paid" || after.Capacity != 3 || after.Restored == nil || after.RenewalGrace != nil || after.BillingNotice != nil {
		t.Fatalf("restoration not visible after it committed: %+v", after)
	}
}

func TestConnectionRoutesSettleGraceAtDeadline(t *testing.T) {
	for _, route := range []string{"preview", "confirm"} {
		t.Run(route, func(t *testing.T) {
			f := newGraceFixture(t)
			f.failRenewal(t)
			deadline := time.Now().UnixMilli() + 1000
			if _, err := openJournalFile(t, f.s.journalPath).Exec(`UPDATE billing_accounts SET grace_deadline_ms=? WHERE user_id=?`, deadline, testOwnerID); err != nil {
				t.Fatal(err)
			}
			f.at(t, deadline-1000)
			hash, err := journal.ParseAccountHash("342099")
			if err != nil {
				t.Fatal(err)
			}
			detected, err := ownerOf(t, f.s.journalPath).Characters().Detect(t.Context(), journal.CharacterDetection{AccountHash: hash, DisplayName: "Late", Membership: journal.MembershipMember, NowMs: nowMS()})
			if err != nil {
				t.Fatal(err)
			}
			handle := string(detected.ConnectionHandle)
			if handle == "" {
				t.Fatalf("no pending connection: %+v", detected)
			}
			f.at(t, deadline)
			var got characterConnectionResponse
			if route == "preview" {
				got = connectionOK(t, getConnection(f.client, handle))
			} else {
				got = connectionOK(t, confirmConnection(t, f.client, handle))
			}
			if got.SlotCapacity != 1 || got.Outcome != "inactive" {
				t.Fatalf("%s at deadline: %+v", route, got)
			}
			if route == "confirm" && (got.Character == nil || got.Character.SlotKind != nil) {
				t.Fatalf("confirmed Character got a paid slot: %+v", got.Character)
			}
			if plan := billingOfRaw(t, f.s); plan.Capacity != 0 || plan.RenewalGrace == nil || !plan.RenewalGrace.Expired {
				t.Fatalf("%s did not settle grace: %+v", route, plan)
			}
		})
	}
}

func TestConnectionConfirmationExpiresGraceWhenDeadlinePassesAfterSettlement(t *testing.T) {
	f := newGraceFixture(t)
	f.failRenewal(t)
	owner := ownerOf(t, f.s.journalPath)
	hash, err := journal.ParseAccountHash("342099")
	if err != nil {
		t.Fatal(err)
	}
	detected, err := owner.Characters().Detect(t.Context(), journal.CharacterDetection{
		AccountHash: hash, DisplayName: "Late", Membership: journal.MembershipMember, NowMs: f.deadlineMs - 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if detected.ConnectionHandle == "" {
		t.Fatalf("no pending connection: %+v", detected)
	}
	if expired, err := owner.Billing().ExpireGrace(t.Context(), f.deadlineMs-1); err != nil || expired {
		t.Fatalf("settlement before deadline = %t, %v", expired, err)
	}

	confirmed, err := owner.Characters().ConfirmConnection(t.Context(), detected.ConnectionHandle,
		journal.CapacityChoice{Choice: journal.AssignOpenSlot}, f.deadlineMs)
	if err != nil {
		t.Fatal(err)
	}
	if !confirmed.Confirmed || confirmed.Outcome != journal.ConnectionInactive || confirmed.SlotCapacity != 1 ||
		confirmed.Character == nil || confirmed.Character.Access != journal.AccessNoCapacity {
		t.Fatalf("confirmation at deadline = %+v, want linked inactive with free capacity", confirmed)
	}
	if plan := billingOfRaw(t, f.s); plan.Capacity != 0 || plan.RenewalGrace == nil || !plan.RenewalGrace.Expired {
		t.Fatalf("confirmation did not expire grace: %+v", plan)
	}
}

func TestPaymentInsideGraceClearsNoticeAndKeepsAssignments(t *testing.T) {
	f := newGraceFixture(t)
	before := f.characters(t)
	f.failRenewal(t)
	f.at(t, f.deadlineMs-60_000)
	if err := f.fake.PayInvoice(f.subscription); err != nil {
		t.Fatal(err)
	}
	f.s.reconcileAllBilling(t.Context())
	plan := billingOfRaw(t, f.s)
	if plan.Plan != "paid" || plan.Capacity != 3 || plan.BillingNotice != nil || plan.Restored != nil {
		t.Fatalf("paid inside grace: %+v", plan)
	}
	f.at(t, f.deadlineMs+60_000)
	f.s.reconcileAllBilling(t.Context())
	after := f.characters(t)
	for id, c := range before {
		if after[id].Access != c.Access || slotKindOf(after[id]) != slotKindOf(c) || after[id].BillingNotice != nil {
			t.Fatalf("%s changed: %+v -> %+v", c.DisplayLabel, c, after[id])
		}
	}
}

func TestOverdueRenewalPaidAfterGraceRestoresPaidAssignments(t *testing.T) {
	for _, during := range []string{"untouched", "released", "free_replacement"} {
		t.Run(during, func(t *testing.T) {
			f := newGraceFixture(t)
			owner := ownerOf(t, f.s.journalPath)
			chars := owner.Characters()
			// The day before renewal, Third takes Alt's slot, the slot's first
			// switch, which starts a clock still running at recovery; Alt then
			// takes the never-held slot.
			now := f.periodEndMs - 24*60*60*1000
			listed, err := chars.List(t.Context(), now)
			if err != nil {
				t.Fatal(err)
			}
			var altSlot string
			for _, slot := range listed.Slots {
				if slot.CharacterID == f.alt {
					altSlot = slot.SlotID
				}
			}
			if _, err := chars.Release(t.Context(), f.alt, now); err != nil {
				t.Fatal(err)
			}
			if _, err := chars.Assign(t.Context(), f.third, journal.CapacityChoice{Choice: journal.AssignReassignment, SlotID: altSlot}, now); err != nil {
				t.Fatal(err)
			}
			if _, err := chars.Assign(t.Context(), f.alt, journal.CapacityChoice{Choice: journal.AssignOpenSlot}, now); err != nil {
				t.Fatal(err)
			}
			clocks := f.slotClocks(t)
			if clocks[altSlot] <= now {
				t.Fatalf("no clock on the switched slot: %+v", clocks)
			}
			paidSlots := map[string]string{}
			for id, c := range f.characters(t) {
				if slotKindOf(c) == "purchased" {
					paidSlots[id] = c.CharacterID
				}
			}
			if len(paidSlots) != 3 {
				t.Fatalf("paid holders before grace: %+v", paidSlots)
			}

			f.failRenewal(t)
			// The sweep expires grace even while Stripe cannot be read.
			f.at(t, f.deadlineMs)
			f.fake.FailNext("GET /v1/subscriptions", 5)
			f.s.reconcileAllBilling(t.Context())
			f.fake.FailNext("GET /v1/subscriptions", 0)
			if got := f.slotClocks(t); !maps.Equal(got, clocks) {
				t.Fatalf("fallback changed slot clocks: %+v -> %+v", clocks, got)
			}
			if c := f.characters(t)[f.main]; slotKindOf(c) != "free" {
				t.Fatalf("Primary after fallback: %+v", c)
			}
			want := []string{f.main, f.alt, f.third}
			switch during {
			case "released":
				if _, err := chars.Release(t.Context(), f.main, nowMS()); err != nil {
					t.Fatal(err)
				}
				want = []string{f.alt, f.third}
			case "free_replacement":
				if _, err := chars.Assign(t.Context(), f.spare, journal.CapacityChoice{Choice: journal.AssignFreeReplacement, ExpectedHolder: f.main}, nowMS()); err != nil {
					t.Fatal(err)
				}
				want = []string{f.alt, f.third, f.spare}
			}

			f.at(t, f.deadlineMs+24*60*60*1000)
			if err := f.fake.PayInvoice(f.subscription); err != nil {
				t.Fatal(err)
			}
			f.s.reconcileAllBilling(t.Context())
			plan := billingOfRaw(t, f.s)
			if plan.Plan != "paid" || plan.Capacity != 3 || plan.BillingNotice != nil || plan.Restored == nil {
				t.Fatalf("restored plan: %+v", plan)
			}
			var covered []string
			for _, c := range plan.Restored.Characters {
				covered = append(covered, c.CharacterID)
			}
			slices.Sort(covered)
			slices.Sort(want)
			if !slices.Equal(covered, want) {
				t.Fatalf("restored plan covers %v, want %v", covered, want)
			}
			after := f.characters(t)
			for _, id := range []string{f.main, f.alt, f.third, f.spare} {
				if active := slotKindOf(after[id]) == "purchased"; active != slices.Contains(want, id) {
					t.Fatalf("%s after recovery: %+v", after[id].DisplayLabel, after[id])
				}
			}
			if got := f.slotClocks(t); !maps.Equal(got, clocks) {
				t.Fatalf("recovery changed slot clocks: %+v -> %+v", clocks, got)
			}
			if c := after[f.third]; c.ReassignmentDeadlineMs == nil || *c.ReassignmentDeadlineMs != clocks[altSlot] {
				t.Fatalf("Third's restored slot deadline: %+v, want %d", c.ReassignmentDeadlineMs, clocks[altSlot])
			}
			if during != "untouched" {
				if c := after[f.main]; c.Access == "active" {
					t.Fatalf("an explicitly released Primary was restored: %+v", c)
				}
			}
		})
	}
}

// The restored notice belongs to the restored Subscription: it ends with
// that Subscription, and a replacement describes only its own plan.
func TestRestorationEndsWithItsSubscription(t *testing.T) {
	for _, exit := range []string{"ended", "replaced"} {
		t.Run(exit, func(t *testing.T) {
			f := newGraceFixture(t)
			f.lapse(t)
			f.at(t, f.deadlineMs+60_000)
			if err := f.fake.PayInvoice(f.subscription); err != nil {
				t.Fatal(err)
			}
			f.s.reconcileAllBilling(t.Context())
			if plan := billingOfRaw(t, f.s); plan.Restored == nil || plan.Capacity != 3 {
				t.Fatalf("restored plan: %+v", plan)
			}

			f.at(t, f.deadlineMs+120_000)
			var replacement string
			if exit == "ended" {
				if err := f.fake.Cancel(f.subscription); err != nil {
					t.Fatal(err)
				}
			} else {
				replacement = f.replace(t)
			}
			f.s.reconcileAllBilling(t.Context())
			plan := billingOfRaw(t, f.s)
			if plan.Plan != "free" || plan.Capacity != 0 || plan.Restored != nil || plan.RenewalGrace != nil || plan.BillingNotice != nil {
				t.Fatalf("after the restored Subscription %s: %+v", exit, plan)
			}
			if exit == "ended" {
				return
			}
			if err := f.fake.Settle(replacement, true); err != nil {
				t.Fatal(err)
			}
			f.s.reconcileAllBilling(t.Context())
			if plan := billingOfRaw(t, f.s); plan.Plan != "paid" || plan.Capacity != 3 || plan.Restored != nil || plan.RenewalGrace != nil {
				t.Fatalf("paid replacement: %+v", plan)
			}
		})
	}
}

// Grace belongs to the Subscription whose renewal failed. Paying a
// replacement buys anew and restores none of the old paid assignments.
func TestReplacementOfALapsedSubscriptionRestoresNothing(t *testing.T) {
	f := newGraceFixture(t)
	f.lapse(t)
	f.at(t, f.deadlineMs+60_000)
	replacement := f.replace(t)
	f.s.reconcileAllBilling(t.Context())
	plan := billingOfRaw(t, f.s)
	if plan.Plan != "free" || plan.Capacity != 0 || plan.RenewalGrace != nil || plan.BillingNotice != nil || plan.Restored != nil {
		t.Fatalf("unpaid replacement carried the old grace: %+v", plan)
	}
	var snapshot int
	if err := openJournalFile(t, f.s.journalPath).QueryRow(`SELECT count(*) FROM billing_grace_assignments WHERE user_id=?`, testOwnerID).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot != 0 {
		t.Fatalf("the old Subscription's snapshot survived: %d rows", snapshot)
	}

	f.at(t, f.deadlineMs+120_000)
	if err := f.fake.Settle(replacement, true); err != nil {
		t.Fatal(err)
	}
	f.s.reconcileAllBilling(t.Context())
	plan = billingOfRaw(t, f.s)
	if plan.Plan != "paid" || plan.Capacity != 3 || plan.Restored != nil || plan.RenewalGrace != nil {
		t.Fatalf("paid replacement: %+v", plan)
	}
	if c := f.characters(t)[f.alt]; slotKindOf(c) == "purchased" {
		t.Fatalf("the old Subscription's assignment was restored: %+v", c)
	}
}

// A reduction scheduled for the renewal that fails takes effect at the
// boundary all the same: grace holds the reduced plan, and paying afterwards
// restores it rather than the capacity the user gave up.
func TestScheduledReductionAppliesThroughGraceAndRecovery(t *testing.T) {
	f := newGraceFixture(t)
	plan := billingOfRaw(t, f.s)
	if rr := f.post("/api/billing/reductions", fmt.Sprintf(`{"characters":1,"kept_character_ids":[%q],"revision":%d,"mutation_key":"reduce-before-failure"}`, f.alt, plan.FutureRevision)); rr.Code != http.StatusOK {
		t.Fatalf("schedule reduction: %d %s", rr.Code, rr.Body.String())
	}
	// The schedule's next phase opens the renewal invoice at the boundary.
	f.failRenewal(t)
	inGrace := billingOfRaw(t, f.s)
	if inGrace.Capacity != 1 || inGrace.Future != nil {
		t.Fatalf("grace kept superseded capacity: %+v", inGrace)
	}
	wantGraceNotice(t, "reduced grace", inGrace.BillingNotice, f.deadlineMs)
	if c := f.characters(t); c[f.alt].AccessDecision.State != access.StatePaid || c[f.main].AccessDecision.State != access.StateInactive {
		t.Fatalf("selection in grace: alt %+v, main %+v", c[f.alt].AccessDecision, c[f.main].AccessDecision)
	}
	f.at(t, f.deadlineMs)
	f.s.reconcileAllBilling(t.Context())
	if c := f.characters(t); slotKindOf(c[f.main]) != "free" || c[f.alt].AccessDecision.State != access.StateInactive {
		t.Fatalf("fallback: main %+v, alt %+v", c[f.main], c[f.alt])
	}
	f.at(t, f.deadlineMs+60_000)
	if err := f.fake.PayInvoice(f.subscription); err != nil {
		t.Fatal(err)
	}
	f.s.reconcileAllBilling(t.Context())
	restored := billingOfRaw(t, f.s)
	if restored.Capacity != 1 || restored.Restored == nil || len(restored.Restored.Characters) != 1 || restored.Restored.Characters[0].CharacterID != f.alt {
		t.Fatalf("restored reduced plan: %+v", restored)
	}
	if c := f.characters(t); c[f.alt].AccessDecision.State != access.StatePaid || c[f.main].AccessDecision.State != access.StateInactive {
		t.Fatalf("paid capacity did not replace free: alt %+v, main %+v", c[f.alt].AccessDecision, c[f.main].AccessDecision)
	}
}

func TestFailedPurchaseAndIncreaseNeverEnterGrace(t *testing.T) {
	graceColumn := func(t *testing.T, s *Server) bool {
		t.Helper()
		var set bool
		if err := openJournalFile(t, s.journalPath).QueryRow(`SELECT coalesce((SELECT grace_deadline_ms IS NOT NULL FROM billing_accounts WHERE user_id=?),0)`, testOwnerID).Scan(&set); err != nil {
			t.Fatal(err)
		}
		return set
	}
	t.Run("initial purchase", func(t *testing.T) {
		fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
		provider := httptest.NewServer(fake.Handler())
		defer provider.Close()
		fake.SetPublicURL(provider.URL)
		s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
		client := verifiedRenewalClient(t, s)
		if rr := client.do(http.MethodPost, "/api/billing/checkout", []byte(`{"characters":3,"interval":"monthly","mutation_key":"declined"}`), map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()}); rr.Code != http.StatusOK {
			t.Fatalf("checkout: %d %s", rr.Code, rr.Body.String())
		}
		if err := fake.Pay(fake.Snapshot().Sessions[0].ID, stripefake.Processing); err != nil {
			t.Fatal(err)
		}
		if err := fake.Settle(fake.Snapshot().Subscriptions[0].ID, false); err != nil {
			t.Fatal(err)
		}
		s.reconcileAllBilling(t.Context())
		if got := billingOfRaw(t, s); got.Capacity != 0 || got.BillingNotice == nil || got.BillingNotice.Kind != "payment_failed" || graceColumn(t, s) {
			t.Fatalf("failed purchase: %+v", got)
		}
	})
	t.Run("capacity increase", func(t *testing.T) {
		f := newGraceFixture(t)
		var quote struct {
			ProrationDate int64 `json:"proration_date"`
		}
		if rr := f.post("/api/billing/increases/preview", `{"characters":5}`); rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &quote) != nil {
			t.Fatalf("increase preview: %d %s", rr.Code, rr.Body.String())
		}
		if rr := f.post("/api/billing/increases", fmt.Sprintf(`{"characters":5,"proration_date":%d,"mutation_key":"declined-increase"}`, quote.ProrationDate)); rr.Code != http.StatusOK {
			t.Fatalf("increase: %d %s", rr.Code, rr.Body.String())
		}
		if err := f.fake.SettleUpgrade(f.subscription, false); err != nil {
			t.Fatal(err)
		}
		f.s.reconcileAllBilling(t.Context())
		if got := billingOfRaw(t, f.s); got.Capacity != 3 || got.BillingNotice == nil || got.BillingNotice.Kind != "payment_failed" || graceColumn(t, f.s) {
			t.Fatalf("failed increase: %+v", got)
		}
	})
}

// Advice reads access on every request: the Plugin needs no reconnect to see
// grace, its expiry or the restored plan. The renewal state is a persisted
// fixture, because the advice fixture's market has no Stripe beside it.
func TestAdviceObservesGraceExpiryAndRecoveryOnTheNextRequest(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	db := openJournalFile(t, f.s.journalPath)
	primary := seedAlternateCharacter(t, f.s.journalPath, recOwnerA)
	advised := characterOf(recOwnerA)
	now := nowMS()
	deadline := now + 60_000
	for _, stmt := range []string{
		`UPDATE primary_characters SET character_id=?2 WHERE user_id=?1`,
		`UPDATE character_assignments SET ended_at_ms=assigned_at_ms WHERE user_id=?1 AND ended_at_ms IS NULL`,
		`INSERT INTO character_slots(slot_id,user_id,kind,created_at_ms) VALUES('e3420000-0000-4000-8000-0000000000a1',?1,'purchased',1)`,
		`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms) VALUES('e3420000-0000-4000-8000-0000000000a2',?1,'e3420000-0000-4000-8000-0000000000a1',?3,2)`,
		`INSERT INTO billing_accounts(user_id,customer_id,subscription_id,subscription_status,interval,capacity,period_end_ms,stripe_period_end_ms,stripe_invoice_created,stripe_invoice_id,stripe_stage,grace_period_end_ms,grace_deadline_ms)
			VALUES(?1,'cus_test_advice','sub_test_advice','past_due','monthly',1,?4,?4,100,'in_test_renewal',1,?4,?5)`,
	} {
		if _, err := db.Exec(stmt, string(recOwnerA), primary, advised, now+30*24*60*60*1000, deadline); err != nil {
			t.Fatal(err)
		}
	}
	type advice struct {
		AccessDecision access.Decision       `json:"access_decision"`
		BillingNotice  *access.BillingNotice `json:"billing_notice"`
	}
	inGrace := postRecs(f.a, adviceBody)
	got := decode[advice](t, inGrace.Body.Bytes())
	if inGrace.Code != http.StatusOK || got.AccessDecision.State != access.StatePaid {
		t.Fatalf("Recommendation in grace = %d %s", inGrace.Code, inGrace.Body.String())
	}
	wantGraceNotice(t, "Recommendation", got.BillingNotice, deadline)

	t.Setenv("FLIP_NOW", fmt.Sprintf("%d.%03d", deadline/1000, deadline%1000))
	for name, rr := range map[string]*httptest.ResponseRecorder{
		"Recommendation": postRecs(f.a, adviceBody),
		"Quote":          getQuote(f.a, recOutside, adviceQuery),
	} {
		if rr.Code != http.StatusForbidden || decode[errorBody](t, rr.Body.Bytes()).Code != "character_inactive" {
			t.Fatalf("%s after the deadline = %d %s", name, rr.Code, rr.Body.String())
		}
	}

	scoped, err := openJournal(t, f.s.journalPath).ForUser(recOwnerA)
	if err != nil {
		t.Fatal(err)
	}
	repo := scoped.Billing()
	ticket, err := repo.BeginReconciliation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	paid := billing.Decision{Marker: billing.Marker{PeriodEndMs: now + 30*24*60*60*1000, InvoiceCreatedUnix: 100, InvoiceID: "in_test_renewal", Stage: 2},
		Current: &billing.Current{SubscriptionID: "sub_test_advice", Status: "active", Interval: billing.Monthly, Quantity: 1, CurrentPeriodEndMs: now + 30*24*60*60*1000, LatestInvoiceID: "in_test_renewal", LatestInvoiceStatus: "paid"},
		Paid:    true, Capacity: 1, Outcomes: map[string]billing.Outcome{}}
	if applied, err := repo.ApplyReconciliation(t.Context(), ticket, paid, "", nowMS()); err != nil || !applied {
		t.Fatalf("overdue payment: applied %v, %v", applied, err)
	}
	restored := postRecs(f.a, adviceBody)
	got = decode[advice](t, restored.Body.Bytes())
	if restored.Code != http.StatusOK || got.AccessDecision.State != access.StatePaid || got.BillingNotice != nil {
		t.Fatalf("Recommendation after recovery = %d %s", restored.Code, restored.Body.String())
	}
}
