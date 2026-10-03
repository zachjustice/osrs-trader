package web

// preferences_put.go is issue #140's write side of Personal preferences:
// PUT /api/preferences replaces the caller's one record as a complete,
// strictly validated document, guarded by the version the client last read.
//
// The Account comes only from the authenticated Browser Principal; the
// policy layer (PolicyVerifiedBrowser plus the CSRF wrapper at registration)
// refuses every Plugin bearer, anonymous and unverified caller before this
// handler runs. The server never merges fields: a body missing any field, or
// naming an unknown one, is a 422, and a stale version is a 409 that changes
// nothing. A write triggers no market fetch, scheduler wake-up or
// recommendation run. Preference values are never logged.
import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/preferences"
)

// maxPreferencesBodyBytes caps a replacement body. The largest valid
// document is a 1,000-entry blacklist of 19-digit ids, far under this.
const maxPreferencesBodyBytes = 256 << 10

const preferencesBodyMalformedDetail = "Body must be exactly one JSON object holding every preferences field " +
	"(default_horizon_minutes, members, blacklist_ids, min_profit_per_slot, min_net_margin, " +
	"display {theme, timezone}, notifications {fills, sound}) and the version last read, with no unknown fields."

// parseExactInt reads one JSON number that is a plain integer literal that
// fits int64. A fraction, an exponent, a string, null or an overflow is not
// one.
func parseExactInt(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return 0, false
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	return n, err == nil
}

func parseExactBool(raw json.RawMessage) (value, ok bool) {
	switch string(raw) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// parseFiniteNumber reads one JSON number (integer or fractional) into a
// float64. The standard decoder refuses a string, an overflow to infinity and
// anything that is not a number; null is refused here because it would
// otherwise decode as a silent zero.
func parseFiniteNumber(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return 0, false
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return 0, false
	}
	return f, true
}

// decodeRequiredObject decodes raw as one JSON object whose members are
// exactly the keys of fields: an unknown or repeated member, a missing
// member, null, or anything other than an object is an error.
func decodeRequiredObject(data []byte, fields map[string]*json.RawMessage) error {
	if err := decodeClosedObject(data, fields); err != nil {
		return err
	}
	for name, dst := range fields {
		if *dst == nil {
			return errors.New("missing member " + name)
		}
	}
	return nil
}

