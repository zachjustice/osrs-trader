package billing

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/stripe/stripe-go/v86"
	"github.com/stripe/stripe-go/v86/webhook"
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

// ErrCheckoutNotOpen reports that a Checkout Session could not be expired
// because it is no longer open: it completed, or expired already.
var ErrCheckoutNotOpen = errors.New("billing: checkout session is not open")

// ExpireOpenCheckouts expires every open Checkout Session of the Customer
// except keep, so at most one can still be paid. A Session that completed
// meanwhile is ErrCheckoutNotOpen.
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
	for _, id := range open {
		if err := c.ExpireCheckout(ctx, id); err != nil {
			return err
		}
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
type FutureState struct {
	Renew    bool
	Interval Interval
	Quantity int64
}

func (c *Client) FutureState(ctx context.Context, subscriptionID string) (FutureState, error) {
	sub, err := c.sc.V1Subscriptions.Retrieve(ctx, subscriptionID, nil)
	if err != nil {
		return FutureState{}, fmt.Errorf("billing: read future: %w", err)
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

// SetFuturePlan writes the next billing phase without changing the paid phase.
// An existing schedule is updated so a current-period increase keeps this choice.
func (c *Client) SetFuturePlan(ctx context.Context, subscriptionID string, currentQuantity int64, currentInterval Interval, nextQuantity int64, nextInterval Interval, effectiveAtMs int64, key string) error {
	sub, err := c.sc.V1Subscriptions.Retrieve(ctx, subscriptionID, nil)
	if err != nil {
		return fmt.Errorf("billing: read subscription for schedule: %w", err)
	}
	if sub.Items == nil || len(sub.Items.Data) != 1 {
		return errors.New("billing: subscription has no single item")
	}
	if sub.Items.Data[0].CurrentPeriodEnd*1000 != effectiveAtMs {
		return nil
	}
	var scheduleID string
	if sub.Schedule != nil {
		scheduleID = sub.Schedule.ID
	}
	if scheduleID == "" {
		params := &stripe.SubscriptionScheduleCreateParams{FromSubscription: stripe.String(subscriptionID)}
		params.SetIdempotencyKey("flip-schedule-" + key)
		schedule, err := c.sc.V1SubscriptionSchedules.Create(ctx, params)
		if err != nil {
			return fmt.Errorf("billing: create schedule: %w", err)
		}
		scheduleID = schedule.ID
	}
	schedule, err := c.sc.V1SubscriptionSchedules.Retrieve(ctx, scheduleID, nil)
	if err != nil {
		return fmt.Errorf("billing: read schedule: %w", err)
	}
	currentQuantity = sub.Items.Data[0].Quantity
	if interval, ok := c.cfg.Prices.Interval(sub.Items.Data[0].Price.ID); ok {
		currentInterval = interval
	}
	currentMatches, futureMatches := false, false
	for _, phase := range schedule.Phases {
		if len(phase.Items) != 1 || phase.Items[0].Price == nil {
			continue
		}
		if phase.EndDate == effectiveAtMs/1000 && phase.Items[0].Price.ID == c.cfg.Prices.ID(currentInterval) && phase.Items[0].Quantity == currentQuantity {
			currentMatches = true
		}
		if phase.StartDate == effectiveAtMs/1000 && phase.Items[0].Price.ID == c.cfg.Prices.ID(nextInterval) && phase.Items[0].Quantity == nextQuantity {
			futureMatches = true
		}
	}
	if currentMatches && futureMatches {
		return nil
	}
	start := sub.Items.Data[0].CurrentPeriodStart
	if schedule.CurrentPhase != nil {
		start = schedule.CurrentPhase.StartDate
	}
	current := &stripe.SubscriptionScheduleUpdatePhaseParams{StartDate: stripe.Int64(start), EndDate: stripe.Int64(effectiveAtMs / 1000), Items: []*stripe.SubscriptionScheduleUpdatePhaseItemParams{{Price: stripe.String(c.cfg.Prices.ID(currentInterval)), Quantity: stripe.Int64(currentQuantity)}}}
	future := &stripe.SubscriptionScheduleUpdatePhaseParams{StartDate: stripe.Int64(effectiveAtMs / 1000), Items: []*stripe.SubscriptionScheduleUpdatePhaseItemParams{{Price: stripe.String(c.cfg.Prices.ID(nextInterval)), Quantity: stripe.Int64(nextQuantity)}}, ProrationBehavior: stripe.String("none"), Duration: &stripe.SubscriptionScheduleUpdatePhaseDurationParams{Interval: stripe.String(map[Interval]string{Monthly: "month", Annual: "year"}[nextInterval]), IntervalCount: stripe.Int64(1)}}
	params := &stripe.SubscriptionScheduleUpdateParams{EndBehavior: stripe.String("release"), ProrationBehavior: stripe.String("none"), Phases: []*stripe.SubscriptionScheduleUpdatePhaseParams{current, future}}
	params.SetIdempotencyKey("flip-future-" + key)
	_, err = c.sc.V1SubscriptionSchedules.Update(ctx, scheduleID, params)
	if err != nil {
		return fmt.Errorf("billing: update schedule: %w", err)
	}
	return nil
}

func (c *Client) ClearFuturePlan(ctx context.Context, subscriptionID, key string) error {
	sub, err := c.sc.V1Subscriptions.Retrieve(ctx, subscriptionID, nil)
	if err != nil {
		return fmt.Errorf("billing: read subscription schedule: %w", err)
	}
	if sub.Schedule == nil || sub.Schedule.ID == "" {
		return nil
	}
	params := &stripe.SubscriptionScheduleReleaseParams{}
	params.SetIdempotencyKey("flip-release-" + key)
	_, err = c.sc.V1SubscriptionSchedules.Release(ctx, sub.Schedule.ID, params)
	if err != nil {
		return fmt.Errorf("billing: release schedule: %w", err)
	}
	return nil
}
