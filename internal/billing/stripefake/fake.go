// Package stripefake is an HTTP fake of the slice of the Stripe API the app
// uses: Customers, Prices, Checkout Sessions, Subscriptions, invoices, the
// Customer Portal and signed webhook events. The app reaches it through the
// real SDK via the FLIP_STRIPE_API_BASE test seam, so the SDK's request
// encoding and response decoding are exercised for real.
//
// Go handler tests use it in process. The e2e suite and tools/qa run it as a
// separate process (./fakestripe) and drive the same operations through its
// /_fake control routes, and a browser pays on its hosted Checkout page.
//
// It is test tooling: it keeps everything in memory, honours Idempotency-Key
// like Stripe, records every API request, and delivers events signed with
// the test webhook secret -- immediately, or held so a test can drop,
// duplicate or reorder them.
package stripefake

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stripe/stripe-go/v86"
	"github.com/stripe/stripe-go/v86/webhook"
)

// Options configures a Fake. Zero Prices get the test defaults.
type Options struct {
	SecretKey     string
	WebhookSecret string
	PriceMonthly  string
	PriceAnnual   string
	// WebhookURL receives events; empty records them without delivering.
	WebhookURL string
	// WebhookClient posts events, for example trusting the app's test
	// certificate. Nil uses http.DefaultClient.
	WebhookClient *http.Client
	// PublicURL is the origin the hosted Checkout and portal pages live at.
	PublicURL string
	// ShortPeriodSeconds keeps the QA browser session valid across a paid boundary.
	ShortPeriodSeconds int64
}

// Outcome is how a hosted Checkout payment goes.
type Outcome string

const (
	// Paid: the first invoice is paid at once and the Subscription is active.
	Paid Outcome = "paid"
	// Processing: Checkout completes but the first invoice is still open, so
	// the Subscription is incomplete until Settle.
	Processing Outcome = "processing"
	// Declined: the card is refused and the Session stays open.
	Declined Outcome = "declined"
)

// Request is one recorded API request.
type Request struct {
	Method         string              `json:"method"`
	Path           string              `json:"path"`
	Form           map[string][]string `json:"form"`
	IdempotencyKey string              `json:"idempotency_key"`
}

// Event is one generated event.
type Event struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Payload []byte `json:"payload"`
}

type customer struct {
	id       string
	metadata map[string]string
	created  int64
	balance  int64
}

type session struct {
	id, customer, status, paymentStatus, subscription string
	priceID, successURL, cancelURL, clientReference   string
	quantity                                          int64
	expiresAt, created                                int64
	metadata                                          map[string]string
	declined                                          bool
}

type subscription struct {
	id, customer, status, priceID, latestInvoice string
	quantity                                     int64
	created, periodStart, periodEnd              int64
	metadata                                     map[string]string
	pendingQuantity                              int64
	cancelAtPeriodEnd                            bool
	scheduleID                                   string
	scheduledQuantity                            int64
	scheduledPriceID                             string
	scheduledAt                                  int64
}

type invoice struct {
	id, customer, subscription, status string
	amount                             int64
	amountDue                          int64
	created                            int64
}

type portalConfig struct {
	id       string
	metadata map[string]string
	features map[string]bool
}

type portalSession struct {
	id, customer, returnURL, configuration string
}

// Fake is one fake Stripe account.
type Fake struct {
	opts Options

	mu            sync.Mutex
	now           func() time.Time
	seq           int
	customers     map[string]*customer
	sessions      map[string]*session
	subscriptions map[string]*subscription
	invoices      map[string]*invoice
	portalConfigs []*portalConfig
	portals       map[string]*portalSession
	idempotent    map[string]recorded
	requests      []Request
	events        []Event
	held          []Event
	hold          bool
	failNext      map[string]int
	delivered     []DeliveryResult
}

// DeliveryResult is the app's answer to one delivered event.
type DeliveryResult struct {
	EventID string `json:"event_id"`
	Status  int    `json:"status"`
}

type recorded struct {
	status int
	body   []byte
	form   url.Values
}

// New builds a Fake.
func New(opts Options) *Fake {
	if opts.PriceMonthly == "" {
		opts.PriceMonthly = "price_test_monthly"
	}
	if opts.PriceAnnual == "" {
		opts.PriceAnnual = "price_test_annual"
	}
	return &Fake{
		opts: opts, now: time.Now,
		customers: map[string]*customer{}, sessions: map[string]*session{},
		subscriptions: map[string]*subscription{}, invoices: map[string]*invoice{},
		portals: map[string]*portalSession{}, idempotent: map[string]recorded{},
		failNext: map[string]int{},
	}
}

// SetPublicURL names the origin of the hosted pages, once a listener exists.
func (f *Fake) SetPublicURL(u string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opts.PublicURL = strings.TrimRight(u, "/")
}

// SetNow fixes the fake's clock for exact period-boundary tests.
func (f *Fake) SetNow(at time.Time) {
	f.mu.Lock()
	f.now = func() time.Time { return at }
	events := f.endDueSubscriptions()
	f.mu.Unlock()
	f.publish(events)
}

func (f *Fake) endDueSubscriptions() []Event {
	var events []Event
	for _, sub := range f.subscriptions {
		if sub.scheduledQuantity > 0 && sub.scheduledAt == sub.periodEnd && f.now().Unix() >= sub.periodEnd {
			if sub.pendingQuantity != 0 {
				if pending := f.invoices[sub.latestInvoice]; pending != nil {
					pending.status = "void"
					events = append(events, f.event("invoice.voided", f.invoiceJSON(pending)))
				}
			}
			sub.priceID, sub.quantity, sub.pendingQuantity = sub.scheduledPriceID, sub.scheduledQuantity, 0
			sub.scheduledQuantity, sub.scheduleID = 0, ""
			sub.periodStart = sub.periodEnd
			at := time.Unix(sub.periodEnd, 0)
			if sub.priceID == f.opts.PriceAnnual {
				sub.periodEnd = at.AddDate(1, 0, 0).Unix()
			} else {
				sub.periodEnd = at.AddDate(0, 1, 0).Unix()
			}
			if f.opts.ShortPeriodSeconds > 0 {
				sub.periodEnd = sub.periodStart + f.opts.ShortPeriodSeconds
			}
			unit := int64(100)
			if sub.priceID == f.opts.PriceAnnual {
				unit = 1000
			}
			inv := &invoice{id: f.id("in"), customer: sub.customer, subscription: sub.id, status: "open", amount: unit * sub.quantity, amountDue: unit * sub.quantity, created: f.now().Unix()}
			f.invoices[inv.id], sub.latestInvoice = inv, inv.id
			events = append(events, f.event("customer.subscription.updated", f.subscriptionJSON(sub)), f.event("invoice.created", f.invoiceJSON(inv)))
		}
		if sub.cancelAtPeriodEnd && sub.status != "canceled" && f.now().Unix() >= sub.periodEnd {
			sub.status = "canceled"
			events = append(events, f.event("customer.subscription.deleted", f.subscriptionJSON(sub)))
		}
	}
	return events
}

