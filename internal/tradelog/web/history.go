package web

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/tradelog/matching"
)

const (
	historyPageSize = 20
	// historyMaxCustomDates keeps a custom range to one leap year of dates;
	// longer reviews use All.
	historyMaxCustomDates = 366
	historyMaxQueryRunes  = 100
	dayMs                 = int64(24 * time.Hour / time.Millisecond)
)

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
	StartMs          int64 `json:"start_ms"`
	EndMs            int64 `json:"end_ms"`
	Profit           int64 `json:"profit"`
	CumulativeProfit int64 `json:"cumulative_profit"`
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

// historySelection is the caller's date and item choice. It is echoed so a
// client can tell which selection a response answers.
type historySelection struct {
	Range     string  `json:"range"`
	StartDate *string `json:"start_date"`
	EndDate   *string `json:"end_date"`
	ItemID    *int    `json:"item_id"`
	Query     *string `json:"query"`
}
type historyItem struct {
	ItemID   int    `json:"item_id"`
	ItemName string `json:"item_name"`
}
type historyResponse struct {
	CharacterID    string              `json:"character_id,omitempty"`
	StartMs        *int64              `json:"start_ms"`
	EndMs          int64               `json:"end_ms"`
	Timezone       string              `json:"timezone"`
	BucketInterval string              `json:"bucket_interval"`
	Sort           string              `json:"sort"`
	Direction      string              `json:"direction"`
	GeneratedAtMs  int64               `json:"generated_at_ms"`
	SnapshotID     string              `json:"snapshot_id"`
	Filters        historySelection    `json:"filters"`
	Summary        historySummary      `json:"summary"`
	Completeness   historyCompleteness `json:"completeness"`
	Items          []historyItem       `json:"items"`
	Buckets        []historyBucket     `json:"buckets"`
	Flips          []historyFlip       `json:"flips"`
	NextCursor     *string             `json:"next_cursor"`
}

// historyCursor carries the first page's read instant so later pages resolve
// the same relative range instead of one that has moved since.
type historyCursor struct {
	Character string `json:"c"`
	Snapshot  string `json:"s"`
	Sort      string `json:"k"`
	Direction string `json:"d"`
	Offset    int    `json:"o"`
	ReadAtMs  int64  `json:"t"`
}

// historySorts allowlists each sortable column. Every order ends with newest
// completion and then sell UUID, so equal keys never swap between pages.
var historySorts = map[string]func(a, b historyFlip) int{
	"completed_at": func(a, b historyFlip) int { return cmp.Compare(a.CompletedAtMs, b.CompletedAtMs) },
	"item_name": func(a, b historyFlip) int {
		return cmp.Compare(strings.ToLower(a.ItemName), strings.ToLower(b.ItemName))
	},
	"matched_qty": func(a, b historyFlip) int { return cmp.Compare(a.MatchedQty, b.MatchedQty) },
	"profit":      func(a, b historyFlip) int { return cmp.Compare(a.Profit, b.Profit) },
}

