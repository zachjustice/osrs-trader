package web

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

type stripeEventContextKey struct{}

func withStripeEvent(ctx context.Context, event billing.Event) context.Context {
	return context.WithValue(ctx, stripeEventContextKey{}, event)
}
func stripeEventFrom(ctx context.Context) billing.Event {
	event, _ := ctx.Value(stripeEventContextKey{}).(billing.Event)
	return event
}

func (s *Server) verifyStripeRequest(w http.ResponseWriter, r *http.Request) (billing.Event, bool) {
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return billing.Event{}, false
	}
	if r.Header.Get("Stripe-Signature") == "" {
		writeErrorCode(w, http.StatusBadRequest, "invalid_signature", "Invalid Stripe signature.")
		return billing.Event{}, false
	}
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeErrorCode(w, http.StatusBadRequest, "invalid_signature", "Invalid Stripe signature.")
		return billing.Event{}, false
	}
	event, err := s.billing.VerifyEvent(payload, r.Header.Get("Stripe-Signature"))
	if err != nil {
		writeErrorCode(w, http.StatusBadRequest, "invalid_signature", "Invalid Stripe signature.")
		return billing.Event{}, false
	}
	return event, true
}

type billingPreview struct {
	Characters  int              `json:"characters" binding:"required"`
	Interval    billing.Interval `json:"interval" binding:"required"`
	AmountCents int64            `json:"amount_cents" binding:"required"`
	Currency    string           `json:"currency" binding:"required"`
	Effective   string           `json:"effective" binding:"required"`
}
type billingPreviewRequest struct {
	Characters int    `json:"characters"`
	Interval   string `json:"interval"`
}

// @Summary Preview a Character capacity purchase
// @Description Verified Browser with CSRF. The server verifies the configured Stripe Price and computes the charge. Anonymous selection uses the published price list. A purchase takes effect only after payment confirmation.
// @Tags billing
// @Accept json
// @Produce json
// @Param body body billingPreviewRequest true "Plan"
// @Success 200 {object} billingPreview
// @Security BrowserSession
// @Router /api/billing/preview [post]
func (s *Server) handleBillingPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
	if r.URL.RawQuery != "" || !hasJSONContentType(r) {
		writeError(w, http.StatusUnprocessableEntity, "choose Character capacity and interval")
		return
	}
	var req billingPreviewRequest
	if !decodeExactJSONObject(w, r, 1<<10, "Choose Character capacity and interval.", &req) {
		return
	}
	plan, err := billing.ParsePlan(req.Characters, req.Interval)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "choose Character capacity and interval")
		return
	}
	if err := s.billing.VerifyPrice(r.Context(), plan.Interval); err != nil {
		s.logger.Printf("flip web: verify billing price: %v", err)
		writeError(w, http.StatusServiceUnavailable, "billing price is unavailable")
		return
	}
	writeJSON(w, http.StatusOK, billingPreview{Characters: plan.Characters, Interval: plan.Interval, AmountCents: plan.AmountCents(), Currency: billing.Currency, Effective: "after payment confirmation"})
}

type checkoutRequest struct {
	Characters        int    `json:"characters"`
	Interval          string `json:"interval"`
	MutationKey       string `json:"mutation_key"`
	TargetCharacterID string `json:"target_character_id,omitempty"`
	Context           string `json:"context,omitempty"`
}
type checkoutResponse struct {
	PurchaseID string `json:"purchase_id"`
	// Next says what URL leads to: the purchase's Checkout while it is live,
	// otherwise the purchase's status page.
	Next string `json:"next" enums:"checkout,status"`
	URL  string `json:"url"`
}