// SetCredit applies customer credit to the next invoice preview and charge.
func (f *Fake) SetCredit(customerID string, cents int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.customers[customerID]
	if !ok || cents < 0 {
		return fmt.Errorf("stripefake: invalid customer credit")
	}
	c.balance = -cents
	return nil
}

// SetWebhookURL names where events are delivered.
func (f *Fake) SetWebhookURL(u string, client *http.Client) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opts.WebhookURL, f.opts.WebhookClient = u, client
}

func (f *Fake) id(prefix string) string {
	f.seq++
	raw := make([]byte, 6)
	_, _ = rand.Read(raw)
	return fmt.Sprintf("%s_test_%d_%s", prefix, f.seq, hex.EncodeToString(raw))
}

// Handler serves the fake API, the hosted pages and the control routes.
func (f *Fake) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/", f.serveAPI)
	mux.HandleFunc("GET /checkout/{id}", f.serveCheckoutPage)
	mux.HandleFunc("POST /checkout/{id}/{outcome}", f.serveCheckoutAction)
	mux.HandleFunc("GET /portal/{id}", f.servePortalPage)
	f.controlRoutes(mux)
	return mux
}

// -- the Stripe API ---------------------------------------------------------

func (f *Fake) serveAPI(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+f.opts.SecretKey {
		writeStripeError(w, http.StatusUnauthorized, "invalid_request_error", "Invalid API Key provided.")
		return
	}
	if err := r.ParseForm(); err != nil {
		writeStripeError(w, http.StatusBadRequest, "invalid_request_error", "malformed form")
		return
	}
	key := r.Header.Get("Idempotency-Key")
	f.mu.Lock()
	f.requests = append(f.requests, Request{Method: r.Method, Path: r.URL.Path, Form: cloneForm(r.Form), IdempotencyKey: key})
	if n := f.failNext[r.Method+" "+routeOf(r.URL.Path)]; n > 0 {
		f.failNext[r.Method+" "+routeOf(r.URL.Path)] = n - 1
		f.mu.Unlock()
		writeStripeError(w, http.StatusInternalServerError, "api_error", "injected failure")
		return
	}
	if key != "" && r.Method == http.MethodPost {
		if prior, ok := f.idempotent[r.URL.Path+"\x00"+key]; ok {
			f.mu.Unlock()
			if !equalForm(prior.form, r.Form) {
				writeStripeError(w, http.StatusBadRequest, "idempotency_error", "Keys for idempotent requests can only be used with the same parameters they were first used with.")
				return
			}
			w.Header().Set("Idempotent-Replayed", "true")
			writeRaw(w, prior.status, prior.body)
			return
		}
	}
	status, body, events := f.dispatch(r)
	if key != "" && r.Method == http.MethodPost && status < 500 {
		f.idempotent[r.URL.Path+"\x00"+key] = recorded{status, body, cloneForm(r.Form)}
	}
	f.mu.Unlock()
	writeRaw(w, status, body)
	f.publish(events)
}

func equalForm(a, b url.Values) bool {
	if len(a) != len(b) {
		return false
	}
	for key, values := range a {
		other, ok := b[key]
		if !ok || len(values) != len(other) {
			return false
		}
		for i := range values {
			if values[i] != other[i] {
				return false
			}
		}
	}
	return true
}

// routeOf collapses ids so failures can be injected per operation.
func routeOf(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, p := range parts {
		if strings.Contains(p, "_test_") || strings.HasPrefix(p, "price_") {
			parts[i] = "{id}"
		}
	}
	return "/" + strings.Join(parts, "/")
}

