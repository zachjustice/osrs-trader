package web

// This file defines documentation-only response shapes for swaggo/swag to
// reflect on. They exist because several handlers serialize a
// map[string]any built ad hoc (no Go struct backs the wire shape) or a type
// with a custom MarshalJSON that diverges from its own struct tags
// (matching.MatchedLot) -- swag's struct-tag reflection can't see either of
// those, so each type here mirrors the actual JSON a handler writes.
// Nothing in the runtime path constructs or returns these types; keep them
// in sync with the handler that documents against them, not the other way
// around.

// TaxConfigDoc documents GET /api/tax-config's response.
type TaxConfigDoc struct {
	TaxRate       float64 `json:"tax_rate"`
	TaxCapPerItem float64 `json:"tax_cap_per_item"`
	TaxMinPrice   float64 `json:"tax_min_price"`
	ExemptItemIDs []int   `json:"exempt_item_ids"`
}

// SessionDoc documents the shared Session response type. This increment
// emits Browser sessions, so kind is always "browser" and device_id is
// always present as null; later Plugin credentials reuse this same shape.
type SessionDoc struct {
	ID           string  `json:"id" binding:"required"`
	Kind         string  `json:"kind" binding:"required" enums:"browser,plugin"`
	DeviceID     *string `json:"device_id" binding:"required" extensions:"x-nullable"`
	Label        string  `json:"label" binding:"required"`
	CreatedAtMs  int64   `json:"created_at_ms" binding:"required"`
	LastSeenAtMs *int64  `json:"last_seen_at_ms" binding:"required" extensions:"x-nullable"`
	ExpiresAtMs  int64   `json:"expires_at_ms" binding:"required"`
	Current      bool    `json:"current" binding:"required"`
}

// SessionsResponseDoc documents GET /api/sessions's exact response wrapper.
type SessionsResponseDoc struct {
	Sessions []SessionDoc `json:"sessions" binding:"required"`
}

// DeviceDoc documents one GET /api/devices row: a Linked device's safe
// projection, revoked ones included. No grant, code, or token data.
type DeviceDoc struct {
	ID           string `json:"id" binding:"required"`
	Name         string `json:"name" binding:"required"`
	CreatedAtMs  int64  `json:"created_at_ms" binding:"required"`
	LastSeenAtMs *int64 `json:"last_seen_at_ms" binding:"required" extensions:"x-nullable"`
	RevokedAtMs  *int64 `json:"revoked_at_ms" binding:"required" extensions:"x-nullable"`
}

// DevicesResponseDoc documents GET /api/devices's exact response wrapper.
type DevicesResponseDoc struct {
	Devices []DeviceDoc `json:"devices" binding:"required"`
}

// LastBuyDoc documents GET /api/last-buy/{item_id}'s exact response: the
// echoed item id and a nullable price, and nothing else.
type LastBuyDoc struct {
	CharacterID  string `json:"character_id" binding:"required"`
	ItemID       int64  `json:"item_id" binding:"required"`
	LastBuyPrice *int64 `json:"last_buy_price" binding:"required" extensions:"x-nullable"`
}

// OfferDoc documents one GET /api/offers row, the Offer type. Every field
// is required in the sense that matters on the wire: a nullable column is
// PRESENT as null, never omitted. spent is the stored observation (zero and
// null both meaningful), independent of price and qty_filled; timestamps
// are Unix milliseconds under their owned-schema `_ms` names. No ownership
// field appears: GET /api/me identifies whose ledger this is.
type OfferDoc struct {
	UUID          string  `json:"uuid" binding:"required"`
	ItemID        int64   `json:"item_id" binding:"required"`
	ItemName      string  `json:"item_name" binding:"required"`
	IsBuy         bool    `json:"is_buy" binding:"required"`
	Price         int64   `json:"price" binding:"required"`
	QtyFilled     int64   `json:"qty_filled" binding:"required"`
	QtyTotal      int64   `json:"qty_total" binding:"required"`
	Slot          *int64  `json:"slot" binding:"required" extensions:"x-nullable"`
	State         string  `json:"state" binding:"required"`
	CompletedAtMs *int64  `json:"completed_at_ms" binding:"required" extensions:"x-nullable"`
	PostedAtMs    *int64  `json:"posted_at_ms" binding:"required" extensions:"x-nullable"`
	ImportedAtMs  int64   `json:"imported_at_ms" binding:"required"`
	Spent         *int64  `json:"spent" binding:"required" extensions:"x-nullable"`
	Override      *string `json:"override" binding:"required" enums:"not_flip,force_flip" extensions:"x-nullable"`
}