// @Summary Start hosted Stripe Checkout
// @Description Verified Browser with CSRF. A mutation key is scoped to the Account and fixed input. Replaying a key resumes the same Checkout only while that purchase is pending and its Checkout unexpired; otherwise next is status and url is the purchase's status page, and no replacement Checkout is created. A pending intent is saved before redirect; paid access waits for server reconciliation. Clients cannot supply a Stripe Customer, Price, quantity or amount. While a renewal is unpaid, in grace or after it, the answer is 409 payment_overdue: paying the overdue invoice through the portal restores the plan instead.
// @Tags billing
// @Accept json
// @Produce json
// @Param body body checkoutRequest true "Purchase"
// @Success 200 {object} checkoutResponse
// @Security BrowserSession
// @Router /api/billing/checkout [post]
func (s *Server) handleBillingCheckout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
	j, ok := s.ownedJournal(w, r, "could not start purchase")
	if !ok || !s.acceptAccountMutation(w, r, j, "POST /api/billing/checkout") {
		return
	}
	if !hasJSONContentType(r) {
		writeErrorCode(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		return
	}
	var req checkoutRequest
	if !decodeExactJSONObject(w, r, 1<<10, "Body must name characters, interval and mutation_key, with optional target_character_id.", &req) {
		return
	}
	if len(req.MutationKey) < 8 || len(req.MutationKey) > 128 || strings.TrimSpace(req.MutationKey) != req.MutationKey || strings.ContainsAny(req.MutationKey, "\r\n") {
		writeError(w, http.StatusUnprocessableEntity, "choose a valid plan and mutation key")
		return
	}
	repo := j.Billing()
	saved, lookupErr := repo.PurchaseByMutationKey(r.Context(), req.MutationKey)
	if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
		s.writeBillingFailure(w, lookupErr)
		return
	}
	if req.Context != "" && (req.Characters != 0 || req.Interval != "" || req.TargetCharacterID != "") {
		writeError(w, http.StatusUnprocessableEntity, "context cannot be combined with plan input")
		return
	}
	plan, err := billing.ParsePlan(req.Characters, req.Interval)
	if req.Context != "" {
		if saved.ID != "" && saved.ContextDigest != "" && !saved.LegacyContext() {
			plan = billing.Plan{Characters: saved.Characters, Interval: saved.Interval}
			req.TargetCharacterID = saved.TargetCharacterID
			err = nil
		} else {
			raw, rawErr := s.rawJournal()
			if rawErr != nil {
				s.writeBillingFailure(w, rawErr)
				return
			}
			choice, readErr := raw.ReadBillingContext(r.Context(), req.Context, nowMS())
			if readErr != nil {
				writeErrorCode(w, http.StatusNotFound, "context_unavailable", "Purchase context is unavailable.")
				return
			}
			plan, req.TargetCharacterID, err = choice.Plan, choice.TargetCharacterID, nil
		}
	}
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "choose a valid plan and mutation key")
		return
	}
	// A saved key has fixed input and a durable outcome even if its Price
	// can no longer be read. Only a new purchase needs Price verification here.
	if saved.ID == "" {
		if err := s.billing.VerifyPrice(r.Context(), plan.Interval); err != nil {
			s.logger.Printf("flip web: verify billing price: %v", err)
			writeError(w, http.StatusServiceUnavailable, "billing price is unavailable")
			return
		}
	}
	origin := s.security.Origin
	if origin == "" {
		origin = "https://example.com"
	}
	p, err := repo.StartPurchase(r.Context(), req.MutationKey, plan, req.TargetCharacterID, origin, nowMS(), req.Context)
	switch {
	case errors.Is(err, journal.ErrCharacterNotFound):
		writeErrorCode(w, http.StatusNotFound, "not_found", "Character not found.")
		return
	case errors.Is(err, journal.ErrBillingMutationConflict):
		writeErrorCode(w, http.StatusConflict, "mutation_conflict", "Mutation key has different input.")
		return
	case errors.Is(err, journal.ErrBillingPurchasePending):
		writeErrorCode(w, http.StatusConflict, "purchase_pending", "A purchase is already pending.")
		return
	case errors.Is(err, journal.ErrBillingPaymentOverdue):
		writeErrorCode(w, http.StatusConflict, "payment_overdue", "Update your payment method to pay the overdue renewal.")
		return
	case errors.Is(err, journal.ErrBillingAlreadyPaid):
		writeErrorCode(w, http.StatusConflict, "already_paid", "Manage your existing subscription.")
		return
	case err != nil:
		s.logger.Printf("flip web: start purchase: %v", err)
		writeError(w, http.StatusInternalServerError, "could not start purchase")
		return
	}
	status := func() {
		origin := p.CheckoutOrigin
		if origin == "" {
			origin = s.security.Origin
		}
		writeJSON(w, http.StatusOK, checkoutResponse{PurchaseID: p.ID, Next: "status", URL: origin + "/billing?purchase=" + p.ID})
	}
	// A finished purchase, or one whose Session has passed its fixed expiry,
	// has a dead Checkout. Send the replay to the purchase's outcome instead.
	if p.Status != "pending" || (p.SessionID != "" && nowMS() >= p.CheckoutExpiresAtMs) {
		status()
		return
	}
	if p.CheckoutURL != "" {
		if p.SessionID != "" {
			open, err := s.billing.CheckoutOpen(r.Context(), p.SessionID)
			if err != nil {
				s.writeBillingFailure(w, err)
				return
			}
			if !open || nowMS() >= p.CheckoutExpiresAtMs {
				status()
				return
			}
		}
		writeJSON(w, http.StatusOK, checkoutResponse{PurchaseID: p.ID, Next: "checkout", URL: p.CheckoutURL})
		return
	}
	checkout, err := s.ensureBillingCheckout(r.Context(), j, p)
	if errors.Is(err, journal.ErrBillingPurchaseUnavailable) {
		updated, lookupErr := repo.PurchaseByMutationKey(r.Context(), req.MutationKey)
		if lookupErr == nil && updated.Status != "pending" {
			status()
			return
		}
	}
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	// Recovery can find a Session that completed or expired before its ID
	// was persisted. Check Stripe before presenting its URL as live.
	open, err := s.billing.CheckoutOpen(r.Context(), checkout.ID)
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	if !open || nowMS() >= p.CheckoutExpiresAtMs {
		status()
		return
	}
	writeJSON(w, http.StatusOK, checkoutResponse{PurchaseID: p.ID, Next: "checkout", URL: checkout.URL})
}