func (f *Fake) dispatch(r *http.Request) (int, []byte, []Event) {
	path := strings.TrimPrefix(r.URL.Path, "/v1/")
	parts := strings.Split(path, "/")
	form := r.Form
	switch {
	case r.Method == http.MethodPost && path == "customers":
		c := &customer{id: f.id("cus"), metadata: bracketMap(form, "metadata"), created: f.now().Unix()}
		f.customers[c.id] = c
		return ok(f.customerJSON(c))
	case r.Method == http.MethodGet && path == "customers":
		var out []any
		for _, c := range f.customers {
			out = append(out, f.customerJSON(c))
		}
		return ok(list("/v1/customers", out))
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "prices":
		return f.price(parts[1])
	case r.Method == http.MethodPost && path == "subscription_schedules":
		sub := f.subscriptions[form.Get("from_subscription")]
		if sub == nil {
			return notFound("subscription")
		}
		if sub.scheduleID == "" {
			sub.scheduleID = f.id("sub_sched")
		}
		return ok(f.scheduleJSON(sub))
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "subscription_schedules":
		sub := f.scheduleSubscription(parts[1])
		if sub == nil {
			return notFound("subscription_schedule")
		}
		return ok(f.scheduleJSON(sub))
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "subscription_schedules" && parts[2] == "release":
		sub := f.scheduleSubscription(parts[1])
		if sub == nil {
			return notFound("subscription_schedule")
		}
		if ended(sub) {
			return canceledSchedule("release")
		}
		out := f.scheduleJSON(sub)
		sub.scheduleID = ""
		sub.scheduledQuantity = 0
		return ok(out)
	case r.Method == http.MethodPost && len(parts) == 2 && parts[0] == "subscription_schedules":
		sub := f.scheduleSubscription(parts[1])
		if sub == nil {
			return notFound("subscription_schedule")
		}
		if ended(sub) {
			return canceledSchedule("update")
		}
		quantity, err := strconv.ParseInt(form.Get("phases[1][items][0][quantity]"), 10, 64)
		if err != nil || quantity < 1 {
			return stripeError(http.StatusBadRequest, "invalid_request_error", "invalid scheduled quantity")
		}
		end, err := strconv.ParseInt(form.Get("phases[0][end_date]"), 10, 64)
		if err != nil || end != sub.periodEnd {
			return stripeError(http.StatusBadRequest, "invalid_request_error", "invalid phase end")
		}
		sub.scheduledQuantity = quantity
		sub.scheduledPriceID = form.Get("phases[1][items][0][price]")
		sub.scheduledAt = end
		return ok(f.scheduleJSON(sub))
	case r.Method == http.MethodPost && path == "checkout/sessions":
		return f.createSession(form)
	case r.Method == http.MethodGet && path == "checkout/sessions":
		var out []any
		for _, s := range f.sortedSessions() {
			if (form.Get("customer") == "" || s.customer == form.Get("customer")) &&
				(form.Get("status") == "" || s.status == form.Get("status")) {
				out = append(out, f.sessionJSON(s))
			}
		}
		return ok(list("/v1/checkout/sessions", out))
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "checkout" && parts[1] == "sessions":
		s, found := f.sessions[parts[2]]
		if !found {
			return notFound("checkout session")
		}
		return ok(f.sessionJSON(s))
	case r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "checkout" && parts[3] == "expire":
		s, found := f.sessions[parts[2]]
		if !found {
			return notFound("checkout session")
		}
		if s.status != "open" {
			return stripeError(http.StatusBadRequest, "invalid_request_error",
				"Only Checkout Sessions with a status of open can be expired.")
		}
		s.status = "expired"
		return withEvents(ok(f.sessionJSON(s)))(f.event("checkout.session.expired", f.sessionJSON(s)))
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "invoices":
		i, found := f.invoices[parts[1]]
		if !found {
			return notFound("invoice")
		}
		return ok(f.invoiceJSON(i))
	case r.Method == http.MethodPost && path == "invoices/create_preview":
		s, found := f.subscriptions[form.Get("subscription")]
		if !found {
			return notFound("subscription")
		}
		quantity, err := strconv.ParseInt(form.Get("subscription_details[items][0][quantity]"), 10, 64)
		if err != nil || quantity <= s.quantity {
			return stripeError(http.StatusBadRequest, "invalid_request_error", "invalid quantity")
		}
		date, err := strconv.ParseInt(form.Get("subscription_details[proration_date]"), 10, 64)
		if err != nil {
			return stripeError(http.StatusBadRequest, "invalid_request_error", "missing proration date")
		}
		amount := f.proration(s, quantity, date)
		unit := int64(100)
		if s.priceID == f.opts.PriceAnnual {
			unit = 1000
		}
		return ok(map[string]any{"id": "upcoming_in_" + s.id, "object": "invoice", "amount_due": amount + unit*quantity, "starting_balance": f.customers[s.customer].balance, "currency": "usd", "status": "draft",
			"lines": list("/v1/invoices/upcoming/lines", []any{
				map[string]any{"id": "il_proration", "object": "line_item", "amount": amount, "period": map[string]any{"start": date, "end": s.periodEnd}, "parent": map[string]any{"type": "subscription_item_details", "subscription_item_details": map[string]any{"subscription_item": "si_" + strings.TrimPrefix(s.id, "sub_"), "subscription": s.id, "proration": true}}},
				map[string]any{"id": "il_renewal", "object": "line_item", "amount": unit * quantity, "parent": map[string]any{"type": "subscription_item_details", "subscription_item_details": map[string]any{"subscription_item": "si_" + strings.TrimPrefix(s.id, "sub_"), "subscription": s.id, "proration": false}}},
			})})
	case r.Method == http.MethodGet && path == "subscriptions":
		f.endDueSubscriptions()
		var out []any
		for _, s := range f.sortedSubscriptions() {
			if s.customer != form.Get("customer") && form.Get("customer") != "" {
				continue
			}
			if form.Get("status") != "all" && (s.status == "canceled" || s.status == "incomplete_expired") {
				continue
			}
			out = append(out, f.subscriptionJSON(s))
		}
		return ok(list("/v1/subscriptions", out))
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "subscriptions":
		f.endDueSubscriptions()
		s, found := f.subscriptions[parts[1]]
		if !found {
			return notFound("subscription")
		}
		return ok(f.subscriptionJSON(s))
	case r.Method == http.MethodDelete && len(parts) == 2 && parts[0] == "subscriptions":
		s, found := f.subscriptions[parts[1]]
		if !found {
			return notFound("subscription")
		}
		if form.Get("prorate") != "false" || form.Get("invoice_now") != "false" {
			return stripeError(http.StatusBadRequest, "invalid_request_error", "cancellation must neither prorate nor invoice")
		}
		if s.status == "canceled" || s.status == "incomplete_expired" {
			return stripeError(http.StatusBadRequest, "invalid_request_error", "subscription already canceled")
		}
		s.status = "canceled"
		return withEvents(ok(f.subscriptionJSON(s)))(f.event("customer.subscription.deleted", f.subscriptionJSON(s)))
	case r.Method == http.MethodPost && len(parts) == 2 && parts[0] == "subscriptions":
		s, found := f.subscriptions[parts[1]]
		if !found {
			return notFound("subscription")
		}
		if flag := form.Get("cancel_at_period_end"); flag != "" {
			if flag != "true" && flag != "false" {
				return stripeError(http.StatusBadRequest, "invalid_request_error", "invalid cancel_at_period_end")
			}
			if s.status == "canceled" {
				return stripeError(http.StatusBadRequest, "invalid_request_error", "subscription already canceled")
			}
			s.cancelAtPeriodEnd = flag == "true"
			return withEvents(ok(f.subscriptionJSON(s)))(f.event("customer.subscription.updated", f.subscriptionJSON(s)))
		}
		quantity, err := strconv.ParseInt(form.Get("items[0][quantity]"), 10, 64)
		if err != nil || quantity <= s.quantity || s.pendingQuantity != 0 || form.Get("payment_behavior") != "pending_if_incomplete" || form.Get("proration_behavior") != "always_invoice" {
			return stripeError(http.StatusBadRequest, "invalid_request_error", "invalid pending increase")
		}
		date, err := strconv.ParseInt(form.Get("proration_date"), 10, 64)
		if err != nil {
			return stripeError(http.StatusBadRequest, "invalid_request_error", "missing proration date")
		}
		amount := f.proration(s, quantity, date)
		customer := f.customers[s.customer]
		due := amount + customer.balance
		if due < 0 {
			due = 0
		}
		inv := &invoice{id: f.id("in"), customer: s.customer, subscription: s.id, status: "open", amount: amount, amountDue: due, created: f.now().Unix()}
		f.invoices[inv.id] = inv
		s.latestInvoice = inv.id
		s.pendingQuantity = quantity
		var events []Event
		if due < 50 {
			inv.amountDue = 0
			customer.balance += amount
			inv.status = "paid"
			s.quantity = quantity
			s.pendingQuantity = 0
			events = append(events, f.event("invoice.paid", f.invoiceJSON(inv)))
		} else {
			customer.balance = 0
			events = append(events, f.event("invoice.created", f.invoiceJSON(inv)))
		}
		events = append(events, f.event("customer.subscription.updated", f.subscriptionJSON(s)))
		return withEvents(ok(f.subscriptionJSON(s)))(events...)
	case r.Method == http.MethodGet && path == "billing_portal/configurations":
		var out []any
		for _, c := range f.portalConfigs {
			out = append(out, f.portalConfigJSON(c))
		}
		return ok(list("/v1/billing_portal/configurations", out))
	case r.Method == http.MethodPost && path == "billing_portal/configurations":
		c := &portalConfig{id: f.id("bpc"), metadata: bracketMap(form, "metadata"), features: map[string]bool{}}
		for _, feature := range []string{"payment_method_update", "invoice_history", "subscription_update", "subscription_cancel", "customer_update"} {
			c.features[feature] = form.Get("features["+feature+"][enabled]") == "true"
		}
		f.portalConfigs = append(f.portalConfigs, c)
		return ok(f.portalConfigJSON(c))
	case r.Method == http.MethodPost && path == "billing_portal/sessions":
		if _, found := f.customers[form.Get("customer")]; !found {
			return notFound("customer")
		}
		p := &portalSession{id: f.id("bps"), customer: form.Get("customer"), returnURL: form.Get("return_url"),
			configuration: form.Get("configuration")}
		f.portals[p.id] = p
		return ok(map[string]any{"id": p.id, "object": "billing_portal.session", "customer": p.customer,
			"return_url": p.returnURL, "configuration": p.configuration, "url": f.opts.PublicURL + "/portal/" + p.id})
	}
	return stripeError(http.StatusNotFound, "invalid_request_error", "Unrecognized request URL ("+r.Method+" "+r.URL.Path+").")
}

