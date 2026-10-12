package web

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/preferences"
	"github.com/zachjustice/osrs-trader/internal/tradelog/matching"
)

const historyPageSize = 20

type historyFlip struct {
	SellUUID       string                `json:"sell_uuid"`
	ItemID         int                   `json:"item_id"`
	ItemName       string                `json:"item_name"`
	CompletedAtMs  int64                 `json:"completed_at_ms"`
	MatchedQty     int64                 `json:"matched_qty"`
	SoldQty        int64                 `json:"sold_qty"`
	UnmatchedQty   int64                 `json:"unmatched_qty"`
	Profit         int64                 `json:"profit"`
	BuyCost        int64                 `json:"buy_cost"`
	Tax            int64                 `json:"tax"`
	SellRevenueNet int64                 `json:"sell_revenue_net"`
	Lots           []matching.MatchedLot `json:"lots"`
}
type historyBucket struct {
	Date             string `json:"date"`
	CumulativeProfit int64  `json:"cumulative_profit"`
}
type historySummary struct {
	Profit         int64 `json:"profit"`
	FlipCount      int   `json:"flip_count"`
	MatchedQty     int64 `json:"matched_qty"`
	BuyCost        int64 `json:"buy_cost"`
	Tax            int64 `json:"tax"`
	SellRevenueNet int64 `json:"sell_revenue_net"`
}
type historyCompleteness struct {
	Status             string `json:"status"`
	UnmatchedBuyCount  int    `json:"unmatched_buy_count"`
	UnmatchedSellCount int    `json:"unmatched_sell_count"`
	UnknownTimeCount   int    `json:"unknown_time_count"`
	PartialFlipCount   int    `json:"partial_flip_count"`
}
type historyResponse struct {
	StartMs        int64               `json:"start_ms"`
	EndMs          int64               `json:"end_ms"`
	Timezone       string              `json:"timezone"`
	BucketInterval string              `json:"bucket_interval"`
	Sort           string              `json:"sort"`
	Direction      string              `json:"direction"`
	GeneratedAtMs  int64               `json:"generated_at_ms"`
	SnapshotID     string              `json:"snapshot_id"`
	Summary        historySummary      `json:"summary"`
	Completeness   historyCompleteness `json:"completeness"`
	Buckets        []historyBucket     `json:"buckets"`
	Flips          []historyFlip       `json:"flips"`
	NextCursor     *string             `json:"next_cursor"`
}
type historyCursor struct {
	Snapshot string `json:"s"`
	Offset   int    `json:"o"`
}