func sortHistoryFlips(flips []historyFlip, sort, direction string) {
	primary := historySorts[sort]
	slices.SortFunc(flips, func(a, b historyFlip) int {
		c := primary(a, b)
		if direction == "desc" {
			c = -c
		}
		return cmp.Or(c, cmp.Compare(b.CompletedAtMs, a.CompletedAtMs), cmp.Compare(a.SellUUID, b.SellUUID))
	})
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

// civilDate is the local calendar date of ms, as UTC midnight so
// date arithmetic never meets a daylight-saving transition.
func civilDate(ms int64, loc *time.Location) time.Time {
	y, m, d := time.UnixMilli(ms).In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// historyRange resolves a selection at one read instant. A nil start is All.
func historyRange(sel historySelection, now int64, loc *time.Location) (*int64, int64) {
	today := civilDate(now, loc)
	calendar := func(first, last time.Time) (*int64, int64) {
		start := firstInstantOfDate(first, loc)
		return &start, firstInstantOfDate(last.AddDate(0, 0, 1), loc)
	}
	switch sel.Range {
	case "24h":
		start := now - dayMs
		return &start, now
	case "30d":
		return calendar(today.AddDate(0, 0, -29), today)
	case "custom":
		first, _ := time.Parse(time.DateOnly, *sel.StartDate)
		last, _ := time.Parse(time.DateOnly, *sel.EndDate)
		return calendar(first, last)
	case "all":
		return nil, now
	default:
		return calendar(today.AddDate(0, 0, -6), today)
	}
}

// historyEdges divides [start, end) into chart buckets. Calendar intervals
// coarsen with the span so a long All-time chart stays near a hundred points
// while every Flip still lands in exactly one bucket. Without a lower bound
// the chart opens at the interval containing the first Flip.
func historyEdges(rangeKey string, start *int64, end int64, first *int64, loc *time.Location) (string, []int64) {
	if rangeKey == "24h" {
		edges := []int64{*start}
		for at := *start; ; {
			local := time.UnixMilli(at).In(loc)
			at += int64(time.Hour/time.Millisecond) - int64(local.Minute())*60_000 - int64(local.Second())*1000 - int64(local.Nanosecond()/1e6)
			if at >= end {
				break
			}
			edges = append(edges, at)
		}
		return "hour", append(edges, end)
	}
	from := start
	if from == nil {
		from = first
	}
	if from == nil || *from >= end {
		return "calendar_day", nil
	}
	firstDate, lastDate := civilDate(*from, loc), civilDate(end-1, loc)
	days := int(lastDate.Sub(firstDate)/(24*time.Hour)) + 1
	interval, align, next := "calendar_day", func(d time.Time) time.Time { return d }, func(d time.Time) time.Time { return d.AddDate(0, 0, 1) }
	switch {
	case days > 3653:
		interval = "calendar_year"
		align = func(d time.Time) time.Time { return time.Date(d.Year(), 1, 1, 0, 0, 0, 0, time.UTC) }
		next = func(d time.Time) time.Time { return d.AddDate(1, 0, 0) }
	case days > 731:
		interval = "calendar_month"
		align = func(d time.Time) time.Time { return time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC) }
		next = func(d time.Time) time.Time { return d.AddDate(0, 1, 0) }
	case days > 92:
		interval = "calendar_week"
		align = func(d time.Time) time.Time { return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7)) }
		next = func(d time.Time) time.Time { return d.AddDate(0, 0, 7) }
	}
	lo := *from
	if start == nil {
		lo = firstInstantOfDate(align(firstDate), loc)
	}
	edges := []int64{lo}
	for d := next(align(firstDate)); ; d = next(d) {
		at := firstInstantOfDate(d, loc)
		if at >= end {
			break
		}
		// A skipped civil date has no instants and gets no bucket.
		if at > edges[len(edges)-1] {
			edges = append(edges, at)
		}
	}
	return interval, append(edges, end)
}

func (s *Server) makeHistoryCursor(characterID, id, sort, direction string, offset int, readAtMs int64) *string {
	b, _ := json.Marshal(historyCursor{Character: characterID, Snapshot: id, Sort: sort, Direction: direction, Offset: offset, ReadAtMs: readAtMs})
	sig := s.historyCursorMAC(b)
	token := base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString(sig)
	return &token
}

func (s *Server) historyCursorMAC(payload []byte) []byte {
	mac := hmac.New(sha256.New, s.security.CSRFKey)
	mac.Write([]byte("history-cursor:v1:"))
	mac.Write(payload)
	return mac.Sum(nil)
}

// historyRequest is the page order and optional cursor; the selection is
// parsed alongside it.
type historyRequest struct {
	Location        *time.Location
	Sort, Direction string
	Cursor          *historyCursor
}

var (
	historyDatePattern   = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	historyItemIDPattern = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
	historyRanges        = []string{"24h", "7d", "30d", "all", "custom"}
)