func (f *Fake) price(id string) (int, []byte, []Event) {
	interval, amount := "", int64(0)
	switch id {
	case f.opts.PriceMonthly:
		interval, amount = "month", 100
	case f.opts.PriceAnnual:
		interval, amount = "year", 1000
	default:
		return notFound("price")
	}
	return ok(map[string]any{"id": id, "object": "price", "active": true, "currency": "usd", "unit_amount": amount,
		"type": "recurring", "product": "prod_test_flip",
		"recurring": map[string]any{"interval": interval, "interval_count": 1, "usage_type": "licensed"}})
}

func (f *Fake) createSession(form url.Values) (int, []byte, []Event) {
	if form.Get("mode") != "subscription" {
		return stripeError(http.StatusBadRequest, "invalid_request_error", "mode must be subscription")
	}
	if _, found := f.customers[form.Get("customer")]; !found {
		return stripeError(http.StatusBadRequest, "invalid_request_error", "No such customer")
	}
	priceID := form.Get("line_items[0][price]")
	if priceID != f.opts.PriceMonthly && priceID != f.opts.PriceAnnual {
		return stripeError(http.StatusBadRequest, "invalid_request_error", "No such price")
	}
	quantity, err := strconv.ParseInt(form.Get("line_items[0][quantity]"), 10, 64)
	if err != nil || quantity < 1 || form.Get("line_items[1][price]") != "" {
		return stripeError(http.StatusBadRequest, "invalid_request_error", "one line item with a positive quantity")
	}
	expiresAt, _ := strconv.ParseInt(form.Get("expires_at"), 10, 64)
	s := &session{id: f.id("cs"), customer: form.Get("customer"), status: "open", paymentStatus: "unpaid",
		priceID: priceID, quantity: quantity, successURL: form.Get("success_url"), cancelURL: form.Get("cancel_url"),
		clientReference: form.Get("client_reference_id"), expiresAt: expiresAt, created: f.now().Unix(),
		metadata: bracketMap(form, "metadata")}
	f.sessions[s.id] = s
	return ok(f.sessionJSON(s))
}

// -- payments ---------------------------------------------------------------

// Pay completes a hosted Checkout with outcome, as a buyer on the page would.
func (f *Fake) Pay(sessionID string, outcome Outcome) error {
	f.mu.Lock()
	events, err := f.pay(sessionID, outcome)
	f.mu.Unlock()
	if err != nil {
		return err
	}
	f.publish(events)
	return nil
}

func (f *Fake) pay(sessionID string, outcome Outcome) ([]Event, error) {
	s, found := f.sessions[sessionID]
	if !found {
		return nil, fmt.Errorf("stripefake: no checkout session %s", sessionID)
	}
	if s.status != "open" {
		return nil, fmt.Errorf("stripefake: checkout session %s is %s", sessionID, s.status)
	}
	if outcome == Declined {
		s.declined = true
		return nil, nil
	}
	now := f.now()
	sub := &subscription{id: f.id("sub"), customer: s.customer, priceID: s.priceID, quantity: s.quantity,
		created: now.Unix(), periodStart: now.Unix(), metadata: s.metadata}
	if s.priceID == f.opts.PriceAnnual {
		sub.periodEnd = now.AddDate(1, 0, 0).Unix()
	} else {
		sub.periodEnd = now.AddDate(0, 1, 0).Unix()
	}
	if f.opts.ShortPeriodSeconds > 0 {
		sub.periodEnd = now.Unix() + f.opts.ShortPeriodSeconds
	}
	unit := int64(100)
	if s.priceID == f.opts.PriceAnnual {
		unit = 1000
	}
	inv := &invoice{id: f.id("in"), customer: s.customer, subscription: sub.id, amount: unit * s.quantity, amountDue: unit * s.quantity, created: now.Unix()}
	sub.latestInvoice = inv.id
	f.subscriptions[sub.id] = sub
	f.invoices[inv.id] = inv
	s.status, s.subscription = "complete", sub.id
	var events []Event
	if outcome == Processing {
		sub.status, inv.status, s.paymentStatus = "incomplete", "open", "unpaid"
		events = append(events, f.event("customer.subscription.created", f.subscriptionJSON(sub)),
			f.event("invoice.created", f.invoiceJSON(inv)),
			f.event("checkout.session.completed", f.sessionJSON(s)))
		return events, nil
	}
	sub.status, inv.status, s.paymentStatus = "active", "paid", "paid"
	events = append(events, f.event("customer.subscription.created", f.subscriptionJSON(sub)),
		f.event("invoice.paid", f.invoiceJSON(inv)),
		f.event("checkout.session.completed", f.sessionJSON(s)))
	return events, nil
}