func (s *Server) ensureBillingCheckout(ctx context.Context, j *journal.UserJournal, p journal.BillingPurchase) (billing.Checkout, error) {
	if p.Status != "pending" {
		return billing.Checkout{}, journal.ErrBillingPurchaseUnavailable
	}
	if p.SessionID != "" {
		return billing.Checkout{ID: p.SessionID, URL: p.CheckoutURL}, nil
	}
	repo := j.Billing()
	a, err := repo.Snapshot(ctx)
	if err != nil {
		return billing.Checkout{}, err
	}
	if a.CustomerID == "" {
		customer, err := s.billing.FindCustomer(ctx, string(j.UserID()))
		if err != nil {
			return billing.Checkout{}, err
		}
		if customer == "" {
			customer, err = s.billing.CreateCustomer(ctx, string(j.UserID()))
		}
		if err != nil {
			return billing.Checkout{}, err
		}
		if err := repo.SetCustomer(ctx, customer); err != nil {
			return billing.Checkout{}, err
		}
		a.CustomerID = customer
	}
	checkout, err := s.billing.FindCheckout(ctx, a.CustomerID, p.ID)
	if err != nil {
		return billing.Checkout{}, err
	}
	if checkout.ID == "" {
		now := nowMS()
		// Another request can still be creating a Session until the fixed
		// expiry. Check Stripe again at expiry before releasing the intent.
		if now >= p.CheckoutExpiresAtMs {
			checkout, err = s.billing.FindCheckout(ctx, a.CustomerID, p.ID)
			if err != nil {
				return billing.Checkout{}, err
			}
			if checkout.ID == "" {
				if err := repo.AbandonExpiredUnstartedPurchase(ctx, p.ID, now); err != nil {
					return billing.Checkout{}, err
				}
				return billing.Checkout{}, journal.ErrBillingPurchaseUnavailable
			}
		} else if p.CheckoutExpiresAtMs <= now+31*60*1000 {
			// New Sessions need at least Stripe's minimum lifetime, but an
			// existing creation can still finish and be recovered.
			return billing.Checkout{}, journal.ErrBillingPurchaseUnavailable
		} else {
			if err := s.billing.VerifyPrice(ctx, p.Interval); err != nil {
				return billing.Checkout{}, err
			}
			plan := billing.Plan{Characters: p.Characters, Interval: p.Interval}
			origin := p.CheckoutOrigin
			if origin == "" {
				origin = s.security.Origin
			}
			path := "/billing?purchase=" + p.ID
			checkout, err = s.billing.CreateCheckout(ctx, billing.CheckoutRequest{AccountRef: string(j.UserID()), PurchaseID: p.ID, CustomerID: a.CustomerID, Plan: plan, SuccessURL: origin + path, CancelURL: origin + path, ExpiresAt: time.UnixMilli(p.CheckoutExpiresAtMs)})
			if err != nil {
				return billing.Checkout{}, err
			}
		}
	}
	if err := repo.SetCheckout(ctx, p.ID, checkout.ID, checkout.URL); err != nil {
		return billing.Checkout{}, err
	}
	return checkout, nil
}

