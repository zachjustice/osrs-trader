package billing

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/stripe/stripe-go/v86"
	"github.com/stripe/stripe-go/v86/webhook"

	"github.com/zachjustice/quality-flipping-algorithm/internal/tlsprobe"
)

// Client is the Stripe API as the app uses it, through the official SDK.
// Every request that creates something carries an idempotency key derived
// from the app's own identifiers, so a retried request cannot create a second
// Customer or Checkout Session.
type Client struct {
	sc     *stripe.Client
	cfg    Config
	portal portalConfiguration
}

// accountMetadataKey carries the Account's opaque identifier on every
// Customer, Checkout Session and Subscription the app creates. The journal's
// Customer mapping, never an email address, names the Account.
const accountMetadataKey = "flip_account"

// portalMetadataKey marks the Customer Portal configuration the app manages.
// Its value names the feature set, so a change to the features gets a new
// configuration instead of reusing one with old settings.
const (
	portalMetadataKey   = "flip_portal"
	portalMetadataValue = "payment-details-v1"
)

// NewClient builds a Client. apiBase is empty in production; tests point it
// at a fake Stripe API (the FLIP_STRIPE_API_BASE seam).
func NewClient(cfg Config, apiBase string) *Client {
	config := &stripe.BackendConfig{
		HTTPClient:    &http.Client{Timeout: 30 * time.Second},
		LeveledLogger: &stripe.LeveledLogger{Level: stripe.LevelError},
	}
	if apiBase != "" {
		config.URL = stripe.String(apiBase)
		config.MaxNetworkRetries = stripe.Int64(0)
		config.LeveledLogger = &stripe.LeveledLogger{Level: stripe.LevelNull}
	}
	backend := stripe.GetBackendWithConfig(stripe.APIBackend, config)
	backends := &stripe.Backends{API: backend, Connect: backend, Uploads: backend, MeterEvents: backend}
	return &Client{sc: stripe.NewClient(cfg.SecretKey, stripe.WithBackends(backends)), cfg: cfg}
}

// ValidateAPIBase accepts the local fake endpoint NewClient can use in a
// test-key deployment. Stripe's API base is otherwise fixed, so permitting a
// non-loopback endpoint here could send test credentials to an arbitrary host.
func ValidateAPIBase(cfg Config, apiBase string) error {
	if apiBase == "" {
		return nil
	}
	u, err := url.Parse(apiBase)
	if err != nil || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") ||
		(u.Scheme != "http" && u.Scheme != "https") || !strings.HasPrefix(cfg.SecretKey, "sk_test") {
		return fmt.Errorf("FLIP_STRIPE_API_BASE is only available with a test key and a loopback fake")
	}
	return nil
}