// Settle resolves an incomplete Subscription's first invoice: paid makes it
// active, anything else expires it unpaid.
func (f *Fake) Settle(subscriptionID string, paid bool) error {
	f.mu.Lock()
	sub, found := f.subscriptions[subscriptionID]
	if !found || sub.status != "incomplete" {
		f.mu.Unlock()
		return fmt.Errorf("stripefake: subscription %s is not incomplete", subscriptionID)
	}
	inv := f.invoices[sub.latestInvoice]
	var events []Event
	if paid {
		sub.status, inv.status = "active", "paid"
		events = append(events, f.event("invoice.paid", f.invoiceJSON(inv)))
	} else {
		sub.status, inv.status = "incomplete_expired", "void"
		events = append(events, f.event("invoice.payment_failed", f.invoiceJSON(inv)))
	}
	events = append(events, f.event("customer.subscription.updated", f.subscriptionJSON(sub)))
	f.mu.Unlock()
	f.publish(events)
	return nil
}

// OpenInvoice simulates a renewal invoice awaiting payment even while the
// Subscription still reports active.
func (f *Fake) OpenInvoice(subscriptionID string) error {
	f.mu.Lock()
	sub, ok := f.subscriptions[subscriptionID]
	if !ok {
		f.mu.Unlock()
		return fmt.Errorf("stripefake: no subscription %s", subscriptionID)
	}
	inv := f.renew(sub)
	event := f.event("invoice.created", f.invoiceJSON(inv))
	f.mu.Unlock()
	f.publish([]Event{event})
	return nil
}

// FailRenewal declines the Subscription's renewal invoice: the one a
// scheduled phase already opened at the period boundary, or else a new one
// for the next period. The Subscription is past_due while Stripe keeps the
// invoice open for retries.
func (f *Fake) FailRenewal(subscriptionID string) error {
	f.mu.Lock()
	sub, ok := f.subscriptions[subscriptionID]
	if !ok || sub.status != "active" {
		f.mu.Unlock()
		return fmt.Errorf("stripefake: subscription %s is not active", subscriptionID)
	}
	inv := f.invoices[sub.latestInvoice]
	if inv == nil || inv.status != "open" || sub.pendingQuantity != 0 {
		inv = f.renew(sub)
	}
	sub.status = "past_due"
	events := []Event{f.event("invoice.created", f.invoiceJSON(inv)),
		f.event("invoice.payment_failed", f.invoiceJSON(inv)),
		f.event("customer.subscription.updated", f.subscriptionJSON(sub))}
	f.mu.Unlock()
	f.publish(events)
	return nil
}

// RetryInvoice is one more failed collection attempt on a past_due
// Subscription's open invoice. Nothing in Stripe changes but the event.
func (f *Fake) RetryInvoice(subscriptionID string) error {
	f.mu.Lock()
	sub, ok := f.subscriptions[subscriptionID]
	if !ok || sub.status != "past_due" || f.invoices[sub.latestInvoice] == nil || f.invoices[sub.latestInvoice].status != "open" {
		f.mu.Unlock()
		return fmt.Errorf("stripefake: subscription %s has no failed renewal", subscriptionID)
	}
	events := []Event{f.event("invoice.payment_failed", f.invoiceJSON(f.invoices[sub.latestInvoice]))}
	f.mu.Unlock()
	f.publish(events)
	return nil
}

// renew starts the Subscription's next period with an open invoice for it.
func (f *Fake) renew(sub *subscription) *invoice {
	if sub.scheduledQuantity > 0 && sub.scheduledAt == sub.periodEnd {
		sub.quantity = sub.scheduledQuantity
		sub.priceID = sub.scheduledPriceID
		sub.scheduledQuantity = 0
		sub.scheduleID = ""
	}
	sub.periodStart = sub.periodEnd
	period := time.Unix(sub.periodEnd, 0)
	if sub.priceID == f.opts.PriceAnnual {
		sub.periodEnd = period.AddDate(1, 0, 0).Unix()
	} else {
		sub.periodEnd = period.AddDate(0, 1, 0).Unix()
	}
	unit := int64(100)
	if sub.priceID == f.opts.PriceAnnual {
		unit = 1000
	}
	amount := unit * sub.quantity
	inv := &invoice{id: f.id("in"), customer: sub.customer, subscription: sub.id, status: "open", amount: amount, amountDue: amount + f.customers[sub.customer].balance, created: f.now().Unix()}
	f.invoices[inv.id] = inv
	sub.latestInvoice = inv.id
	return inv
}

// PayInvoice settles the latest invoice. A past_due Subscription becomes
// active again, as when the customer pays an overdue renewal.
func (f *Fake) PayInvoice(subscriptionID string) error {
	f.mu.Lock()
	sub, ok := f.subscriptions[subscriptionID]
	if !ok {
		f.mu.Unlock()
		return fmt.Errorf("stripefake: no subscription %s", subscriptionID)
	}
	invoice := f.invoices[sub.latestInvoice]
	if invoice == nil {
		f.mu.Unlock()
		return fmt.Errorf("stripefake: no open renewal invoice")
	}
	invoice.status = "paid"
	f.customers[sub.customer].balance = 0
	events := []Event{f.event("invoice.paid", f.invoiceJSON(invoice))}
	if sub.status == "past_due" || sub.status == "unpaid" {
		sub.status = "active"
		events = append(events, f.event("customer.subscription.updated", f.subscriptionJSON(sub)))
	}
	f.mu.Unlock()
	f.publish(events)
	return nil
}