type purchaseContextRequest struct {
	Characters        int    `json:"characters"`
	Interval          string `json:"interval"`
	TargetCharacterID string `json:"target_character_id,omitempty"`
}
type purchaseContextResponse struct {
	Context           string `json:"context"`
	Characters        int    `json:"characters"`
	Interval          string `json:"interval"`
	TargetCharacterID string `json:"target_character_id,omitempty"`
}

// @Summary Preserve a visitor's purchase choice across signup
// @Description Public with CSRF. The opaque handle expires after 30 minutes. A target Character is checked against the verified Account before it can be assigned. Each client address gets 10 requests per minute with a burst of 10.
// @Tags billing
// @Accept json
// @Produce json
// @Param body body purchaseContextRequest true "Purchase choice"
// @Success 200 {object} purchaseContextResponse
// @Failure 400 {object} errorBody "Invalid forwarding information"
// @Failure 429 {object} errorBody "Client or storage limit reached"
// @Header 429 {integer} Retry-After "Seconds before retrying"
// @Router /api/billing/contexts [post]
func (s *Server) handleCreateBillingContext(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
	if r.URL.RawQuery != "" || !hasJSONContentType(r) {
		writeError(w, http.StatusUnprocessableEntity, "choose Character capacity and interval")
		return
	}
	var req purchaseContextRequest
	if !decodeExactJSONObject(w, r, 1<<10, "Choose Character capacity and interval.", &req) {
		return
	}
	plan, err := billing.ParsePlan(req.Characters, req.Interval)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "choose Character capacity and interval")
		return
	}
	clientAddr, ok := s.security.resolveClientAddr(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !ok {
		writeErrorCode(w, http.StatusBadRequest, "invalid_forwarding", "Request forwarding information is malformed.")
		return
	}
	now := nowMS()
	if res := s.limits.billingContext.Take(clientAddr.String(), time.UnixMilli(now)); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}
	raw, err := s.rawJournal()
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	handle, err := raw.CreateBillingContext(r.Context(), journal.BillingContext{Plan: plan, TargetCharacterID: req.TargetCharacterID}, now)
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, purchaseContextResponse{Context: handle, Characters: plan.Characters, Interval: string(plan.Interval), TargetCharacterID: req.TargetCharacterID})
}

// @Summary Restore a purchase choice after signup
// @Description Verified Browser. Invalid and expired contexts, and contexts naming a Character outside the authenticated Account, answer the same 404.
// @Tags billing
// @Produce json
// @Param handle path string true "Opaque purchase handle"
// @Success 200 {object} purchaseContextResponse
// @Security BrowserSession
// @Router /api/billing/contexts/{handle} [get]
func (s *Server) handleGetBillingContext(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
	if rejectQueryAndBody(w, r, "GET /api/billing/contexts/{handle}") {
		return
	}
	j, ok := s.ownedJournal(w, r, "could not read purchase context")
	if !ok {
		return
	}
	raw, err := s.rawJournal()
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	choice, err := raw.ReadBillingContext(r.Context(), r.PathValue("handle"), nowMS())
	if err != nil {
		writeErrorCode(w, http.StatusNotFound, "context_unavailable", "Purchase context is unavailable.")
		return
	}
	if choice.TargetCharacterID != "" {
		owned, err := j.Characters().List(r.Context(), nowMS())
		if err != nil {
			s.writeBillingFailure(w, err)
			return
		}
		found := false
		for _, c := range owned.Characters {
			if c.CharacterID == choice.TargetCharacterID {
				found = true
				break
			}
		}
		if !found {
			writeErrorCode(w, http.StatusNotFound, "context_unavailable", "Purchase context is unavailable.")
			return
		}
	}
	writeJSON(w, http.StatusOK, purchaseContextResponse{Context: r.PathValue("handle"), Characters: choice.Plan.Characters, Interval: string(choice.Plan.Interval), TargetCharacterID: choice.TargetCharacterID})
}

func (s *Server) writeBillingFailure(w http.ResponseWriter, err error) {
	var full *journal.BillingContextLimit
	if errors.As(err, &full) {
		writeRetryAfter(w, full.RetryAfter)
		return
	}
	s.logger.Printf("flip web: billing: %v", err)
	writeError(w, http.StatusServiceUnavailable, "billing is temporarily unavailable")
}