// OffersResponseDoc documents GET /api/characters/{character_id}/offers's
// exact response: the Character and its ledger rows, [] when there are none.
type OffersResponseDoc struct {
	CharacterID string     `json:"character_id" binding:"required"`
	Offers      []OfferDoc `json:"offers" binding:"required"`
}

// PushOffersResultDoc documents POST /api/offers's response.
type PushOffersResultDoc struct {
	CharacterID string `json:"character_id" binding:"required"`
	Accepted    int    `json:"accepted"`
	Unresolved  int    `json:"unresolved"`
}

// ParentDoc documents one normalized Parent Offer in POST /api/offers.
// Every field is required; slot, completed_at_ms and posted_at_ms are
// present but nullable, and spent may be omitted.
type ParentDoc struct {
	UUID          string `json:"uuid" minLength:"1" maxLength:"128"`
	Origin        string `json:"origin" enums:"posted,adopted,imported"`
	ItemID        int64  `json:"item_id"`
	ItemName      string `json:"item_name" minLength:"1" maxLength:"256"`
	IsBuy         bool   `json:"is_buy"`
	Price         int64  `json:"price"`
	QtyFilled     int64  `json:"qty_filled"`
	QtyTotal      int64  `json:"qty_total"`
	Slot          *int64 `json:"slot"`
	State         string `json:"state" enums:"BUYING,SELLING,BOUGHT,SOLD,CANCELLED_BUY,CANCELLED_SELL"`
	CompletedAtMs *int64 `json:"completed_at_ms"`
	PostedAtMs    *int64 `json:"posted_at_ms"`
	Spent         *int64 `json:"spent,omitempty"`
}

// OfferUploadRequestDoc documents POST /api/offers's request body.
type OfferUploadRequestDoc struct {
	Offers []ParentDoc `json:"offers"`
}

// OfferObservationDoc documents one immutable, cumulative Offer Observation
// in POST /api/offer-observations. qty_filled and spent are cumulative totals,
// never deltas. kind posted and fill_change require an open state, terminal a
// terminal one; the state must match the Parent's side. offer_seq is
// device-local: unique per (Account, Linked device, Offer). observed_at_ms is
// the client's own clock, preserved exactly.
//
// kind departed records that the Offer left its slot: a permanent fact
// separate from how the Offer ended. It may omit qty_filled (and spent), takes
// any state matching the Parent's side, sets only the departed fact and never
// changes fill, spend, state or timestamps; terminal evidence arriving later
// still merges. A departure is never counted as progress evidence.
type OfferObservationDoc struct {
	EventID      string `json:"event_id" binding:"required" minLength:"1" maxLength:"128"`
	OfferUUID    string `json:"offer_uuid" binding:"required" minLength:"1" maxLength:"128"`
	OfferSeq     int64  `json:"offer_seq" binding:"required" minimum:"0" maximum:"9007199254740991"`
	ObservedAtMs int64  `json:"observed_at_ms" binding:"required" minimum:"0" maximum:"9007199254740991"`
	QtyFilled    *int64 `json:"qty_filled,omitempty" extensions:"x-nullable" minimum:"0" maximum:"9007199254740991"`
	Spent        *int64 `json:"spent,omitempty" extensions:"x-nullable" minimum:"0" maximum:"9007199254740991"`
	State        string `json:"state" binding:"required" enums:"BUYING,SELLING,BOUGHT,SOLD,CANCELLED_BUY,CANCELLED_SELL"`
	Kind         string `json:"kind" binding:"required" enums:"posted,fill_change,snapshot,terminal,departed"`
}

// SlotOccupancyDoc is one slot of GET /api/slots: the Offers believed to
// occupy it. An empty list is an empty slot; more than one entry means a
// departure is missing.
type SlotOccupancyDoc struct {
	Slot   int         `json:"slot" binding:"required" minimum:"0" maximum:"7"`
	Offers []ParentDoc `json:"offers" binding:"required"`
}

// SlotsResponseDoc documents GET /api/slots's response: exactly eight
// entries, ordered slot 0 through 7.
type SlotsResponseDoc struct {
	CharacterID string             `json:"character_id" binding:"required"`
	Slots       []SlotOccupancyDoc `json:"slots" binding:"required,min=8,max=8"`
}