// firstInstantOfDate finds the actual boundary, including zones that advance
// at midnight or skip a civil date entirely.
func firstInstantOfDate(date time.Time, loc *time.Location) int64 {
	y, m, d := date.Date()
	key := y*10000 + int(m)*100 + d
	utc := time.Date(y, m, d, 0, 0, 0, 0, time.UTC).UnixMilli()
	lo, hi := utc-72*60*60*1000, utc+72*60*60*1000
	for lo < hi {
		mid := lo + (hi-lo)/2
		ly, lm, ld := time.UnixMilli(mid).In(loc).Date()
		if ly*10000+int(lm)*100+ld < key {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

func historyWindow(now int64, loc *time.Location) (int64, int64, []string) {
	y, m, d := time.UnixMilli(now).In(loc).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	start := today.AddDate(0, 0, -6)
	dates := make([]string, 7)
	for i := range dates {
		dates[i] = start.AddDate(0, 0, i).Format("2006-01-02")
	}
	return firstInstantOfDate(start, loc), firstInstantOfDate(today.AddDate(0, 0, 1), loc), dates
}

func makeHistoryCursor(id string, offset int) *string {
	b, _ := json.Marshal(historyCursor{Snapshot: id, Offset: offset})
	s := base64.RawURLEncoding.EncodeToString(b)
	return &s
}

func parseSnapshotCursor(r *http.Request) (historyCursor, bool) {
	var cursor historyCursor
	if requestHasBody(r) {
		return cursor, false
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query) > 1 {
		return cursor, false
	}
	for name, values := range query {
		if name != "cursor" || len(values) != 1 {
			return cursor, false
		}
	}
	values, ok := query["cursor"]
	if !ok {
		return cursor, true
	}
	if len(values[0]) > 512 {
		return cursor, false
	}
	b, err := base64.RawURLEncoding.DecodeString(values[0])
	if err != nil || json.Unmarshal(b, &cursor) != nil || cursor.Snapshot == "" || cursor.Offset <= 0 || cursor.Offset%historyPageSize != 0 {
		return historyCursor{}, false
	}
	return cursor, true
}

func snapshotIdentity(owner string, evidence journal.HistoryEvidence, start, end int64) string {
	b, _ := json.Marshal(struct {
		Owner      string
		Evidence   journal.HistoryEvidence
		Start, End int64
	}{owner, evidence, start, end})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// @Summary      Read one owned seven-day History snapshot
// @Description  Verified Browser. One response contains exact profit, grouped completed sells, and cumulative local-calendar-day buckets from one owned Portfolio read. No query or body except an opaque cursor. The Account's saved IANA timezone sets half-open [start_ms, end_ms) for today and the six prior calendar dates. Sort is completion descending with sell UUID as a stable tie break. The cursor is bound to the Portfolio, timezone, and applied bounds; changed evidence or a changed day returns 409 snapshot_invalidated and the client must start without a cursor. No range, item, outcome, or sort filters are active in this slice. Cache-Control: no-store.
// @Tags         flips
// @Produce      json
// @Security     BrowserSession
// @Param        cursor query string false "Opaque cursor from next_cursor"
// @Success      200 {object} HistoryResponseDoc
// @Failure      401 {object} errorBody
// @Failure      403 {object} errorBody
// @Failure      409 {object} errorBody
// @Failure      422 {object} errorBody
// @Failure      500 {object} errorBody
// @Router       /api/history [get]
func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	j, ok := s.ownedJournal(w, r, "could not read History")
	if !ok {
		return
	}
	cursor, ok := parseSnapshotCursor(r)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "GET /api/history accepts only one opaque cursor and no body.")
		return
	}
	evidence, err := j.HistoryEvidence(r.Context())
	if err != nil {
		s.logger.Printf("flip web: History evidence: %v", err)
		writeError(w, http.StatusInternalServerError, "could not read History")
		return
	}
	loc, err := preferences.LoadTimezone(evidence.Timezone)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read History")
		return
	}
	now := nowMS()
	start, end, dates := historyWindow(now, loc)
	id := snapshotIdentity(string(j.UserID()), evidence, start, end)
	if cursor.Snapshot != "" && cursor.Snapshot != id {
		writeErrorCode(w, http.StatusConflict, "snapshot_invalidated", "History changed. Refresh from the first page.")
		return
	}
	notFlip, forceFlip := map[string]struct{}{}, map[string]struct{}{}
	for uuid, v := range evidence.Overrides {
		if v == "not_flip" {
			notFlip[uuid] = struct{}{}
		}
		if v == "force_flip" {
			forceFlip[uuid] = struct{}{}
		}
	}
	offers := make([]matching.OfferRow, 0, len(evidence.Offers))
	soldQty := map[string]int64{}
	for _, o := range evidence.Offers {
		if !o.IsBuy {
			soldQty[o.UUID] = o.QtyFilled
		}
		offers = append(offers, matching.OfferRow{UUID: o.UUID, ItemID: int(o.ItemID), ItemName: o.ItemName, IsBuy: o.IsBuy, Price: o.Price, QtyFilled: o.QtyFilled, State: o.State, CompletedAtMs: o.CompletedAtMs, PostedAtMs: o.PostedAtMs, Spent: o.Spent})
	}
	matched := matching.MatchOffers(offers, notFlip, forceFlip, s.taxRules)
	grouped := map[string]*historyFlip{}
	for _, lot := range matched.Lots {
		if !matching.InInterval(lot.SellCompletedAtMs, &start, &end) {
			continue
		}
		flip := grouped[lot.SellUUID]
		if flip == nil {
			flip = &historyFlip{SellUUID: lot.SellUUID, ItemID: lot.ItemID, ItemName: lot.ItemName, CompletedAtMs: lot.SellCompletedAtMs, Lots: []matching.MatchedLot{}}
			grouped[lot.SellUUID] = flip
		}
		flip.MatchedQty += lot.Qty
		flip.Profit += lot.Profit()
		flip.BuyCost += lot.BuyCost()
		flip.Tax += lot.Tax()
		flip.SellRevenueNet += lot.SellRevenueNet()
		flip.Lots = append(flip.Lots, lot)
	}
	flips := make([]historyFlip, 0, len(grouped))
	for _, flip := range grouped {
		flip.SoldQty = soldQty[flip.SellUUID]
		flip.UnmatchedQty = max(0, flip.SoldQty-flip.MatchedQty)
		flips = append(flips, *flip)
	}
	slices.SortFunc(flips, func(a, b historyFlip) int {
		if a.CompletedAtMs > b.CompletedAtMs {
			return -1
		}
		if a.CompletedAtMs < b.CompletedAtMs {
			return 1
		}
		if a.SellUUID < b.SellUUID {
			return -1
		}
		if a.SellUUID > b.SellUUID {
			return 1
		}
		return 0
	})
	response := historyResponse{StartMs: start, EndMs: end, Timezone: evidence.Timezone, BucketInterval: "calendar_day", Sort: "completed_at", Direction: "desc", GeneratedAtMs: now, SnapshotID: id, Buckets: make([]historyBucket, 0, 8), Flips: []historyFlip{}}
	response.Summary.FlipCount = len(flips)
	profitByDate := map[string]int64{}
	for _, flip := range flips {
		if flip.UnmatchedQty > 0 {
			response.Completeness.PartialFlipCount++
		}
		response.Summary.Profit += flip.Profit
		response.Summary.MatchedQty += flip.MatchedQty
		response.Summary.BuyCost += flip.BuyCost
		response.Summary.Tax += flip.Tax
		response.Summary.SellRevenueNet += flip.SellRevenueNet
		profitByDate[time.UnixMilli(flip.CompletedAtMs).In(loc).Format("2006-01-02")] += flip.Profit
	}
	response.Buckets = append(response.Buckets, historyBucket{Date: dates[0], CumulativeProfit: 0})
	var cumulative int64
	for _, date := range dates {
		cumulative += profitByDate[date]
		response.Buckets = append(response.Buckets, historyBucket{Date: date, CumulativeProfit: cumulative})
	}
	response.Completeness.Status = "complete"
	for _, u := range matched.UnmatchedBuys {
		if u.CompletedAtMs == nil {
			response.Completeness.UnknownTimeCount++
		} else if matching.InInterval(*u.CompletedAtMs, &start, &end) {
			response.Completeness.UnmatchedBuyCount++
		}
	}
	for _, u := range matched.UnmatchedSells {
		if u.CompletedAtMs == nil {
			response.Completeness.UnknownTimeCount++
		} else if matching.InInterval(*u.CompletedAtMs, &start, &end) {
			response.Completeness.UnmatchedSellCount++
		}
	}
	if response.Completeness.UnmatchedBuyCount+response.Completeness.UnmatchedSellCount+response.Completeness.PartialFlipCount > 0 {
		response.Completeness.Status = "partial"
	}
	if response.Completeness.UnknownTimeCount > 0 {
		response.Completeness.Status = "unknown"
	}
	if cursor.Offset > len(flips) {
		writeErrorCode(w, http.StatusConflict, "snapshot_invalidated", "History page is no longer available. Refresh from the first page.")
		return
	}
	pageEnd := min(cursor.Offset+historyPageSize, len(flips))
	response.Flips = flips[cursor.Offset:pageEnd]
	if pageEnd < len(flips) {
		response.NextCursor = makeHistoryCursor(id, pageEnd)
	}
	s.refreshLedgerSession(r, w)
	writeJSON(w, http.StatusOK, response)
}