type purchaseResponse struct {
	PurchaseID string           `json:"purchase_id"`
	Status     string           `json:"status"`
	Characters int              `json:"characters"`
	Interval   billing.Interval `json:"interval"`
}

// @Summary Read a pending purchase
// @Description Verified Browser. The opaque purchase id is resolved only within the caller's Account. Poll this resource while the purchase is pending.
// @Tags billing
// @Produce json
// @Param id path string true "Purchase id"
// @Success 200 {object} purchaseResponse
// @Security BrowserSession
// @Router /api/billing/purchases/{id} [get]
func (s *Server) handleBillingPurchase(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
	if rejectQueryAndBody(w, r, "GET /api/billing/purchases/{id}") {
		return
	}
	j, ok := s.ownedJournal(w, r, "could not read purchase")
	if !ok {
		return
	}
	a, err := j.Billing().Snapshot(r.Context())
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	for _, p := range a.Purchases {
		if p.ID == r.PathValue("id") {
			writeJSON(w, http.StatusOK, purchaseResponse{PurchaseID: p.ID, Status: p.Status, Characters: p.Characters, Interval: p.Interval})
			return
		}
	}
	writeErrorCode(w, http.StatusNotFound, "not_found", "Purchase not found.")
}

// @Summary Reconcile a returned Checkout purchase
// @Description Verified Browser with CSRF. A return from Checkout grants nothing. The server reads current Stripe state and applies only a confirmed payment; the pending purchase may also be reconciled without this request.
// @Tags billing
// @Produce json
// @Param id path string true "Purchase id"
// @Success 200 {object} purchaseResponse
// @Security BrowserSession
// @Router /api/billing/purchases/{id}/reconcile [post]
func (s *Server) handleBillingReconcile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
	if rejectQueryAndBody(w, r, "POST /api/billing/purchases/{id}/reconcile") {
		return
	}
	j, ok := s.ownedJournal(w, r, "could not reconcile purchase")
	if !ok {
		return
	}
	a, err := j.Billing().Snapshot(r.Context())
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	found := false
	for _, p := range a.Purchases {
		if p.ID == r.PathValue("id") {
			found = true
			break
		}
	}
	if !found {
		writeErrorCode(w, http.StatusNotFound, "not_found", "Purchase not found.")
		return
	}
	if err := s.reconcileBilling(r.Context(), j, ""); err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	s.handleBillingPurchase(w, r)
}

// @Summary Open payment details and invoices
// @Description Verified Browser with CSRF. The portal configuration enables payment method update and invoice history only; subscription changes stay in the website.
// @Tags billing
// @Produce json
// @Success 200 {object} checkoutResponse
// @Security BrowserSession
// @Router /api/billing/portal [post]
func (s *Server) handleBillingPortal(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
	if rejectQueryAndBody(w, r, "POST /api/billing/portal") {
		return
	}
	j, ok := s.ownedJournal(w, r, "could not open billing portal")
	if !ok {
		return
	}
	a, err := j.Billing().Snapshot(r.Context())
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	if a.CustomerID == "" || a.SubscriptionID == "" {
		writeErrorCode(w, http.StatusConflict, "no_subscription", "No subscription to manage.")
		return
	}
	origin := s.security.Origin
	if origin == "" {
		origin = "https://example.com"
	}
	portal, err := s.billing.PortalURL(r.Context(), a.CustomerID, origin+"/billing")
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": portal})
}

// reconcileBilling first finishes this Account's own Stripe writes, then
// mirrors Stripe whatever they returned: a failed write must not hide a
// cancellation, payment or grace clear that Stripe already reports. The
// result joins every pre-step failure with the mirror's.
func (s *Server) reconcileBilling(ctx context.Context, j *journal.UserJournal, eventID string) error {
	pending := s.sendPendingBilling(ctx, j, eventID)
	return errors.Join(pending, s.mirrorBilling(ctx, j, eventID))
}