// OfferObservationBatchRequestDoc documents POST /api/offer-observations's
// request: every member is required, nothing else is accepted, and the
// envelope carries at most 1,000 Parents, 5,000 Observations and 1 MiB.
type OfferObservationBatchRequestDoc struct {
	BatchID      string                `json:"batch_id" binding:"required" minLength:"1" maxLength:"128"`
	SentAtMs     int64                 `json:"sent_at_ms" binding:"required" minimum:"0" maximum:"9007199254740991"`
	Offers       []ParentDoc           `json:"offers" binding:"required,max=1000"`
	Observations []OfferObservationDoc `json:"observations" binding:"required,max=5000"`
}

// UnresolvedObservationDoc names one retained but untrusted event: it is also
// in acknowledged_event_ids, and is excluded from derived results.
type UnresolvedObservationDoc struct {
	EventID string `json:"event_id" binding:"required"`
	Reason  string `json:"reason" binding:"required" enums:"identity_mismatch,inconsistent_progress,ambiguous_duplicate"`
}

// RejectedObservationDoc names one permanently refused event and why: it was
// not stored and must not be retried. event_id is "" when the malformed
// Observation carried none.
type RejectedObservationDoc struct {
	EventID string `json:"event_id" binding:"required"`
	Reason  string `json:"reason" binding:"required"`
}

// OfferObservationBatchResponseDoc is the durable acknowledgement, returned
// only after commit, in input order and one result per event_id.
type OfferObservationBatchResponseDoc struct {
	CharacterID          string                     `json:"character_id" binding:"required"`
	BatchID              string                     `json:"batch_id" binding:"required"`
	AcknowledgedEventIDs []string                   `json:"acknowledged_event_ids" binding:"required"`
	UnresolvedEvents     []UnresolvedObservationDoc `json:"unresolved_events" binding:"required"`
	RejectedEvents       []RejectedObservationDoc   `json:"rejected_events" binding:"required"`
}

// DecisionRequestDoc documents POST /api/decisions's request body: exactly
// these eight required fields. The decision time and a Plugin's Linked device
// are the server's, never read from the body, and offer_uuid is never accepted
// here.
type DecisionRequestDoc struct {
	// DecisionID is unique per Account: nonblank valid UTF-8, at most 128 bytes.
	DecisionID string `json:"decision_id" binding:"required" example:"operator-click-uuid"`
	// RecommendationID is the opaque Recommendation identity
	// POST /api/recommendations returned, echoed back unchanged. It is a
	// database-allocated integer with no time meaning; never derive a
	// timestamp from it.
	RecommendationID int64 `json:"recommendation_id" binding:"required" minimum:"1"`
	// ItemID must be an item that Recommendation returned as a Suggestion.
	ItemID int64  `json:"item_id" binding:"required" minimum:"1"`
	Action string `json:"action" binding:"required" enums:"accept,skip" example:"accept"`
	// Buy, Sell and Qty are the on-screen values: Buy and Sell equal the
	// saved Suggestion's, Qty is from 0 up to its quantity.
	Buy  int64 `json:"buy" binding:"required" minimum:"0"`
	Sell int64 `json:"sell" binding:"required" minimum:"0"`
	Qty  int64 `json:"qty" binding:"required" minimum:"0"`
	// NetUnit is a finite number equal to the saved Suggestion's net_unit.
	NetUnit float64 `json:"net_unit" binding:"required"`
}

// SetOverrideRequestDoc documents PUT /api/overrides/{uuid}'s request body:
// exactly one object with exactly one required field. Unknown fields --
// including any attempt to name an owner -- are rejected, not ignored.
type SetOverrideRequestDoc struct {
	Override *string `json:"override" binding:"required" enums:"not_flip,force_flip" extensions:"x-nullable" example:"not_flip"`
}

// SetOverrideResultDoc documents PUT /api/overrides/{uuid}'s exact response:
// the target uuid and the accepted nullable override.
type SetOverrideResultDoc struct {
	CharacterID string  `json:"character_id" binding:"required"`
	UUID        string  `json:"uuid" binding:"required"`
	Override    *string `json:"override" binding:"required" enums:"not_flip,force_flip" extensions:"x-nullable"`
}