// parseHistoryRequest returns the selection, the order with its optional
// cursor, and a non-empty detail when the request breaks the grammar. sort
// and direction arrive together or not at all; the default is newest first.
func (s *Server) parseHistoryRequest(r *http.Request) (historySelection, historyRequest, string) {
	sel := historySelection{Range: "7d"}
	request := historyRequest{Location: time.UTC, Sort: "completed_at", Direction: "desc"}
	if requestHasBody(r) {
		return sel, request, "GET /api/history accepts no body."
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return sel, request, "The History query could not be parsed."
	}
	for name, values := range query {
		if !slices.Contains([]string{"range", "start_date", "end_date", "item_id", "query", "sort", "direction", "cursor", "tz"}, name) {
			return sel, request, "GET /api/history does not accept " + strconv.Quote(name) + "."
		}
		if len(values) != 1 {
			return sel, request, strconv.Quote(name) + " may appear once."
		}
	}
	if zone, ok := query["tz"]; ok {
		loc, err := loadHistoryTimezone(zone[0])
		if err != nil {
			return sel, request, "tz must be an IANA time zone name."
		}
		request.Location = loc
	}
	_, hasSort := query["sort"]
	_, hasDirection := query["direction"]
	if hasSort != hasDirection {
		return sel, request, "sort and direction must be sent together."
	}
	if hasSort {
		request.Sort, request.Direction = query.Get("sort"), query.Get("direction")
		if historySorts[request.Sort] == nil || (request.Direction != "asc" && request.Direction != "desc") {
			return sel, request, "sort must be completed_at, item_name, matched_qty, or profit, and direction asc or desc."
		}
	}
	if values, ok := query["range"]; ok {
		if !slices.Contains(historyRanges, values[0]) {
			return sel, request, "range must be 24h, 7d, 30d, all, or custom."
		}
		sel.Range = values[0]
	}
	_, hasStart := query["start_date"]
	_, hasEnd := query["end_date"]
	if sel.Range != "custom" && (hasStart || hasEnd) {
		return sel, request, "start_date and end_date apply only to range=custom."
	}
	if sel.Range == "custom" {
		if !hasStart || !hasEnd {
			return sel, request, "A custom range needs start_date and end_date."
		}
		first, okFirst := parseHistoryDate(query.Get("start_date"))
		last, okLast := parseHistoryDate(query.Get("end_date"))
		if !okFirst || !okLast {
			return sel, request, "Custom dates must be real YYYY-MM-DD dates from 1970 through 9999."
		}
		if last.Before(first) {
			return sel, request, "The custom start date must not be after its end date."
		}
		if int(last.Sub(first)/(24*time.Hour))+1 > historyMaxCustomDates {
			return sel, request, "A custom range may include at most 366 dates; use All for longer reviews."
		}
		startDate, endDate := query.Get("start_date"), query.Get("end_date")
		sel.StartDate, sel.EndDate = &startDate, &endDate
	}
	if values, ok := query["item_id"]; ok {
		id, err := strconv.ParseInt(values[0], 10, 32)
		if !historyItemIDPattern.MatchString(values[0]) || err != nil {
			return sel, request, "item_id must be a positive Grand Exchange item ID."
		}
		item := int(id)
		sel.ItemID = &item
	}
	if values, ok := query["query"]; ok {
		text := strings.TrimSpace(values[0])
		if !utf8.ValidString(text) || text == "" || utf8.RuneCountInString(text) > historyMaxQueryRunes {
			return sel, request, "query must be 1 to 100 characters after trimming."
		}
		sel.Query = &text
	}
	if values, ok := query["cursor"]; ok {
		cursor, ok := s.parseHistoryCursor(values[0])
		if !ok {
			return sel, request, "cursor must be an unmodified next_cursor."
		}
		request.Cursor = &cursor
	}
	return sel, request, ""
}

