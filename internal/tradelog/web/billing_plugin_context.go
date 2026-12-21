package web

import (
	"net/http"
	"net/url"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// billingContextWebsitePath is the billing page that restores a purchase
// choice; the context handle follows as its purchase_context parameter.
const billingContextWebsitePath = "/billing?purchase_context="

// billingContextResponse is POST .../billing-contexts' 200 body.
type billingContextResponse struct {
	CharacterID string `json:"character_id" binding:"required"`
	// A path on the connected origin, never an absolute URL.
	WebsitePath string `json:"website_path" binding:"required" example:"/billing?purchase_context=6f3b2a10-4c8e-4d2f-9a7b-1e5c3d8f0a44"`
}

// @Summary      Open billing for this Character on the website
// @Description  Plugin bearer with recommendations:read. The Character comes from the path and is resolved inside the caller's Account first: an unknown Character and another Account's get the same 404 not_found. No query and no body. The response names the Character as character_id. Stores a 30-minute purchase context naming this Character as its target and answers the website path that restores it, so the Plugin's upgrade and fix-payment actions reach billing with the right Character in context without putting any credential in the Browser. The Browser that opens it must sign in to the same verified Account; any other Account gets the website's context-unavailable page. The suggested capacity covers this Character beside the Character already on the free slot on the Free tier, or one more pack on a paid plan; the website can still change it. Every access state may open one. Limited per Account with other Account mutations to 30 per minute (429 with Retry-After). 503 when billing is not configured. Every response is Cache-Control: no-store.
// @Tags         billing
// @Produce      json
// @Param        character_id  path  string  true  "The Character the website should act for"
// @Success      200  {object}  billingContextResponse
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      404  {object}  errorBody  "unknown or foreign Character (indistinguishable)"
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody  "Account or storage limit reached"
// @Header       429  {integer} Retry-After "Seconds before retrying"
// @Failure      503  {object}  errorBody
// @Security     PluginBearer
// @Router       /api/characters/{character_id}/billing-contexts [post]
func (s *Server) handlePluginBillingContext(w http.ResponseWriter, r *http.Request, _ pluginAuthInfo) {
	w.Header().Set("Cache-Control", "no-store")
	j, pf, ok := s.ownedPortfolio(w, r, "could not open billing")
	if !ok {
		return
	}
	if rejectQueryAndBody(w, r, "POST /api/characters/{character_id}/billing-contexts") {
		return
	}
	if s.billing == nil {
		writeError(w, http.StatusServiceUnavailable, "billing is unavailable")
		return
	}
	if res := s.limits.accountMuts.Take(string(j.UserID()), time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}
	listed, err := j.Characters().List(r.Context(), nowMS())
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	account, err := j.Billing().Snapshot(r.Context())
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	raw, err := s.rawJournal()
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	choice := journal.BillingContext{Plan: suggestedPlan(listed, account, pf.CharacterID()), TargetCharacterID: pf.CharacterID()}
	handle, err := raw.CreateBillingContext(r.Context(), choice, nowMS())
	if err != nil {
		s.writeBillingFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, billingContextResponse{CharacterID: pf.CharacterID(), WebsitePath: billingContextWebsitePath + url.QueryEscape(handle)})
}

// suggestedPlan is the capacity a Plugin upgrade starts the website on. Paid
// capacity replaces the free slot, so on the Free tier it must hold the
// Character already there as well as this one; a paid plan grows by one pack.
func suggestedPlan(listed journal.CharacterList, account journal.BillingAccount, characterID string) billing.Plan {
	if account.Capacity > 0 {
		return billing.Plan{Characters: min(account.Capacity+2, billing.Capacities[len(billing.Capacities)-1]), Interval: account.Interval}
	}
	needed := 1
	for _, slot := range listed.Slots {
		if slot.CharacterID != "" && slot.CharacterID != characterID {
			needed++
		}
	}
	for _, capacity := range billing.Capacities {
		if capacity >= needed {
			return billing.Plan{Characters: capacity, Interval: billing.Monthly}
		}
	}
	return billing.Plan{Characters: billing.Capacities[len(billing.Capacities)-1], Interval: billing.Monthly}
}