// MatchedLotDoc is the Lot type: matching.MatchedLot's actual wire
// shape (its MarshalJSON flattens stored fields plus derived money fields),
// which diverges from matching.MatchedLot's own struct tags. Every field is
// present; the three nullable ones are null when unknown.
type MatchedLotDoc struct {
	ItemID            int    `json:"item_id" binding:"required"`
	ItemName          string `json:"item_name" binding:"required"`
	Qty               int64  `json:"qty" binding:"required"`
	BuyPrice          int64  `json:"buy_price" binding:"required"`
	SellPrice         int64  `json:"sell_price" binding:"required"`
	BuyPostedAtMs     *int64 `json:"buy_posted_at_ms" binding:"required" extensions:"x-nullable"`
	BuyCompletedAtMs  *int64 `json:"buy_completed_at_ms" binding:"required" extensions:"x-nullable"`
	SellCompletedAtMs int64  `json:"sell_completed_at_ms" binding:"required"`
	BuyUUID           string `json:"buy_uuid" binding:"required"`
	SellUUID          string `json:"sell_uuid" binding:"required"`
	BuyCost           int64  `json:"buy_cost" binding:"required"`
	Tax               int64  `json:"tax" binding:"required"`
	SellRevenueNet    int64  `json:"sell_revenue_net" binding:"required"`
	Profit            int64  `json:"profit" binding:"required"`
	StandingMs        *int64 `json:"standing_ms" binding:"required" extensions:"x-nullable"`
}

// HistoryFlipDoc describes the exact grouped sell returned by History.
type HistoryFlipDoc struct {
	SellUUID       string          `json:"sell_uuid" binding:"required"`
	ItemID         int             `json:"item_id" binding:"required"`
	ItemName       string          `json:"item_name" binding:"required"`
	CompletedAtMs  int64           `json:"completed_at_ms" binding:"required"`
	MatchedQty     int64           `json:"matched_qty" binding:"required"`
	SoldQty        int64           `json:"sold_qty" binding:"required"`
	UnmatchedQty   int64           `json:"unmatched_qty" binding:"required"`
	Profit         int64           `json:"profit" binding:"required"`
	BuyCost        int64           `json:"buy_cost" binding:"required"`
	Tax            int64           `json:"tax" binding:"required"`
	SellRevenueNet int64           `json:"sell_revenue_net" binding:"required"`
	Lots           []MatchedLotDoc `json:"lots" binding:"required"`
}

// HistoryFiltersDoc echoes the selection a History response answers.
type HistoryFiltersDoc struct {
	Range     string  `json:"range" binding:"required" enums:"24h,7d,30d,all,custom"`
	StartDate *string `json:"start_date" binding:"required" extensions:"x-nullable"`
	EndDate   *string `json:"end_date" binding:"required" extensions:"x-nullable"`
	ItemID    *int    `json:"item_id" binding:"required" extensions:"x-nullable"`
	Query     *string `json:"query" binding:"required" extensions:"x-nullable"`
}

// HistoryItemDoc is one item from the caller's completed Flips.
type HistoryItemDoc struct {
	ItemID   int    `json:"item_id" binding:"required"`
	ItemName string `json:"item_name" binding:"required"`
}

// HistoryBucketDoc is one half-open chart interval; cumulative_profit runs
// from zero at the first bucket's start through this bucket's end.
type HistoryBucketDoc struct {
	StartMs          int64 `json:"start_ms" binding:"required"`
	EndMs            int64 `json:"end_ms" binding:"required"`
	Profit           int64 `json:"profit" binding:"required"`
	CumulativeProfit int64 `json:"cumulative_profit" binding:"required"`
}

type HistoryResponseDoc struct {
	CharacterID    string              `json:"character_id" binding:"required"`
	StartMs        *int64              `json:"start_ms" binding:"required" extensions:"x-nullable"`
	EndMs          int64               `json:"end_ms" binding:"required"`
	Timezone       string              `json:"timezone" binding:"required"`
	BucketInterval string              `json:"bucket_interval" binding:"required" enums:"hour,calendar_day,calendar_week,calendar_month,calendar_year"`
	Sort           string              `json:"sort" binding:"required" enums:"completed_at,item_name,matched_qty,profit"`
	Direction      string              `json:"direction" binding:"required" enums:"asc,desc"`
	GeneratedAtMs  int64               `json:"generated_at_ms" binding:"required"`
	SnapshotID     string              `json:"snapshot_id" binding:"required"`
	Filters        HistoryFiltersDoc   `json:"filters" binding:"required"`
	Summary        historySummary      `json:"summary" binding:"required"`
	Completeness   historyCompleteness `json:"completeness" binding:"required"`
	Items          []HistoryItemDoc    `json:"items" binding:"required"`
	Buckets        []HistoryBucketDoc  `json:"buckets" binding:"required"`
	Flips          []HistoryFlipDoc    `json:"flips" binding:"required"`
	NextCursor     *string             `json:"next_cursor" binding:"required" extensions:"x-nullable"`
}

