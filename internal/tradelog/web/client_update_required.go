package web

import "net/http"

// legacyPortfolioRoutes are the Portfolio paths that existed before every
// Portfolio route moved under /api/characters/{character_id}. Each one now
// answers handleClientUpdateRequired whatever credential, query or body it
// carries.
var legacyPortfolioRoutes = []string{
	"GET /api/last-buy/{item_id}",
	"GET /api/offers",
	"PUT /api/overrides/{uuid}",
	"GET /api/flips",
	"GET /api/timeseries",
	"GET /api/history",
	"GET /api/top-items",
	"GET /api/quote/{item_id}",
	"POST /api/decisions",
	"POST /api/recommendations",
	"POST /api/offers",
	"POST /api/offer-observations",
	"GET /api/slots",
}

// clientUpdateRequiredCode is the stable discriminator an outdated client is
// told to update with.
const clientUpdateRequiredCode = "client_update_required"

// handleClientUpdateRequired answers an outdated client with 410 and a fixed
// body. It reads nothing from the request, so it reveals nothing about the
// caller, and a client that keeps its queued evidence on any error response
// keeps it until it is updated.
func handleClientUpdateRequired(w http.ResponseWriter, _ *http.Request) {
	writeErrorCode(w, http.StatusGone, clientUpdateRequiredCode,
		"This client is out of date: trading records now belong to a Character. Update the client to continue.")
}