// sendPendingBilling syncs the future renewal, replays unsent increases and
// makes sure each pending purchase has a Checkout. Each step runs even after
// an earlier one fails.
func (s *Server) sendPendingBilling(ctx context.Context, j *journal.UserJournal, eventID string) error {
	repo := j.Billing()
	var errs []error
	if eventID == "" {
		errs = append(errs, s.syncBillingFuture(ctx, j))
	} else {
		errs = append(errs, s.trySyncBillingFuture(ctx, j))
	}
	snapshot, err := repo.Snapshot(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	increases, err := repo.Increases(ctx)
	errs = append(errs, err)
	for _, inc := range increases {
		if inc.Status == "pending" && inc.InvoiceID == "" {
			errs = append(errs, s.replayIncrease(ctx, repo, inc, snapshot.Interval, eventID != ""))
		}
	}
	snapshot, err = repo.Snapshot(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, purchase := range snapshot.Purchases {
		if purchase.Status == "pending" && purchase.SessionID == "" {
			if _, err := s.ensureBillingCheckout(ctx, j, purchase); !errors.Is(err, journal.ErrBillingPurchaseUnavailable) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// mirrorBilling reads Stripe and applies what it reports. It makes no Stripe
// writes, so nothing it depends on can be blocked by a failed write.
func (s *Server) mirrorBilling(ctx context.Context, j *journal.UserJournal, eventID string) error {
	repo := j.Billing()
	snapshot, err := repo.Snapshot(ctx)
	if err != nil {
		return err
	}
	if snapshot.CustomerID == "" {
		return nil
	}
	ticket, err := repo.BeginReconciliation(ctx)
	if err != nil {
		return err
	}
	var invoiceIDs []string
	increases, err := repo.Increases(ctx)
	if err != nil {
		return err
	}
	for _, inc := range increases {
		if inc.Status == "pending" && inc.InvoiceID != "" {
			invoiceIDs = append(invoiceIDs, inc.InvoiceID)
		}
	}
	observation, err := s.billing.Observe(ctx, ticket.CustomerID, ticket.SessionIDs, invoiceIDs)
	if err != nil {
		return err
	}
	decision := billing.Decide(s.billing.Prices(), observation)
	decision.Invoices = observation.Invoices
	// The earliest Subscription is still applied, so a duplicate cannot
	// hold back its cancellation or payment while an operator resolves it.
	var duplicates error
	if len(decision.Duplicates) > 0 {
		duplicates = errors.New("billing: multiple current subscriptions need operator resolution")
	}
	_, err = repo.ApplyReconciliation(ctx, ticket, decision, eventID, nowMS())
	return errors.Join(duplicates, err)
}

// onlyPurchaseUnavailable reports whether every joined failure is an Account
// that has nothing left to reconcile.
func onlyPurchaseUnavailable(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			if !onlyPurchaseUnavailable(e) {
				return false
			}
		}
		return true
	}
	return errors.Is(err, journal.ErrBillingPurchaseUnavailable)
}

// @Summary Receive signed Stripe events
// @Description Stripe signature policy verifies the raw body before this handler. Event payloads only trigger a current-state reconciliation; manual refunds alone do not change access. An event for a deleted Account's Customer grants nothing and only retries cancelling its Subscriptions. Event ids and their effects commit together. The first failed renewal of a period starts seven days of grace from the renewal invoice's creation; retries and redelivered events keep that deadline, and the deadline falls back to the Free tier without any further event.
// @Tags billing
// @Accept json
// @Produce json
// @Success 200 {object} map[string]bool
// @Router /api/billing/stripe-webhook [post]
func (s *Server) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	event := stripeEventFrom(r.Context())
	if event.ID == "" {
		writeErrorCode(w, http.StatusBadRequest, "invalid_signature", "Invalid Stripe signature.")
		return
	}
	if event.CustomerID == "" || billing.RefundEvent(event.Type) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	raw, err := s.rawJournal()
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	userID, err := raw.BillingAccountForCustomer(r.Context(), event.CustomerID)
	if errors.Is(err, sql.ErrNoRows) {
		// A deleted Account's Customer can still report a delayed payment
		// or a Checkout that completed during deletion. That never grants
		// access; it only brings the cancellation attempt forward.
		c, retained, err := raw.BillingCancellationFor(r.Context(), event.CustomerID)
		if err != nil {
			s.writeBillingFailure(w, err)
			return
		}
		if retained {
			s.cancelRetainedForEvent(r.Context(), raw, c)
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	j, err := raw.ForUser(userID)
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	if err := s.reconcileBilling(r.Context(), j, event.ID); err != nil {
		// A failed pre-step answers non-2xx so Stripe redelivers the event;
		// the mirror has already applied what Stripe reports.
		if onlyPurchaseUnavailable(err) {
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return
		}
		s.writeBillingFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