// ItemSummaryDoc is the ItemSummary type (Totals plus item_id,
// item_name and lots), mirroring matching.ItemSummary with Lots pointed at
// MatchedLotDoc so its nested shape is accurate too.
type ItemSummaryDoc struct {
	ItemID   int             `json:"item_id" binding:"required"`
	ItemName string          `json:"item_name" binding:"required"`
	Qty      int64           `json:"qty" binding:"required"`
	Profit   int64           `json:"profit" binding:"required"`
	BuyCost  int64           `json:"buy_cost" binding:"required"`
	Tax      int64           `json:"tax" binding:"required"`
	Lots     []MatchedLotDoc `json:"lots" binding:"required"`
	LotCount int             `json:"lot_count" binding:"required"`
}

// TotalsDoc is the Totals type, mirroring matching.Totals.
type TotalsDoc struct {
	Qty      int64 `json:"qty" binding:"required"`
	Profit   int64 `json:"profit" binding:"required"`
	BuyCost  int64 `json:"buy_cost" binding:"required"`
	Tax      int64 `json:"tax" binding:"required"`
	LotCount int   `json:"lot_count" binding:"required"`
}

// SummaryResultDoc mirrors matching.SummaryResult, GET /api/flips's exact
// response, with the corrected nested MatchedLot shape.
type SummaryResultDoc struct {
	CharacterID string           `json:"character_id" binding:"required"`
	Items       []ItemSummaryDoc `json:"items" binding:"required"`
	Totals      TotalsDoc        `json:"totals" binding:"required"`
}

// DayDoc is the Day type, mirroring matching.Day: one calendar day
// (YYYY-MM-DD) in the request's tz of the dense series.
type DayDoc struct {
	Date          string `json:"date" binding:"required" example:"2026-08-01"`
	FlipProfit    int64  `json:"flip_profit" binding:"required"`
	NonFlipIncome int64  `json:"non_flip_income" binding:"required"`
	NonFlipSpend  int64  `json:"non_flip_spend" binding:"required"`
}

// TimeseriesDoc mirrors matching.Timeseries, GET /api/timeseries's exact
// response. The two unrecognized totals are all-history and never dated.
type TimeseriesDoc struct {
	CharacterID        string   `json:"character_id" binding:"required"`
	Days               []DayDoc `json:"days" binding:"required"`
	UnrecognizedIncome int64    `json:"unrecognized_income" binding:"required"`
	UnrecognizedSpend  int64    `json:"unrecognized_spend" binding:"required"`
}

// TopItemsDoc documents GET /api/top-items's exact response.
type TopItemsDoc struct {
	CharacterID string       `json:"character_id" binding:"required"`
	Items       []TopItemDoc `json:"items" binding:"required"`
}

// TopItemDoc is the TopItem type (Totals plus item_id, item_name and
// the two nullable ratios), mirroring matching.TopItem.
type TopItemDoc struct {
	ItemID        int      `json:"item_id" binding:"required"`
	ItemName      string   `json:"item_name" binding:"required"`
	Qty           int64    `json:"qty" binding:"required"`
	Profit        int64    `json:"profit" binding:"required"`
	BuyCost       int64    `json:"buy_cost" binding:"required"`
	Tax           int64    `json:"tax" binding:"required"`
	LotCount      int      `json:"lot_count" binding:"required"`
	ROI           *float64 `json:"roi" binding:"required" extensions:"x-nullable"`
	ProfitPerUnit *float64 `json:"profit_per_unit" binding:"required" extensions:"x-nullable"`
}

// PreferencesDisplayDoc documents the display member of GET /api/preferences.
type PreferencesDisplayDoc struct {
	Theme    string `json:"theme" binding:"required" enums:"system,light,dark"`
	Timezone string `json:"timezone" binding:"required"`
}