// Cancel ends a Subscription now, as the Dashboard would.
func (f *Fake) Cancel(subscriptionID string) error {
	f.mu.Lock()
	sub, found := f.subscriptions[subscriptionID]
	if !found {
		f.mu.Unlock()
		return fmt.Errorf("stripefake: no subscription %s", subscriptionID)
	}
	sub.status = "canceled"
	events := []Event{f.event("customer.subscription.deleted", f.subscriptionJSON(sub))}
	f.mu.Unlock()
	f.publish(events)
	return nil
}

// Expire expires an open Checkout Session, as Stripe does at expires_at.
func (f *Fake) Expire(sessionID string) error {
	f.mu.Lock()
	s, found := f.sessions[sessionID]
	if !found || s.status != "open" {
		f.mu.Unlock()
		return fmt.Errorf("stripefake: checkout session %s is not open", sessionID)
	}
	s.status = "expired"
	events := []Event{f.event("checkout.session.expired", f.sessionJSON(s))}
	f.mu.Unlock()
	f.publish(events)
	return nil
}

// Refund records a manual Dashboard refund of the Customer's latest charge.
func (f *Fake) Refund(customerID string) {
	f.mu.Lock()
	events := []Event{f.event("charge.refunded", map[string]any{"id": f.id("ch"), "object": "charge",
		"customer": customerID, "refunded": true})}
	f.mu.Unlock()
	f.publish(events)
}

// FailNext makes the next n requests to an operation ("POST /v1/checkout/sessions")
// answer 500.
func (f *Fake) FailNext(operation string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext[operation] = n
}

// -- events -----------------------------------------------------------------

func (f *Fake) event(eventType string, object any) Event {
	id := f.id("evt")
	payload, err := json.Marshal(map[string]any{
		"id": id, "object": "event", "api_version": stripe.APIVersion, "created": f.now().Unix(),
		"type": eventType, "livemode": false, "pending_webhooks": 1,
		"data":    map[string]any{"object": object},
		"request": map[string]any{"id": nil, "idempotency_key": nil},
	})
	if err != nil {
		panic(err)
	}
	return Event{ID: id, Type: eventType, Payload: payload}
}

func (f *Fake) publish(events []Event) {
	if len(events) == 0 {
		return
	}
	f.mu.Lock()
	f.events = append(f.events, events...)
	if f.hold || f.opts.WebhookURL == "" {
		f.held = append(f.held, events...)
		f.mu.Unlock()
		return
	}
	f.mu.Unlock()
	for _, e := range events {
		f.deliver(e)
	}
}

// Sign returns the Stripe-Signature header for payload under secret.
func Sign(secret string, payload []byte, at time.Time) string {
	return fmt.Sprintf("t=%d,v1=%s", at.Unix(), hex.EncodeToString(webhook.ComputeSignature(at, payload, secret)))
}

func (f *Fake) deliver(e Event) {
	f.mu.Lock()
	target, client, secret := f.opts.WebhookURL, f.opts.WebhookClient, f.opts.WebhookSecret
	f.mu.Unlock()
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(e.Payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Stripe-Signature", Sign(secret, e.Payload, time.Now()))
	status := 0
	if resp, err := client.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		status = resp.StatusCode
	}
	f.mu.Lock()
	f.delivered = append(f.delivered, DeliveryResult{EventID: e.ID, Status: status})
	f.mu.Unlock()
}

// Hold stops delivering events until Release or Drop; held events keep
// their order.
func (f *Fake) Hold(hold bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hold = hold
}

// Release delivers held events: reversed when reverse, each twice when
// duplicate. Held events that a later Hold(false) did not release stay
// held until this call.
func (f *Fake) Release(reverse, duplicate bool) []DeliveryResult {
	f.mu.Lock()
	events := f.held
	f.held = nil
	start := len(f.delivered)
	f.mu.Unlock()
	if reverse {
		for i, j := 0, len(events)-1; i < j; i, j = i+1, j-1 {
			events[i], events[j] = events[j], events[i]
		}
	}
	for _, e := range events {
		f.deliver(e)
		if duplicate {
			f.deliver(e)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]DeliveryResult(nil), f.delivered[start:]...)
}

// Drop discards held events, as if Stripe never delivered them.
func (f *Fake) Drop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held = nil
}

// Events lists every event generated so far, delivered or not.
func (f *Fake) Events() []Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Event(nil), f.events...)
}

// Deliveries lists the app's answer to every delivered event.
func (f *Fake) Deliveries() []DeliveryResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]DeliveryResult(nil), f.delivered...)
}

// Requests lists every API request received.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Request(nil), f.requests...)
}

// State is a snapshot for assertions.
type State struct {
	Customers     []CustomerState     `json:"customers"`
	Invoices      []InvoiceState      `json:"invoices"`
	Sessions      []SessionState      `json:"sessions"`
	Subscriptions []SubscriptionState `json:"subscriptions"`
	Portals       []PortalState       `json:"portals"`
}

type InvoiceState struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Amount    int64  `json:"amount"`
	AmountDue int64  `json:"amount_due"`
}

type CustomerState struct {
	ID       string            `json:"id"`
	Metadata map[string]string `json:"metadata"`
	Balance  int64             `json:"balance"`
}

type SessionState struct {
	ID           string `json:"id"`
	Customer     string `json:"customer"`
	Status       string `json:"status"`
	Subscription string `json:"subscription"`
	PriceID      string `json:"price_id"`
	Quantity     int64  `json:"quantity"`
	URL          string `json:"url"`
}

type SubscriptionState struct {
	ID       string `json:"id"`
	Customer string `json:"customer"`
	Status   string `json:"status"`
	PriceID  string `json:"price_id"`
	Quantity int64  `json:"quantity"`
}

type PortalState struct {
	ID       string          `json:"id"`
	Customer string          `json:"customer"`
	Features map[string]bool `json:"features"`
}