// TLSProbeTarget is the API connection NewClient makes: the configured local
// fake endpoint when one is validated, otherwise stripe-go's API host. The
// bool reports whether that connection uses TLS. The probe only handshakes, so
// the secret key is never sent.
func TLSProbeTarget(cfg Config, apiBase string) (target tlsprobe.Target, tlsEnabled bool, err error) {
	if err := ValidateAPIBase(cfg, apiBase); err != nil {
		return tlsprobe.Target{}, false, err
	}
	if apiBase == "" {
		host := strings.TrimPrefix(stripe.APIURL, "https://")
		return tlsprobe.Target{Name: "stripe", Addr: net.JoinHostPort(host, "443"), ServerName: host, Mode: tlsprobe.HTTPS}, true, nil
	}
	u, _ := url.Parse(apiBase) // ValidateAPIBase parsed and accepted it above.
	if u.Scheme == "http" {
		return tlsprobe.Target{}, false, nil
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	host := u.Hostname()
	return tlsprobe.Target{Name: "stripe", Addr: net.JoinHostPort(host, port), ServerName: host, Mode: tlsprobe.HTTPS}, true, nil
}

// Prices is the configured pair.
func (c *Client) Prices() Prices { return c.cfg.Prices }

// ErrPriceMismatch reports a configured Price that does not charge what the
// plan says, so nothing is sold until the deployment is corrected.
var ErrPriceMismatch = errors.New("billing: a configured Stripe Price does not match the price list")

// VerifyPrice checks that interval's configured Price is active, recurring
// on that interval and charges UnitAmountCents in Currency per unit.
func (c *Client) VerifyPrice(ctx context.Context, interval Interval) error {
	price, err := c.sc.V1Prices.Retrieve(ctx, c.cfg.Prices.ID(interval), nil)
	if err != nil {
		return fmt.Errorf("billing: read price: %w", err)
	}
	want := stripe.PriceRecurringIntervalMonth
	if interval == Annual {
		want = stripe.PriceRecurringIntervalYear
	}
	if !price.Active || price.Product == nil || price.Product.ID != c.cfg.ProductID || price.Recurring == nil || price.Recurring.Interval != want || price.Recurring.IntervalCount != 1 ||
		string(price.Currency) != Currency || price.UnitAmount != UnitAmountCents(interval) {
		return ErrPriceMismatch
	}
	return nil
}

// CreateCustomer creates the Account's Stripe Customer. The idempotency key
// is the Account's, so concurrent first purchases get one Customer.
func (c *Client) CreateCustomer(ctx context.Context, accountRef string) (string, error) {
	params := &stripe.CustomerCreateParams{Metadata: map[string]string{accountMetadataKey: accountRef}}
	params.SetIdempotencyKey("flip-customer-" + accountRef)
	customer, err := c.sc.V1Customers.Create(ctx, params)
	if err != nil {
		return "", fmt.Errorf("billing: create customer: %w", err)
	}
	return customer.ID, nil
}

// FindCustomer resolves an Account's Customer when Stripe creation completed
// but the journal write did not. This is only used for an open purchase gap.
func (c *Client) FindCustomer(ctx context.Context, accountRef string) (string, error) {
	params := &stripe.CustomerListParams{}
	params.Limit = stripe.Int64(100)
	for customer, err := range c.sc.V1Customers.List(ctx, params).All(ctx) {
		if err != nil {
			return "", fmt.Errorf("billing: list customers: %w", err)
		}
		if customer.Metadata[accountMetadataKey] == accountRef {
			return customer.ID, nil
		}
	}
	return "", nil
}

// CheckoutRequest is one purchase's hosted Checkout.
type CheckoutRequest struct {
	AccountRef string
	PurchaseID string
	CustomerID string
	Plan       Plan
	SuccessURL string
	CancelURL  string
	ExpiresAt  time.Time
}

// Checkout is a created Checkout Session.
type Checkout struct {
	ID  string
	URL string
}

// CreateCheckout creates a subscription-mode Checkout Session for one
// purchase, idempotent on the purchase's identity.
func (c *Client) CreateCheckout(ctx context.Context, req CheckoutRequest) (Checkout, error) {
	metadata := map[string]string{accountMetadataKey: req.AccountRef, "flip_purchase": req.PurchaseID}
	params := &stripe.CheckoutSessionCreateParams{
		Mode:              stripe.String(string(stripe.CheckoutSessionModeSubscription)),
		Customer:          stripe.String(req.CustomerID),
		ClientReferenceID: stripe.String(req.AccountRef),
		SuccessURL:        stripe.String(req.SuccessURL),
		CancelURL:         stripe.String(req.CancelURL),
		ExpiresAt:         stripe.Int64(req.ExpiresAt.Unix()),
		LineItems: []*stripe.CheckoutSessionCreateLineItemParams{{
			Price:    stripe.String(c.cfg.Prices.ID(req.Plan.Interval)),
			Quantity: stripe.Int64(req.Plan.Quantity()),
		}},
		Metadata:         metadata,
		SubscriptionData: &stripe.CheckoutSessionCreateSubscriptionDataParams{Metadata: metadata},
	}
	params.SetIdempotencyKey("flip-checkout-" + req.PurchaseID)
	session, err := c.sc.V1CheckoutSessions.Create(ctx, params)
	if err != nil {
		return Checkout{}, fmt.Errorf("billing: create checkout session: %w", err)
	}
	if session.ID == "" || session.URL == "" {
		return Checkout{}, errors.New("billing: checkout session without an id or url")
	}
	return Checkout{ID: session.ID, URL: session.URL}, nil
}

// FindCheckout recovers a Session whose creation reached Stripe before its
// identity reached the journal. The purchase metadata is the stable match.
func (c *Client) FindCheckout(ctx context.Context, customerID, purchaseID string) (Checkout, error) {
	params := &stripe.CheckoutSessionListParams{Customer: stripe.String(customerID)}
	params.Limit = stripe.Int64(100)
	for session, err := range c.sc.V1CheckoutSessions.List(ctx, params).All(ctx) {
		if err != nil {
			return Checkout{}, fmt.Errorf("billing: list checkout sessions: %w", err)
		}
		if session.Metadata["flip_purchase"] == purchaseID && session.Customer != nil && session.Customer.ID == customerID {
			return Checkout{ID: session.ID, URL: session.URL}, nil
		}
	}
	return Checkout{}, nil
}

// CheckoutOpen reads the current Session state before resuming a saved URL.
func (c *Client) CheckoutOpen(ctx context.Context, id string) (bool, error) {
	session, err := c.sc.V1CheckoutSessions.Retrieve(ctx, id, nil)
	if err != nil {
		return false, fmt.Errorf("billing: read checkout session: %w", err)
	}
	return string(session.Status) == "open", nil
}

// ErrCheckoutNotOpen reports that a Checkout Session could not be expired
// because it is no longer open: it completed, or expired already.
var ErrCheckoutNotOpen = errors.New("billing: checkout session is not open")

// ExpireOpenCheckouts expires every open Checkout Session of the Customer
// except keep, so at most one can still be paid. A Session that completed
// meanwhile is ErrCheckoutNotOpen, after the remaining Sessions are expired.
func (c *Client) ExpireOpenCheckouts(ctx context.Context, customerID, keep string) error {
	params := &stripe.CheckoutSessionListParams{Customer: stripe.String(customerID), Status: stripe.String("open")}
	params.Limit = stripe.Int64(100)
	var open []string
	for session, err := range c.sc.V1CheckoutSessions.List(ctx, params).All(ctx) {
		if err != nil {
			return fmt.Errorf("billing: list checkout sessions: %w", err)
		}
		if session.ID != keep {
			open = append(open, session.ID)
		}
	}
	var notOpen bool
	for _, id := range open {
		if err := c.ExpireCheckout(ctx, id); err != nil {
			if errors.Is(err, ErrCheckoutNotOpen) {
				notOpen = true
				continue
			}
			return err
		}
	}
	if notOpen {
		return ErrCheckoutNotOpen
	}
	return nil
}

// ExpireCheckout expires one Checkout Session; one that is no longer open is
// ErrCheckoutNotOpen.
func (c *Client) ExpireCheckout(ctx context.Context, id string) error {
	session, err := c.sc.V1CheckoutSessions.Expire(ctx, id, nil)
	if err != nil {
		var se *stripe.Error
		if errors.As(err, &se) && se.HTTPStatusCode == http.StatusBadRequest {
			current, readErr := c.sc.V1CheckoutSessions.Retrieve(ctx, id, nil)
			if readErr == nil && current.Status == stripe.CheckoutSessionStatusExpired {
				return nil
			}
			return ErrCheckoutNotOpen
		}
		return fmt.Errorf("billing: expire checkout session: %w", err)
	}
	if session.Status != stripe.CheckoutSessionStatusExpired {
		return ErrCheckoutNotOpen
	}
	return nil
}

// Observe reads the Customer's Subscriptions, named Checkout Sessions, and
// the invoices tied to pending increase intents.
func (c *Client) Observe(ctx context.Context, customerID string, sessionIDs, invoiceIDs []string) (Observation, error) {
	obs := Observation{Sessions: map[string]Session{}, Invoices: map[string]string{}}
	params := &stripe.SubscriptionListParams{Customer: stripe.String(customerID), Status: stripe.String("all")}
	params.Limit = stripe.Int64(100)
	for sub, err := range c.sc.V1Subscriptions.List(ctx, params).All(ctx) {
		if err != nil {
			return Observation{}, fmt.Errorf("billing: list subscriptions: %w", err)
		}
		current := subscriptionOf(sub)
		if sub.LatestInvoice != nil && sub.LatestInvoice.ID != "" {
			invoice, err := c.sc.V1Invoices.Retrieve(ctx, sub.LatestInvoice.ID, nil)
			if err != nil {
				return Observation{}, fmt.Errorf("billing: read latest invoice: %w", err)
			}
			current.LatestInvoiceStatus = string(invoice.Status)
			current.LatestInvoiceID = invoice.ID
			current.LatestInvoiceCreatedUnix = invoice.Created
		}
		obs.Subscriptions = append(obs.Subscriptions, current)
	}
	for _, id := range sessionIDs {
		session, err := c.sc.V1CheckoutSessions.Retrieve(ctx, id, nil)
		if err != nil {
			var se *stripe.Error
			if errors.As(err, &se) && se.HTTPStatusCode == http.StatusNotFound {
				obs.Sessions[id] = Session{ID: id, Status: "expired"}
				continue
			}
			return Observation{}, fmt.Errorf("billing: read checkout session: %w", err)
		}
		s := Session{ID: id, Status: string(session.Status)}
		if session.Subscription != nil {
			s.SubscriptionID = session.Subscription.ID
		}
		obs.Sessions[id] = s
	}
	for _, id := range invoiceIDs {
		invoice, err := c.sc.V1Invoices.Retrieve(ctx, id, nil)
		if err != nil {
			return Observation{}, fmt.Errorf("billing: read increase invoice: %w", err)
		}
		obs.Invoices[id] = string(invoice.Status)
	}
	return obs, nil
}

func subscriptionOf(sub *stripe.Subscription) Subscription {
	out := Subscription{ID: sub.ID, Status: string(sub.Status), CreatedUnix: sub.Created}
	if sub.Items != nil && len(sub.Items.Data) == 1 {
		item := sub.Items.Data[0]
		out.ItemID = item.ID
		out.Quantity = item.Quantity
		out.CurrentPeriodEndMs = item.CurrentPeriodEnd * 1000
		if item.Price != nil {
			out.PriceID = item.Price.ID
		}
	}
	out.PendingUpdate = sub.PendingUpdate != nil
	return out
}

// IncreaseQuote is the current-period increase cost and the date Stripe used.
type IncreaseQuote struct {
	AmountCents   int64
	ProrationDate int64
}

// PreviewIncrease asks Stripe to price the exact subscription-item quantity
// change within the current period.
func (c *Client) PreviewIncrease(ctx context.Context, subscriptionID string, quantity int64) (IncreaseQuote, error) {
	sub, err := c.sc.V1Subscriptions.Retrieve(ctx, subscriptionID, nil)
	if err != nil {
		return IncreaseQuote{}, fmt.Errorf("billing: read subscription: %w", err)
	}
	if sub.Items == nil || len(sub.Items.Data) != 1 {
		return IncreaseQuote{}, errors.New("billing: subscription has no single item")
	}
	date := time.Now().Unix()
	invoice, err := c.sc.V1Invoices.CreatePreview(ctx, &stripe.InvoiceCreatePreviewParams{
		Subscription: stripe.String(subscriptionID),
		SubscriptionDetails: &stripe.InvoiceCreatePreviewSubscriptionDetailsParams{
			Items:             []*stripe.InvoiceCreatePreviewSubscriptionDetailsItemParams{{ID: stripe.String(sub.Items.Data[0].ID), Quantity: stripe.Int64(quantity)}},
			ProrationBehavior: stripe.String("always_invoice"),
			ProrationDate:     stripe.Int64(date),
		},
	})
	if err != nil {
		return IncreaseQuote{}, fmt.Errorf("billing: preview increase: %w", err)
	}
	if invoice.Lines == nil || invoice.Lines.HasMore {
		return IncreaseQuote{}, errors.New("billing: incomplete proration preview")
	}
	var amount int64
	var found bool
	for _, line := range invoice.Lines.Data {
		if line.Parent == nil || line.Parent.SubscriptionItemDetails == nil || !line.Parent.SubscriptionItemDetails.Proration || line.Parent.SubscriptionItemDetails.SubscriptionItem != sub.Items.Data[0].ID {
			continue
		}
		found = true
		amount += line.Amount
		for _, credit := range line.PretaxCreditAmounts {
			amount -= credit.Amount
		}
		for _, tax := range line.Taxes {
			if tax.TaxBehavior == stripe.InvoiceLineItemTaxTaxBehaviorExclusive {
				amount += tax.Amount
			}
		}
	}
	if !found {
		return IncreaseQuote{}, errors.New("billing: preview has no increase proration")
	}
	amount += invoice.StartingBalance
	if amount < 0 {
		amount = 0
	}
	return IncreaseQuote{AmountCents: amount, ProrationDate: date}, nil
}

// Increase uses Stripe's pending update: the quantity remains unchanged until
// its invoice is paid, including a zero charge settled to customer balance.
func (c *Client) Increase(ctx context.Context, subscriptionID, increaseID string, quantity, prorationDate int64) (string, error) {
	sub, err := c.sc.V1Subscriptions.Retrieve(ctx, subscriptionID, nil)
	if err != nil {
		return "", fmt.Errorf("billing: read subscription: %w", err)
	}
	if sub.Items == nil || len(sub.Items.Data) != 1 {
		return "", errors.New("billing: subscription has no single item")
	}
	params := &stripe.SubscriptionUpdateParams{
		Items:             []*stripe.SubscriptionUpdateItemParams{{ID: stripe.String(sub.Items.Data[0].ID), Quantity: stripe.Int64(quantity)}},
		PaymentBehavior:   stripe.String("pending_if_incomplete"),
		ProrationBehavior: stripe.String("always_invoice"),
		ProrationDate:     stripe.Int64(prorationDate),
	}
	params.SetIdempotencyKey("flip-increase-" + increaseID)
	updated, err := c.sc.V1Subscriptions.Update(ctx, subscriptionID, params)
	if err != nil {
		return "", fmt.Errorf("billing: increase subscription: %w", err)
	}
	if updated.LatestInvoice == nil || updated.LatestInvoice.ID == "" {
		return "", errors.New("billing: increase has no invoice")
	}
	return updated.LatestInvoice.ID, nil
}

// IncreaseState checks whether a replay is still safe. A pending update with
// the target quantity identifies the increase invoice even if the journal
// write was interrupted; an applied quantity can be reconciled from Stripe.
// Ended reports a terminal Subscription, which can never take the increase.
type IncreaseState struct {
	Quantity, PendingQuantity, PeriodStart int64
	PendingInvoiceID                       string
	Ended                                  bool
}

func (c *Client) ReadIncreaseState(ctx context.Context, subscriptionID string) (IncreaseState, error) {
	sub, err := c.sc.V1Subscriptions.Retrieve(ctx, subscriptionID, nil)
	if err != nil {
		return IncreaseState{}, fmt.Errorf("billing: read subscription: %w", err)
	}
	if ended(string(sub.Status)) {
		return IncreaseState{Ended: true}, nil
	}
	if sub.Items == nil || len(sub.Items.Data) != 1 {
		return IncreaseState{}, errors.New("billing: subscription has no single item")
	}
	state := IncreaseState{Quantity: sub.Items.Data[0].Quantity, PeriodStart: sub.Items.Data[0].CurrentPeriodStart}
	if sub.PendingUpdate != nil {
		for _, item := range sub.PendingUpdate.SubscriptionItems {
			if item.ID == sub.Items.Data[0].ID {
				state.PendingQuantity = item.Quantity
			}
		}
		if sub.LatestInvoice != nil {
			state.PendingInvoiceID = sub.LatestInvoice.ID
		}
	}
	return state, nil
}

// InvalidIncreaseProrationDate is the permanent Stripe rejection observed
// when a stored date no longer belongs to the current billing period.
func InvalidIncreaseProrationDate(err error) bool {
	var se *stripe.Error
	return errors.As(err, &se) && se.Type == stripe.ErrorTypeInvalidRequest && se.Param == "proration_date"
}

// CancelCustomer stops every charge a deleted Account's Customer could
// still incur. Open Checkout Sessions are expired first, so none can start a
// Subscription after the listing below. Each live Subscription, including
// subscriptionID when the listing misses it, is canceled immediately without
// proration or refund. nil means Stripe confirmed nothing remains chargeable.
func (c *Client) CancelCustomer(ctx context.Context, customerID, subscriptionID string) error {
	if err := c.ExpireOpenCheckouts(ctx, customerID, ""); err != nil && !errors.Is(err, ErrCheckoutNotOpen) {
		return err
	}
	ids := map[string]bool{}
	if subscriptionID != "" {
		ids[subscriptionID] = true
	}
	params := &stripe.SubscriptionListParams{Customer: stripe.String(customerID), Status: stripe.String("all")}
	params.Limit = stripe.Int64(100)
	for sub, err := range c.sc.V1Subscriptions.List(ctx, params).All(ctx) {
		if err != nil {
			return fmt.Errorf("billing: list subscriptions: %w", err)
		}
		ids[sub.ID] = !ended(string(sub.Status))
	}
	for id, live := range ids {
		if live {
			if err := c.cancelSubscription(ctx, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// cancelSubscription is idempotent: a Subscription that is already ended
// counts as canceled.
func (c *Client) cancelSubscription(ctx context.Context, id string) error {
	_, err := c.sc.V1Subscriptions.Cancel(ctx, id, &stripe.SubscriptionCancelParams{Prorate: stripe.Bool(false), InvoiceNow: stripe.Bool(false)})
	if err == nil {
		return nil
	}
	current, readErr := c.sc.V1Subscriptions.Retrieve(ctx, id, nil)
	if readErr == nil && ended(string(current.Status)) {
		return nil
	}
	return fmt.Errorf("billing: cancel subscription: %w", err)
}

// SetRenewal changes only the end-of-period cancellation flag. The paid
// period and the current subscription item remain untouched.
func (c *Client) SetRenewal(ctx context.Context, subscriptionID string, renew bool, key string) error {
	params := &stripe.SubscriptionUpdateParams{CancelAtPeriodEnd: stripe.Bool(!renew)}
	params.SetIdempotencyKey("flip-renewal-" + key)
	_, err := c.sc.V1Subscriptions.Update(ctx, subscriptionID, params)
	if err != nil {
		return fmt.Errorf("billing: set renewal: %w", err)
	}
	return nil
}

func (c *Client) RenewalState(ctx context.Context, subscriptionID string) (bool, error) {
	sub, err := c.sc.V1Subscriptions.Retrieve(ctx, subscriptionID, nil)
	if err != nil {
		return false, fmt.Errorf("billing: read renewal: %w", err)
	}
	return !sub.CancelAtPeriodEnd, nil
}

// FutureState is the provider's next-period configuration. A schedule owns
// the price transition; cancellation remains the Subscription's end flag.
// Ended reports a terminal Subscription, which has no future to change.
type FutureState struct {
	Renew    bool
	Interval Interval
	Quantity int64
	Ended    bool
}

func (c *Client) FutureState(ctx context.Context, subscriptionID string) (FutureState, error) {
	sub, err := c.sc.V1Subscriptions.Retrieve(ctx, subscriptionID, nil)
	if err != nil {
		return FutureState{}, fmt.Errorf("billing: read future: %w", err)
	}
	if ended(string(sub.Status)) {
		return FutureState{Ended: true}, nil
	}
	if sub.Items == nil || len(sub.Items.Data) != 1 || sub.Items.Data[0].Price == nil {
		return FutureState{}, errors.New("billing: subscription has no single priced item")
	}
	item := sub.Items.Data[0]
	interval, ok := c.cfg.Prices.Interval(item.Price.ID)
	if !ok {
		return FutureState{}, ErrPriceMismatch
	}
	state := FutureState{Renew: !sub.CancelAtPeriodEnd, Interval: interval, Quantity: item.Quantity}
	if sub.Schedule != nil && sub.Schedule.ID != "" {
		schedule, err := c.sc.V1SubscriptionSchedules.Retrieve(ctx, sub.Schedule.ID, nil)
		if err != nil {
			return FutureState{}, fmt.Errorf("billing: read schedule: %w", err)
		}
		if schedule.Status == stripe.SubscriptionScheduleStatusActive && len(schedule.Phases) > 1 && len(schedule.Phases[1].Items) == 1 && schedule.Phases[1].Items[0].Price != nil {
			if next, ok := c.cfg.Prices.Interval(schedule.Phases[1].Items[0].Price.ID); ok {
				state.Interval, state.Quantity = next, schedule.Phases[1].Items[0].Quantity
			}
		}
	}
	return state, nil
}

// SetFuture keeps the current phase's price and quantity, then switches to
// the chosen recurring Price at the existing period boundary. The second
// phase lasts one period and releases the Subscription to renew normally.
func (c *Client) SetFuture(ctx context.Context, subscriptionID string, future FutureState, key string) error {
	sub, err := c.sc.V1Subscriptions.Retrieve(ctx, subscriptionID, nil)
	if err != nil {
		return fmt.Errorf("billing: read future subscription: %w", err)
	}
	if sub.Items == nil || len(sub.Items.Data) != 1 || sub.Items.Data[0].Price == nil {
		return errors.New("billing: subscription has no single priced item")
	}
	item := sub.Items.Data[0]
	current, ok := c.cfg.Prices.Interval(item.Price.ID)
	if !ok {
		return ErrPriceMismatch
	}
	if !future.Renew || future.Interval == current && future.Quantity == item.Quantity {
		if sub.Schedule != nil && sub.Schedule.ID != "" {
			if _, err := c.sc.V1SubscriptionSchedules.Release(ctx, sub.Schedule.ID, &stripe.SubscriptionScheduleReleaseParams{}); err != nil {
				return fmt.Errorf("billing: release schedule: %w", err)
			}
		}
		if sub.CancelAtPeriodEnd == future.Renew {
			return c.SetRenewal(ctx, subscriptionID, future.Renew, key)
		}
		return nil
	}
	if err := c.VerifyPrice(ctx, future.Interval); err != nil {
		return err
	}
	// Stripe rejects end-flag edits on a scheduled Subscription, and a schedule
	// created from a canceling one would inherit the cancellation.
	if sub.CancelAtPeriodEnd {
		if err := c.SetRenewal(ctx, subscriptionID, true, key); err != nil {
			return err
		}
	}
	var scheduleID string
	if sub.Schedule != nil {
		scheduleID = sub.Schedule.ID
	}
	if scheduleID == "" {
		params := &stripe.SubscriptionScheduleCreateParams{FromSubscription: stripe.String(subscriptionID)}
		params.SetIdempotencyKey("flip-future-create-" + key)
		schedule, err := c.sc.V1SubscriptionSchedules.Create(ctx, params)
		if err != nil {
			return fmt.Errorf("billing: create schedule: %w", err)
		}
		scheduleID = schedule.ID
	}
	period := "month"
	if future.Interval == Annual {
		period = "year"
	}
	params := &stripe.SubscriptionScheduleUpdateParams{
		EndBehavior:       stripe.String("release"),
		ProrationBehavior: stripe.String("none"),
		Phases: []*stripe.SubscriptionScheduleUpdatePhaseParams{
			{StartDate: stripe.Int64(item.CurrentPeriodStart), EndDate: stripe.Int64(item.CurrentPeriodEnd), Items: []*stripe.SubscriptionScheduleUpdatePhaseItemParams{{Price: stripe.String(item.Price.ID), Quantity: stripe.Int64(item.Quantity)}}},
			{Duration: &stripe.SubscriptionScheduleUpdatePhaseDurationParams{Interval: stripe.String(period), IntervalCount: stripe.Int64(1)}, Items: []*stripe.SubscriptionScheduleUpdatePhaseItemParams{{Price: stripe.String(c.cfg.Prices.ID(future.Interval)), Quantity: stripe.Int64(future.Quantity)}}, ProrationBehavior: stripe.String("none")},
		},
	}
	params.SetIdempotencyKey("flip-future-update-" + key)
	if _, err := c.sc.V1SubscriptionSchedules.Update(ctx, scheduleID, params); err != nil {
		return fmt.Errorf("billing: update schedule: %w", err)
	}
	return nil
}

// PortalURL opens a Customer Portal session limited to payment methods and
// invoices: the website owns capacity, interval and cancellation because the
// portal cannot name Characters.
func (c *Client) PortalURL(ctx context.Context, customerID, returnURL string) (string, error) {
	configuration, err := c.portal.id(ctx, c.sc)
	if err != nil {
		return "", err
	}
	session, err := c.sc.V1BillingPortalSessions.Create(ctx, &stripe.BillingPortalSessionCreateParams{
		Customer:      stripe.String(customerID),
		ReturnURL:     stripe.String(returnURL),
		Configuration: stripe.String(configuration),
	})
	if err != nil {
		return "", fmt.Errorf("billing: create portal session: %w", err)
	}
	return session.URL, nil
}

// portalConfiguration finds or creates the app's portal configuration once
// per process.
type portalConfiguration struct {
	mu  sync.Mutex
	got string
}

func (p *portalConfiguration) id(ctx context.Context, sc *stripe.Client) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.got != "" {
		return p.got, nil
	}
	params := &stripe.BillingPortalConfigurationListParams{Active: stripe.Bool(true)}
	params.Limit = stripe.Int64(100)
	for configuration, err := range sc.V1BillingPortalConfigurations.List(ctx, params).All(ctx) {
		if err != nil {
			return "", fmt.Errorf("billing: list portal configurations: %w", err)
		}
		if configuration.Metadata[portalMetadataKey] == portalMetadataValue && paymentDetailsOnly(configuration) {
			p.got = configuration.ID
			return p.got, nil
		}
	}
	params2 := &stripe.BillingPortalConfigurationCreateParams{
		Metadata: map[string]string{portalMetadataKey: portalMetadataValue},
		Features: &stripe.BillingPortalConfigurationCreateFeaturesParams{
			PaymentMethodUpdate: &stripe.BillingPortalConfigurationCreateFeaturesPaymentMethodUpdateParams{Enabled: stripe.Bool(true)},
			InvoiceHistory:      &stripe.BillingPortalConfigurationCreateFeaturesInvoiceHistoryParams{Enabled: stripe.Bool(true)},
			SubscriptionUpdate:  &stripe.BillingPortalConfigurationCreateFeaturesSubscriptionUpdateParams{Enabled: stripe.Bool(false)},
			SubscriptionCancel:  &stripe.BillingPortalConfigurationCreateFeaturesSubscriptionCancelParams{Enabled: stripe.Bool(false)},
			CustomerUpdate:      &stripe.BillingPortalConfigurationCreateFeaturesCustomerUpdateParams{Enabled: stripe.Bool(false)},
		},
	}
	params2.SetIdempotencyKey("flip-portal-" + portalMetadataValue)
	created, err := sc.V1BillingPortalConfigurations.Create(ctx, params2)
	if err != nil {
		return "", fmt.Errorf("billing: create portal configuration: %w", err)
	}
	if !paymentDetailsOnly(created) {
		return "", errors.New("billing: the portal configuration allows more than payment details and invoices")
	}
	p.got = created.ID
	return p.got, nil
}

func paymentDetailsOnly(c *stripe.BillingPortalConfiguration) bool {
	f := c.Features
	return f != nil && f.PaymentMethodUpdate != nil && f.PaymentMethodUpdate.Enabled &&
		f.InvoiceHistory != nil && f.InvoiceHistory.Enabled &&
		(f.SubscriptionUpdate == nil || !f.SubscriptionUpdate.Enabled) &&
		(f.SubscriptionCancel == nil || !f.SubscriptionCancel.Enabled) &&
		(f.CustomerUpdate == nil || !f.CustomerUpdate.Enabled)
}

// Event is a verified Stripe event reduced to what triggers reconciliation.
type Event struct {
	ID   string
	Type string
	// CustomerID is the Customer the event's object belongs to, "" when it
	// names none.
	CustomerID string
}

// ErrInvalidSignature collapses every reason an event cannot be trusted.
var ErrInvalidSignature = errors.New("billing: invalid Stripe signature")

// VerifyEvent checks the Stripe-Signature header against the webhook secret
// before anything reads the payload. Only the event's identity, type and
// Customer are kept: reconciliation reads current state, never the payload,
// so the endpoint's API version does not matter.
func (c *Client) VerifyEvent(payload []byte, signature string) (Event, error) {
	return VerifyEvent(c.cfg.WebhookSecret, payload, signature)
}

// VerifyEvent is Client.VerifyEvent for a secret alone.
func VerifyEvent(secret string, payload []byte, signature string) (Event, error) {
	event, err := webhook.ConstructEventWithOptions(payload, signature, secret,
		webhook.ConstructEventOptions{IgnoreAPIVersionMismatch: true})
	if err != nil || event.ID == "" || event.Type == "" {
		return Event{}, ErrInvalidSignature
	}
	out := Event{ID: event.ID, Type: string(event.Type)}
	if event.Data != nil {
		out.CustomerID = customerOf(event.Data.Object)
	}
	return out, nil
}

// customerOf reads the Customer an event object belongs to: its "customer"
// member, or the object's own id when the object is a Customer.
func customerOf(object map[string]any) string {
	switch v := object["customer"].(type) {
	case string:
		return v
	case map[string]any:
		if id, ok := v["id"].(string); ok {
			return id
		}
	}
	if object["object"] == "customer" {
		if id, ok := object["id"].(string); ok {
			return id
		}
	}
	return ""
}

// RefundEvent reports an event about a refund or dispute alone. Refunds are
// manual, in the Stripe Dashboard, and change no capacity: an operator who
// wants access to change also changes the Subscription, which reconciles
// like any other change.
func RefundEvent(eventType string) bool {
	return strings.HasPrefix(eventType, "charge.refund") || strings.HasPrefix(eventType, "refund.") ||
		eventType == "charge.refunded" || strings.HasPrefix(eventType, "charge.dispute")
}