// PreferencesNotificationsDoc documents the notifications member of
// GET /api/preferences.
type PreferencesNotificationsDoc struct {
	Fills bool `json:"fills" binding:"required"`
	Sound bool `json:"sound" binding:"required"`
}

// PreferencesDoc documents GET /api/preferences's exact response: the complete
// write shape, then the server-owned version, updated_at_ms and the
// available_horizons copy of the configured tiers.
type PreferencesDoc struct {
	DefaultHorizonMinutes int                         `json:"default_horizon_minutes" binding:"required"`
	BlacklistIDs          []int64                     `json:"blacklist_ids" binding:"required"`
	MinProfitPerSlot      int64                       `json:"min_profit_per_slot" binding:"required"`
	MinNetMargin          float64                     `json:"min_net_margin" binding:"required"`
	Display               PreferencesDisplayDoc       `json:"display" binding:"required"`
	Notifications         PreferencesNotificationsDoc `json:"notifications" binding:"required"`
	Version               int64                       `json:"version" binding:"required"`
	UpdatedAtMs           int64                       `json:"updated_at_ms" binding:"required"`
	AvailableHorizons     []int                       `json:"available_horizons" binding:"required"`
}

// PreferencesPutDoc documents PUT /api/preferences's exact request body: the
// complete write shape plus the version the client last read. Every member is
// required; none may be omitted, null, or of another JSON type.
type PreferencesPutDoc struct {
	DefaultHorizonMinutes int                         `json:"default_horizon_minutes" binding:"required"`
	BlacklistIDs          []int64                     `json:"blacklist_ids" binding:"required" maxItems:"1000"`
	MinProfitPerSlot      int64                       `json:"min_profit_per_slot" binding:"required" minimum:"0" maximum:"2147483647"`
	MinNetMargin          float64                     `json:"min_net_margin" binding:"required" minimum:"0" maximum:"1"`
	Display               PreferencesDisplayDoc       `json:"display" binding:"required"`
	Notifications         PreferencesNotificationsDoc `json:"notifications" binding:"required"`
	Version               int64                       `json:"version" binding:"required" minimum:"1"`
}

// RecommendationRequestDoc documents POST /api/recommendations's exact
// body. The handler decodes the body member by member (decodeClosedObject)
// rather than into this type, so it exists only for swag to reflect on.
// skip and holding are sets of positive item ids; a repeated id is a 422.
type RecommendationRequestDoc struct {
	ActiveOffers   []activeOffer `json:"active_offers" binding:"required,max=8"`
	Gold           int64         `json:"gold" binding:"required" minimum:"0" maximum:"9007199254740991"`
	Slots          int           `json:"slots" binding:"required" minimum:"0" maximum:"8"`
	Membership     string        `json:"membership" binding:"required" enums:"member,f2p"`
	F2PWorld       bool          `json:"f2p_world" binding:"required"`
	Skip           []int64       `json:"skip,omitempty" binding:"max=1000"`
	Holding        []int64       `json:"holding,omitempty" binding:"max=1000"`
	HorizonMinutes int           `json:"horizon_minutes,omitempty"`
}

// HealthDoc documents GET /health. admin is present only for a verified,
// active administrator Browser; everyone else receives http and db alone.
type HealthDoc struct {
	HTTP  string          `json:"http" binding:"required" enums:"ok"`
	DB    string          `json:"db" binding:"required" enums:"ok,unavailable"`
	Admin *HealthAdminDoc `json:"admin,omitempty"`
}

// HealthAdminDoc is GET /health's administrator detail.
type HealthAdminDoc struct {
	Scheduler         string `json:"scheduler" binding:"required" enums:"ok,disabled,starting,failing,stalled"`
	Market            string `json:"market" binding:"required" enums:"ok,disabled,not_ready,scheduler_error,partial_tick,stale"`
	LastScoredAtMs    *int64 `json:"last_scored_at_ms" binding:"required" extensions:"x-nullable"`
	TickStartedAtMs   *int64 `json:"tick_started_at_ms" binding:"required" extensions:"x-nullable"`
	TickCompletedAtMs *int64 `json:"tick_completed_at_ms" binding:"required" extensions:"x-nullable"`
	LatestMarketAtMs  *int64 `json:"latest_market_at_ms" binding:"required" extensions:"x-nullable"`
	MailConfigured    bool   `json:"mail_configured" binding:"required"`
}