// Snapshot reports the fake's objects.
func (f *Fake) Snapshot() State {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endDueSubscriptions()
	var st State
	for _, c := range f.customers {
		st.Customers = append(st.Customers, CustomerState{ID: c.id, Metadata: c.metadata, Balance: c.balance})
	}
	sort.Slice(st.Customers, func(i, j int) bool { return st.Customers[i].ID < st.Customers[j].ID })
	for _, s := range f.sortedSessions() {
		st.Sessions = append(st.Sessions, SessionState{ID: s.id, Customer: s.customer, Status: s.status,
			Subscription: s.subscription, PriceID: s.priceID, Quantity: s.quantity, URL: f.opts.PublicURL + "/checkout/" + s.id})
	}
	for _, s := range f.sortedSubscriptions() {
		st.Subscriptions = append(st.Subscriptions, SubscriptionState{ID: s.id, Customer: s.customer, Status: s.status,
			PriceID: s.priceID, Quantity: s.quantity})
	}
	for _, inv := range f.invoices {
		st.Invoices = append(st.Invoices, InvoiceState{ID: inv.id, Status: inv.status, Amount: inv.amount, AmountDue: inv.amountDue})
	}
	sort.Slice(st.Invoices, func(i, j int) bool { return st.Invoices[i].ID < st.Invoices[j].ID })
	for _, p := range f.portals {
		features := map[string]bool{}
		for _, c := range f.portalConfigs {
			if c.id == p.configuration {
				features = c.features
			}
		}
		st.Portals = append(st.Portals, PortalState{ID: p.id, Customer: p.customer, Features: features})
	}
	return st
}

func (f *Fake) sortedSessions() []*session {
	out := make([]*session, 0, len(f.sessions))
	for _, s := range f.sessions {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return seqOf(out[i].id) < seqOf(out[j].id) })
	return out
}

func (f *Fake) sortedSubscriptions() []*subscription {
	out := make([]*subscription, 0, len(f.subscriptions))
	for _, s := range f.subscriptions {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return seqOf(out[i].id) < seqOf(out[j].id) })
	return out
}