func (s *Server) parseHistoryCursor(raw string) (historyCursor, bool) {
	var cursor historyCursor
	if len(raw) > 512 {
		return cursor, false
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 2 {
		return cursor, false
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return cursor, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || !hmac.Equal(sig, s.historyCursorMAC(b)) {
		return cursor, false
	}
	if json.Unmarshal(b, &cursor) != nil || cursor.Character == "" || cursor.Snapshot == "" || cursor.Offset <= 0 || cursor.Offset%historyPageSize != 0 || cursor.ReadAtMs <= 0 {
		return historyCursor{}, false
	}
	return cursor, true
}

func parseHistoryDate(raw string) (time.Time, bool) {
	if !historyDatePattern.MatchString(raw) {
		return time.Time{}, false
	}
	date, err := time.Parse(time.DateOnly, raw)
	return date, err == nil && date.Year() >= 1970
}

// matches applies the item selection; query matching is case-insensitive
// over the item name a Flip was recorded with.
func (sel historySelection) matches(itemID int, name string) bool {
	if sel.ItemID != nil && *sel.ItemID != itemID {
		return false
	}
	return sel.Query == nil || strings.Contains(strings.ToLower(name), strings.ToLower(*sel.Query))
}

func snapshotIdentity(owner, characterID, timezone string, evidence journal.HistoryEvidence, sel historySelection, start *int64, end int64) string {
	b, _ := json.Marshal(struct {
		Owner     string
		Character string
		Timezone  string
		Evidence  journal.HistoryEvidence
		Selection historySelection
		Start     *int64
		End       int64
	}{owner, characterID, timezone, evidence, sel, start, end})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// @Summary      Read one owned History snapshot
// @Description  Verified Browser. The Character comes from the path and is resolved inside the caller's Account before the query, any other path record or the body is read: an unknown Character and another Account's get the same 404 not_found. The response names it as character_id. One response contains exact profit, grouped completed sells, cumulative chart buckets, and the caller's historical items from one owned Portfolio read. No body. The requested IANA timezone (UTC by default) resolves the range at the read instant: 24h is the trailing 24 hours; 7d and 30d are that many calendar dates including today; custom is inclusive start_date through end_date (at most 366 dates); all has no lower bound (start_ms is null) and ends at the read instant. Bounds are half-open [start_ms, end_ms). item_id selects one item exactly; query is a trimmed, case-insensitive partial item-name match. Matching covers the complete Portfolio and groups each sell's Matched lots before any filter applies, so earlier buys keep their exact cost. items lists every item with a completed Flip, unaffected by filters. bucket_interval is hour for 24h, otherwise calendar_day, calendar_week, calendar_month, or calendar_year as the span grows; buckets cover the selection contiguously and the last cumulative_profit equals summary.profit. The default order is completed_at desc. Every order sorts the full selected set before paging, then breaks ties by newest completion and sell UUID; sort never changes summary, buckets, or snapshot_id. The authenticated cursor keeps its first page's read instant and is bound to the Account and Character's Portfolio, timezone, selection, sort, and direction: an altered cursor returns 422 invalid_fields; changed evidence, timezone, or selection returns 409 snapshot_invalidated; and an intact cursor sent for another Character, sort or direction returns 422 cursor_mismatch. In each case the client must start without a cursor. Cache-Control: no-store.
// @Tags         flips
// @Produce      json
// @Security     BrowserSession
// @Param        character_id  path  string  true  "Opaque id of one of the caller's Characters"
// @Param        tz query string false "IANA timezone for calendar dates, default UTC"
// @Param        range query string false "Date range, default 7d" Enums(24h, 7d, 30d, all, custom)
// @Param        start_date query string false "Inclusive first local date (YYYY-MM-DD), only and required with range=custom"
// @Param        end_date query string false "Inclusive last local date (YYYY-MM-DD), only and required with range=custom"
// @Param        item_id query integer false "Exact Grand Exchange item ID"
// @Param        query query string false "Case-insensitive partial item name, 1-100 characters after trimming"
// @Param        sort query string false "Sort column; requires direction" Enums(completed_at, item_name, matched_qty, profit)
// @Param        direction query string false "Sort direction; requires sort" Enums(asc, desc)
// @Param        cursor query string false "Opaque cursor from next_cursor, sent with the same selection, sort, and direction"
// @Success      200 {object} HistoryResponseDoc
// @Failure      401 {object} errorBody
// @Failure      403 {object} errorBody
// @Failure      404  {object}  errorBody  "unknown or foreign Character (indistinguishable)"
// @Failure      409 {object} errorBody
// @Failure      422 {object} errorBody
// @Failure      500 {object} errorBody
// @Router       /api/characters/{character_id}/history [get]
func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	j, pf, ok := s.ownedPortfolio(w, r, "could not read History")
	if !ok {
		return
	}
	sel, request, invalid := s.parseHistoryRequest(r)
	if invalid != "" {
		writeError(w, http.StatusUnprocessableEntity, invalid)
		return
	}
	cursor := request.Cursor
	if cursor != nil && (cursor.Character != pf.CharacterID() || cursor.Sort != request.Sort || cursor.Direction != request.Direction) {
		writeErrorCode(w, http.StatusUnprocessableEntity, "cursor_mismatch", "This cursor belongs to another Character or sort. Request the first page.")
		return
	}
	evidence, err := pf.HistoryEvidence(r.Context())
	if err != nil {
		s.logger.Printf("flip web: History evidence: %v", err)
		writeError(w, http.StatusInternalServerError, "could not read History")
		return
	}
	now := nowMS()
	if cursor != nil {
		if cursor.ReadAtMs > now {
			writeErrorCode(w, http.StatusConflict, "snapshot_invalidated", "History changed. Refresh from the first page.")
			return
		}
		now = cursor.ReadAtMs
	}
	loc := request.Location
	start, end := historyRange(sel, now, loc)
	id := snapshotIdentity(string(j.UserID()), pf.CharacterID(), loc.String(), evidence, sel, start, end)
	if cursor != nil && cursor.Snapshot != id {
		writeErrorCode(w, http.StatusConflict, "snapshot_invalidated", "History changed. Refresh from the first page.")
		return
	}
	soldQty := map[string]int64{}
	for _, o := range evidence.Offers {
		if !o.IsBuy {
			soldQty[o.UUID] = o.QtyFilled
		}
	}
	matched := matchHistoryOffers(evidence.Offers, evidence.Overrides, s.taxRules)
	grouped := map[string]*historyFlip{}
	for _, lot := range matched.Lots {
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
	// Owned items come from every grouped Flip before any filter, named as
	// most recently recorded.
	latest := map[int]*historyFlip{}
	flips := make([]historyFlip, 0, len(grouped))
	for _, flip := range grouped {
		if seen := latest[flip.ItemID]; seen == nil || flip.CompletedAtMs > seen.CompletedAtMs || flip.CompletedAtMs == seen.CompletedAtMs && flip.SellUUID < seen.SellUUID {
			latest[flip.ItemID] = flip
		}
		if !matching.InInterval(flip.CompletedAtMs, start, &end) || !sel.matches(flip.ItemID, flip.ItemName) {
			continue
		}
		flip.SoldQty = soldQty[flip.SellUUID]
		flip.UnmatchedQty = max(0, flip.SoldQty-flip.MatchedQty)
		flips = append(flips, *flip)
	}
	items := make([]historyItem, 0, len(latest))
	for id, flip := range latest {
		items = append(items, historyItem{ItemID: id, ItemName: flip.ItemName})
	}
	slices.SortFunc(items, func(a, b historyItem) int {
		if c := strings.Compare(strings.ToLower(a.ItemName), strings.ToLower(b.ItemName)); c != 0 {
			return c
		}
		return a.ItemID - b.ItemID
	})
	sortHistoryFlips(flips, request.Sort, request.Direction)
	var first *int64
	for i := range flips {
		if first == nil || flips[i].CompletedAtMs < *first {
			first = &flips[i].CompletedAtMs
		}
	}
	interval, edges := historyEdges(sel.Range, start, end, first, loc)
	response := historyResponse{CharacterID: pf.CharacterID(), StartMs: start, EndMs: end, Timezone: loc.String(), BucketInterval: interval, Sort: request.Sort, Direction: request.Direction, GeneratedAtMs: now, SnapshotID: id, Filters: sel, Items: items, Buckets: []historyBucket{}, Flips: []historyFlip{}}
	response.Summary.FlipCount = len(flips)
	for i := 0; i+1 < len(edges); i++ {
		response.Buckets = append(response.Buckets, historyBucket{StartMs: edges[i], EndMs: edges[i+1]})
	}
	for _, flip := range flips {
		if flip.UnmatchedQty > 0 {
			response.Completeness.PartialFlipCount++
		}
		response.Summary.Profit += flip.Profit
		response.Summary.MatchedQty += flip.MatchedQty
		response.Summary.BuyCost += flip.BuyCost
		response.Summary.Tax += flip.Tax
		response.Summary.SellRevenueNet += flip.SellRevenueNet
		bucket := sort.Search(len(response.Buckets), func(i int) bool { return response.Buckets[i].EndMs > flip.CompletedAtMs })
		response.Buckets[bucket].Profit += flip.Profit
	}
	var cumulative int64
	for i := range response.Buckets {
		cumulative += response.Buckets[i].Profit
		response.Buckets[i].CumulativeProfit = cumulative
	}
	response.Completeness.Status = "complete"
	for _, unmatched := range [][]matching.Unmatched{matched.UnmatchedBuys, matched.UnmatchedSells} {
		for _, u := range unmatched {
			if !sel.matches(u.ItemID, u.ItemName) {
				continue
			}
			if u.CompletedAtMs == nil {
				response.Completeness.UnknownTimeCount++
			} else if matching.InInterval(*u.CompletedAtMs, start, &end) {
				if u.IsBuy {
					response.Completeness.UnmatchedBuyCount++
				} else {
					response.Completeness.UnmatchedSellCount++
				}
			}
		}
	}
	if response.Completeness.UnmatchedBuyCount+response.Completeness.UnmatchedSellCount+response.Completeness.PartialFlipCount > 0 {
		response.Completeness.Status = "partial"
	}
	if response.Completeness.UnknownTimeCount > 0 {
		response.Completeness.Status = "unknown"
	}
	offset := 0
	if cursor != nil {
		offset = cursor.Offset
	}
	if offset > len(flips) {
		writeErrorCode(w, http.StatusConflict, "snapshot_invalidated", "History page is no longer available. Refresh from the first page.")
		return
	}
	pageEnd := min(offset+historyPageSize, len(flips))
	response.Flips = flips[offset:pageEnd]
	if pageEnd < len(flips) {
		response.NextCursor = s.makeHistoryCursor(pf.CharacterID(), id, request.Sort, request.Direction, pageEnd, now)
	}
	s.refreshLedgerSession(r, w)
	writeJSON(w, http.StatusOK, response)
}

// loadHistoryTimezone accepts named zones independently of the server’s local zone.
func loadHistoryTimezone(name string) (*time.Location, error) {
	if name == "" || name == "Local" {
		return nil, fmt.Errorf("history: timezone %q is not in the platform timezone database", name)
	}
	return time.LoadLocation(name)
}