// decodePreferencesRequest turns a body into the proposed Preferences and the
// version it was based on, or reports false for any shape violation.
func decodePreferencesRequest(body []byte) (p preferences.Preferences, version int64, ok bool) {
	var rawDefault, rawMembers, rawBlacklist, rawProfit, rawMargin, rawDisplay, rawNotifications, rawVersion json.RawMessage
	top := map[string]*json.RawMessage{
		"default_horizon_minutes": &rawDefault, "members": &rawMembers, "blacklist_ids": &rawBlacklist,
		"min_profit_per_slot": &rawProfit, "min_net_margin": &rawMargin,
		"display": &rawDisplay, "notifications": &rawNotifications, "version": &rawVersion,
	}
	if err := decodeRequiredObject(body, top); err != nil {
		return p, 0, false
	}

	horizon, okH := parseExactInt(rawDefault)
	if !okH || int64(int(horizon)) != horizon {
		return p, 0, false
	}
	p.DefaultHorizonMinutes = int(horizon)
	var okM, okP, okG, okV bool
	p.Members, okM = parseExactBool(rawMembers)
	p.MinProfitPerSlot, okP = parseExactInt(rawProfit)
	p.MinNetMargin, okG = parseFiniteNumber(rawMargin)
	version, okV = parseExactInt(rawVersion)
	if !(okM && okP && okG && okV) {
		return p, 0, false
	}

	if len(rawBlacklist) == 0 || rawBlacklist[0] != '[' {
		return p, 0, false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(rawBlacklist, &items); err != nil {
		return p, 0, false
	}
	p.BlacklistIDs = make([]int64, 0, len(items))
	for _, item := range items {
		id, okID := parseExactInt(item)
		if !okID {
			return p, 0, false
		}
		p.BlacklistIDs = append(p.BlacklistIDs, id)
	}

	var rawTheme, rawZone json.RawMessage
	if err := decodeRequiredObject(rawDisplay, map[string]*json.RawMessage{"theme": &rawTheme, "timezone": &rawZone}); err != nil {
		return p, 0, false
	}
	var okT, okZ bool
	p.Display.Theme, okT = decodeStrictJSONString(rawTheme)
	p.Display.Timezone, okZ = decodeStrictJSONString(rawZone)
	if !(okT && okZ) {
		return p, 0, false
	}

	var rawFills, rawSound json.RawMessage
	if err := decodeRequiredObject(rawNotifications, map[string]*json.RawMessage{"fills": &rawFills, "sound": &rawSound}); err != nil {
		return p, 0, false
	}
	var okF, okS bool
	p.Notifications.Fills, okF = parseExactBool(rawFills)
	p.Notifications.Sound, okS = parseExactBool(rawSound)
	if !(okF && okS) {
		return p, 0, false
	}
	return p, version, true
}

// @Summary      Replace the caller's Personal preferences
// @Description  Verified Browser only, requires X-CSRF-Token; every Plugin bearer is refused whatever its scopes, and the Account comes only from the Principal. No query parameters. The body is the COMPLETE write shape plus the version last read: default_horizon_minutes (an integer that is one of available_horizons), members (boolean), blacklist_ids (array of at most 1000 distinct positive integer item ids), min_profit_per_slot (integer 0..2147483647), min_net_margin (number 0..1), display {theme: system|light|dark, timezone: a name in the platform timezone database such as UTC or Europe/London}, notifications {fills, sound} (booleans), version (integer, at least 1). Content-Type must be application/json. An omitted field, an unknown field at any level, a repeated field, trailing JSON, a null or string where another type is expected, a fractional or overflowing integer, or a value outside its bound is a 422 and changes nothing. The server never merges: every field is replaced in one statement, and only when version still equals the stored version, otherwise 409 and nothing changes (refetch with GET and retry). Each success, including one with identical values, increments version by exactly one and sets updated_at_ms from server time. Returns the complete document, the same shape GET returns. No market fetch, scheduler wake-up or recommendation run happens. Every response is Cache-Control: no-store.
// @Tags         preferences
// @Accept       json
// @Produce      json
// @Security     BrowserSession
// @Param        X-CSRF-Token  header    string           true  "token issued by GET /api/auth/csrf"
// @Param        body          body      PreferencesPutDoc true  "complete preferences plus the version last read"
// @Success      200  {object}  PreferencesDoc
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      409  {object}  errorBody
// @Failure      413  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody  "more than 30 writes per minute for this Account; Retry-After says when to retry"
// @Failure      500  {object}  errorBody
// @Router       /api/preferences [put]
func (s *Server) handlePutPreferences(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	j, ok := s.ownedJournal(w, r, "could not save preferences")
	if !ok {
		return
	}
	if !s.takePreferencesWriteBudget(w, j.UserID(), time.Now()) {
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "PUT /api/preferences accepts no query parameters")
		return
	}
	if !hasJSONContentType(r) {
		writeError(w, http.StatusUnprocessableEntity, "Content-Type must be application/json.")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPreferencesBodyBytes))
	if err != nil {
		status, detail := decodeErrorResponse(err, preferencesBodyMalformedDetail)
		writeError(w, status, detail)
		return
	}
	// decodeClosedObject stops at the closing brace; anything after it is
	// trailing JSON and a violation.
	if !singleJSONValue(body) {
		writeError(w, http.StatusUnprocessableEntity, preferencesBodyMalformedDetail)
		return
	}
	proposed, version, ok := decodePreferencesRequest(body)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, preferencesBodyMalformedDetail)
		return
	}
	if version < 1 {
		writeError(w, http.StatusUnprocessableEntity, "version must be at least 1.")
		return
	}
	if err := preferences.Validate(proposed, s.horizonTiers()); err != nil {
		// The message names a rule and the rejected field, and for a bad
		// value quotes only what the caller itself just sent.
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	stored, err := j.Preferences().Replace(r.Context(), version, proposed, nowMS())
	if err != nil {
		var corrupt *journal.CorruptPreferencesError
		switch {
		case errors.Is(err, journal.ErrPreferencesVersionConflict):
			writeError(w, http.StatusConflict, "Preferences changed since you last read them; refetch and retry.")
			return
		case errors.Is(err, journal.ErrPreferencesMissing):
			s.logger.Printf("flip web: integrity error: Account has no preferences row")
		case errors.As(err, &corrupt):
			s.logger.Printf("flip web: integrity error: %v", corrupt)
		default:
			s.logger.Printf("flip web: replace preferences: %v", err)
		}
		writeError(w, http.StatusInternalServerError, "could not save preferences")
		return
	}
	s.refreshLedgerSession(r, w)
	writeJSON(w, http.StatusOK, preferencesResponse{
		Preferences:       stored.Preferences,
		Version:           stored.Version,
		UpdatedAtMs:       stored.UpdatedAtMS,
		AvailableHorizons: s.horizonTiers(),
	})
}

// takePreferencesWriteBudget charges one write against the Account's budget
// (issue #142), answering 429 with Retry-After when it is spent. It runs
// before the body is read, so a refused write never reaches the repository.
func (s *Server) takePreferencesWriteBudget(w http.ResponseWriter, userID auth.UserID, now time.Time) bool {
	if res := s.limits.prefsWrite.Take(string(userID), now); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return false
	}
	return true
}

// singleJSONValue reports whether body is exactly one JSON value with only
// whitespace after it.
func singleJSONValue(body []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	var v json.RawMessage
	if err := dec.Decode(&v); err != nil {
		return false
	}
	_, err := dec.Token()
	return errors.Is(err, io.EOF)
}