// seqOf recovers creation order from an id's sequence number.
func seqOf(id string) int {
	_, rest, _ := strings.Cut(id, "_test_")
	n := 0
	for _, r := range rest {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// -- JSON -------------------------------------------------------------------

func (f *Fake) customerJSON(c *customer) map[string]any {
	return map[string]any{"id": c.id, "object": "customer", "created": c.created, "metadata": c.metadata, "livemode": false}
}

func (f *Fake) sessionJSON(s *session) map[string]any {
	var sub any
	if s.subscription != "" {
		sub = s.subscription
	}
	return map[string]any{"id": s.id, "object": "checkout.session", "mode": "subscription", "status": s.status,
		"payment_status": s.paymentStatus, "customer": s.customer, "subscription": sub,
		"client_reference_id": s.clientReference, "metadata": s.metadata, "expires_at": s.expiresAt,
		"created": s.created, "success_url": s.successURL, "cancel_url": s.cancelURL,
		"url": f.opts.PublicURL + "/checkout/" + s.id, "livemode": false}
}

func (f *Fake) subscriptionJSON(s *subscription) map[string]any {
	price, _, _ := f.price(s.priceID)
	_ = price
	interval := "month"
	if s.priceID == f.opts.PriceAnnual {
		interval = "year"
	}
	item := map[string]any{"id": "si_" + strings.TrimPrefix(s.id, "sub_"), "object": "subscription_item",
		"quantity": s.quantity, "subscription": s.id, "current_period_start": s.periodStart,
		"current_period_end": s.periodEnd, "created": s.created,
		"price": map[string]any{"id": s.priceID, "object": "price", "active": true, "currency": "usd",
			"recurring": map[string]any{"interval": interval, "interval_count": 1}}}
	var pending any
	if s.pendingQuantity > 0 {
		pending = map[string]any{"subscription_items": []any{map[string]any{"id": item["id"], "quantity": s.pendingQuantity}}}
	}
	return map[string]any{"id": s.id, "object": "subscription", "status": s.status, "customer": s.customer, "cancel_at_period_end": s.cancelAtPeriodEnd,
		"created": s.created, "latest_invoice": s.latestInvoice, "metadata": s.metadata, "livemode": false,
		"pending_update": pending, "schedule": s.scheduleID,
		"items": list("/v1/subscription_items?subscription="+s.id, []any{item})}
}

func (f *Fake) proration(s *subscription, quantity, date int64) int64 {
	unit := int64(100)
	if s.priceID == f.opts.PriceAnnual {
		unit = 1000
	}
	length := s.periodEnd - s.periodStart
	remaining := s.periodEnd - date
	if remaining < 0 {
		remaining = 0
	}
	if length <= 0 {
		return 0
	}
	return ((quantity-s.quantity)*unit*remaining + length/2) / length
}

// SettleUpgrade settles or voids the pending proration invoice.
func (f *Fake) SettleUpgrade(subscriptionID string, paid bool) error {
	f.mu.Lock()
	s, ok := f.subscriptions[subscriptionID]
	if !ok || s.pendingQuantity == 0 {
		f.mu.Unlock()
		return fmt.Errorf("stripefake: no pending increase on %s", subscriptionID)
	}
	inv := f.invoices[s.latestInvoice]
	if paid {
		inv.status = "paid"
		s.quantity = s.pendingQuantity
	} else {
		inv.status = "void"
	}
	s.pendingQuantity = 0
	events := []Event{f.event("customer.subscription.updated", f.subscriptionJSON(s))}
	if paid {
		events = append(events, f.event("invoice.paid", f.invoiceJSON(inv)))
	} else {
		events = append(events, f.event("invoice.payment_failed", f.invoiceJSON(inv)))
	}
	f.mu.Unlock()
	f.publish(events)
	return nil
}

// NearPeriodEnd makes the next proration positive but too small to charge.
func (f *Fake) NearPeriodEnd(subscriptionID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.subscriptions[subscriptionID]
	if !ok {
		return fmt.Errorf("stripefake: no subscription %s", subscriptionID)
	}
	at := f.now()
	f.now = func() time.Time { return at }
	length := s.periodEnd - s.periodStart
	remaining := int64(3 * 24 * 60 * 60)
	if s.priceID == f.opts.PriceAnnual {
		remaining = 7 * 24 * 60 * 60
	}
	s.periodEnd = at.Unix() + remaining
	s.periodStart = s.periodEnd - length
	return nil
}

func (f *Fake) invoiceJSON(i *invoice) map[string]any {
	return map[string]any{"id": i.id, "object": "invoice", "customer": i.customer, "status": i.status,
		"created":    i.created,
		"amount_due": i.amountDue, "currency": "usd", "livemode": false,
		"parent": map[string]any{"type": "subscription_details",
			"subscription_details": map[string]any{"subscription": i.subscription}}}
}

func (f *Fake) portalConfigJSON(c *portalConfig) map[string]any {
	features := map[string]any{}
	for name, enabled := range c.features {
		features[name] = map[string]any{"enabled": enabled}
	}
	return map[string]any{"id": c.id, "object": "billing_portal.configuration", "active": true,
		"metadata": c.metadata, "features": features}
}

func list(u string, data []any) map[string]any {
	if data == nil {
		data = []any{}
	}
	return map[string]any{"object": "list", "url": u, "has_more": false, "data": data}
}

func ok(v any) (int, []byte, []Event) {
	body, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return http.StatusOK, body, nil
}

func withEvents(status int, body []byte, _ []Event) func(...Event) (int, []byte, []Event) {
	return func(events ...Event) (int, []byte, []Event) { return status, body, events }
}

func notFound(what string) (int, []byte, []Event) {
	return stripeError(http.StatusNotFound, "invalid_request_error", "No such "+what)
}

func stripeError(status int, kind, message string) (int, []byte, []Event) {
	body, _ := json.Marshal(map[string]any{"error": map[string]any{"type": kind, "message": message}})
	return status, body, nil
}

func writeStripeError(w http.ResponseWriter, status int, kind, message string) {
	_, body, _ := stripeError(status, kind, message)
	writeRaw(w, status, body)
}

func writeRaw(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func cloneForm(v url.Values) map[string][]string {
	out := make(map[string][]string, len(v))
	for k, vs := range v {
		out[k] = append([]string(nil), vs...)
	}
	return out
}

// bracketMap reads prefix[key]=value members into a map.
func bracketMap(form url.Values, prefix string) map[string]string {
	out := map[string]string{}
	for k, vs := range form {
		if strings.HasPrefix(k, prefix+"[") && strings.HasSuffix(k, "]") && len(vs) > 0 {
			inner := strings.TrimSuffix(strings.TrimPrefix(k, prefix+"["), "]")
			if !strings.Contains(inner, "[") {
				out[inner] = vs[0]
			}
		}
	}
	return out
}

// -- hosted pages -----------------------------------------------------------

func (f *Fake) serveCheckoutPage(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	s, found := f.sessions[r.PathValue("id")]
	var copySession session
	if found {
		copySession = *s
	}
	f.mu.Unlock()
	if !found {
		http.NotFound(w, r)
		return
	}
	s = &copySession
	unit := int64(100)
	per := "month"
	if s.priceID == f.opts.PriceAnnual {
		unit, per = 1000, "year"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Fake Stripe Checkout</title></head><body><main>
<h1>Fake Stripe Checkout</h1>
<p>Subscribe: quantity %d at $%d.%02d per unit per %s.</p>`, s.quantity, unit/100, unit%100, per)
	switch {
	case s.status != "open":
		fmt.Fprintf(w, `<p role="status">This Checkout Session is %s.</p>`, html.EscapeString(s.status))
	default:
		if s.declined {
			fmt.Fprint(w, `<p role="alert">Your card was declined.</p>`)
		}
		for _, action := range []struct{ outcome, label string }{
			{"paid", "Pay"}, {"processing", "Pay with a delayed bank payment"}, {"declined", "Pay with a declined card"},
		} {
			fmt.Fprintf(w, `<form method="post" action="/checkout/%s/%s"><button type="submit">%s</button></form>`,
				html.EscapeString(s.id), action.outcome, action.label)
		}
		fmt.Fprintf(w, `<p><a href="%s">Back</a></p>`, html.EscapeString(s.cancelURL))
	}
	fmt.Fprint(w, `</main></body></html>`)
}

func (f *Fake) serveCheckoutAction(w http.ResponseWriter, r *http.Request) {
	id, outcome := r.PathValue("id"), Outcome(r.PathValue("outcome"))
	if outcome != Paid && outcome != Processing && outcome != Declined {
		http.NotFound(w, r)
		return
	}
	if err := f.Pay(id, outcome); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	f.mu.Lock()
	successURL := f.sessions[id].successURL
	f.mu.Unlock()
	if outcome == Declined {
		http.Redirect(w, r, "/checkout/"+id, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, successURL, http.StatusSeeOther)
}

func (f *Fake) servePortalPage(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	p, found := f.portals[r.PathValue("id")]
	f.mu.Unlock()
	if !found {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Fake Stripe portal</title></head><body><main>
<h1>Payment details and invoices</h1><p><a href="%s">Return</a></p></main></body></html>`, html.EscapeString(p.returnURL))
}

func (f *Fake) scheduleSubscription(id string) *subscription {
	for _, sub := range f.subscriptions {
		if sub.scheduleID == id {
			return sub
		}
	}
	return nil
}

// Ending a Subscription cancels its schedule, which Stripe then refuses to
// change.
func ended(sub *subscription) bool {
	return sub.status == "canceled" || sub.status == "incomplete_expired"
}

func canceledSchedule(action string) (int, []byte, []Event) {
	return stripeError(http.StatusBadRequest, "invalid_request_error", "You cannot "+action+" a subscription schedule that is currently in the `canceled` status.")
}

func (f *Fake) scheduleJSON(sub *subscription) map[string]any {
	phases := []any{map[string]any{"start_date": sub.periodStart, "end_date": sub.periodEnd, "items": []any{map[string]any{"price": sub.priceID, "quantity": sub.quantity}}}}
	if sub.scheduledQuantity > 0 {
		phases = append(phases, map[string]any{"start_date": sub.scheduledAt, "items": []any{map[string]any{"price": sub.scheduledPriceID, "quantity": sub.scheduledQuantity}}})
	}
	status := "active"
	if ended(sub) {
		status = "canceled"
	}
	return map[string]any{"id": sub.scheduleID, "object": "subscription_schedule", "status": status, "subscription": sub.id, "current_phase": map[string]any{"start_date": sub.periodStart, "end_date": sub.periodEnd}, "phases": phases, "end_behavior": "release"}
}
