package web

import (
	"context"
	"net/http"
	"strconv"

	"github.com/zachjustice/osrs-trader/internal/tradelog/matching"
)

// loadOffersAndOverrides reads the ledger and every override once, and
// returns them alongside the not_flip/force_flip uuid sets -- every
// DERIVED endpoint (flips, timeseries, top-items) threads these two sets
// into matching.MatchOffers identically, so the log, the graph, and the
// top-earners view always agree under an operator's overrides.
func (s *Server) loadOffersAndOverrides(ctx context.Context) ([]matching.OfferRow, map[string]struct{}, map[string]struct{}, error) {
	j, err := s.journalHandle(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	offersRepo := j.Offers()
	rows, err := offersRepo.AllOffers()
	if err != nil {
		return nil, nil, nil, err
	}

	overridesRepo := j.Overrides()
	overrideMap, err := overridesRepo.AllOverrides()
	if err != nil {
		return nil, nil, nil, err
	}

	notFlip := map[string]struct{}{}
	forceFlip := map[string]struct{}{}
	for uuid, v := range overrideMap {
		switch v {
		case "not_flip":
			notFlip[uuid] = struct{}{}
		case "force_flip":
			forceFlip[uuid] = struct{}{}
		}
	}

	out := make([]matching.OfferRow, 0, len(rows))
	for _, o := range rows {
		out = append(out, matching.OfferRow{
			UUID: o.UUID, ItemID: int(o.ItemID), ItemName: o.ItemName, IsBuy: o.IsBuy,
			Price: o.Price, QtyFilled: o.QtyFilled, State: o.State,
			CompletedAtMs: o.CompletedAtMs, PostedAtMs: o.PostedAtMs, Spent: o.Spent,
		})
	}
	return out, notFlip, forceFlip, nil
}

// epochSecondsParam reads a query param as epoch seconds and returns it
// converted to epoch ms, or nil if the param is absent. An unparsable
// value is treated as absent (mirrors FastAPI's Query(int | None): an
// absent query param and a present-but-blank one both resolve to the
// declared default; a present, non-blank, non-integer value is a 422
// there, but neither /api/flips, /api/timeseries, nor /api/top-items
// receives one from the RuneLite plugin or the SPA in practice, so this
// port keeps the simpler "ignore if unparsable" behavior rather than
// growing a bespoke validation error to match).
func epochSecondsParam(r *http.Request, name string) *int64 {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil
	}
	ms := n * 1000
	return &ms
}

func stringParam(r *http.Request, name string) *string {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return nil
	}
	return &raw
}

// -- GET /api/flips -----------------------------------------------------

// @Summary      Get the FIFO-matched flip log, optionally filtered
// @Tags         flips
// @Produce      json
// @Param        item   query     string  false  "Exact item-name filter"
// @Param        start  query     int     false  "Range start, unix epoch seconds"
// @Param        end    query     int     false  "Range end, unix epoch seconds"
// @Success      200  {object}  SummaryResultDoc
// @Failure      500  {object}  ErrorDetail
// @Failure      503  {object}  ErrorDetail "journal still opening or upgrading; see Retry-After"
// @Router       /api/flips [get]
func (s *Server) handleFlips(w http.ResponseWriter, r *http.Request) {
	rows, notFlip, forceFlip, err := s.loadOffersAndOverrides(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	result := matching.MatchOffers(rows, notFlip, forceFlip, s.taxRules)
	item := stringParam(r, "item")
	start := epochSecondsParam(r, "start")
	end := epochSecondsParam(r, "end")
	lots := matching.FilterLots(result.Lots, item, start, end)
	writeJSON(w, http.StatusOK, matching.Summarize(lots))
}

// -- GET /api/timeseries -------------------------------------------------

// @Summary      Get daily flip profit / non-flip cashflow series
// @Tags         flips
// @Produce      json
// @Param        start  query     int  false  "Range start, unix epoch seconds"
// @Param        end    query     int  false  "Range end, unix epoch seconds"
// @Success      200  {object}  matching.Timeseries
// @Failure      500  {object}  ErrorDetail
// @Failure      503  {object}  ErrorDetail "journal still opening or upgrading; see Retry-After"
// @Router       /api/timeseries [get]
func (s *Server) handleTimeseries(w http.ResponseWriter, r *http.Request) {
	rows, notFlip, forceFlip, err := s.loadOffersAndOverrides(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	result := matching.MatchOffers(rows, notFlip, forceFlip, s.taxRules)
	start := epochSecondsParam(r, "start")
	end := epochSecondsParam(r, "end")
	ts := matching.BuildTimeseries(result.Lots, result.UnmatchedBuys, result.UnmatchedSells, start, end, s.taxRules)
	writeJSON(w, http.StatusOK, ts)
}

// -- GET /api/top-items ---------------------------------------------------

// @Summary      Get per-item flip metrics
// @Tags         flips
// @Produce      json
// @Param        start  query     int  false  "Range start, unix epoch seconds"
// @Param        end    query     int  false  "Range end, unix epoch seconds"
// @Success      200  {object}  TopItemsDoc
// @Failure      500  {object}  ErrorDetail
// @Failure      503  {object}  ErrorDetail "journal still opening or upgrading; see Retry-After"
// @Router       /api/top-items [get]
func (s *Server) handleTopItems(w http.ResponseWriter, r *http.Request) {
	rows, notFlip, forceFlip, err := s.loadOffersAndOverrides(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	result := matching.MatchOffers(rows, notFlip, forceFlip, s.taxRules)
	start := epochSecondsParam(r, "start")
	end := epochSecondsParam(r, "end")
	lots := matching.FilterLots(result.Lots, nil, start, end)
	ranked := matching.RankItems(lots)
	writeJSON(w, http.StatusOK, map[string]any{"items": ranked})
}
