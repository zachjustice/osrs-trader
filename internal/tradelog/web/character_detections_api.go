package web

// character_detections_api.go is POST /api/character-detections: the
// authenticated Plugin reports the Character logged in to the ordinary game,
// and the server resolves it inside the caller's Account.
//
// The Account comes only from the Plugin Principal. The body carries RuneLite's
// account hash, which is the Character's external binding and nothing more: it
// is parsed into journal.AccountHash, whose formatting is redacted, and is
// never echoed in a response, an error detail or a log line. Credentials,
// Linked devices and Plugin sessions are untouched -- detection names no
// current Character anywhere, so concurrent RuneLite windows on one
// installation may report different Characters.

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// maxCharacterDetectionBodyBytes caps a request: four short members, even
// with a fully escaped name, are far below it.
const maxCharacterDetectionBodyBytes = 4 << 10

// standardProfileType is RuneLite's ordinary-game profile type, the only one
// a Character can be resolved in: Deadman, seasonal and other modes keep
// separate economies.
const standardProfileType = "standard"

// charactersWebsitePath is where an Account holder manages Characters on the
// website. The Plugin joins it to the origin it is connected to, so the
// server never hands a client an absolute URL to open.
const charactersWebsitePath = "/account"

// connectionWebsitePath is the confirmation page for a pending connection;
// its handle follows as the connection query parameter.
const connectionWebsitePath = "/characters/confirm?connection="

const characterDetectionMalformedDetail = "Body must be exactly one JSON object with account_hash, profile_type, " +
	"display_name and membership, and no other fields."

// CharacterDetectionRequestDoc documents the request body for Swagger.
type CharacterDetectionRequestDoc struct {
	// The canonical decimal spelling of RuneLite's account hash: a signed
	// 64-bit integer other than -1, as a JSON string.
	AccountHash string `json:"account_hash" binding:"required" example:"7364519283746501928"`
	// RuneLite's profile type; only "standard" is accepted.
	ProfileType string `json:"profile_type" binding:"required" example:"standard"`
	// The observed display name, or null when none is readable yet.
	DisplayName *string `json:"display_name" binding:"required" example:"Zezima"`
	// The settled membership signal: "member", "f2p" or "unknown".
	Membership string `json:"membership" binding:"required" example:"member" enums:"member,f2p,unknown"`
}

// characterJSON is the Character DTO. It never carries the external binding.
type characterJSON struct {
	AccessDecision         access.Decision       `json:"access_decision" binding:"required"`
	BillingNotice          *access.BillingNotice `json:"billing_notice" binding:"required" extensions:"x-nullable"`
	Allowance              *access.Allowance     `json:"allowance" binding:"required" extensions:"x-nullable"`
	CharacterID            string                `json:"character_id" binding:"required"`
	DisplayLabel           string                `json:"display_label" binding:"required"`
	IsPrimary              bool                  `json:"is_primary" binding:"required"`
	LinkedAtMs             int64                 `json:"linked_at_ms" binding:"required"`
	Membership             string                `json:"membership" binding:"required" enums:"member,f2p,unknown"`
	MembershipObservedAtMs *int64                `json:"membership_observed_at_ms" binding:"required"`
	// active; or inactive as unassigned (a slot it could take now is open),
	// cooldown (every open slot waits on a Reassignment cooldown) or
	// no_capacity (no slot is open, possibly with a blocking cooldown).
	Access   string  `json:"access" binding:"required" enums:"active,unassigned,cooldown,no_capacity"`
	SlotKind *string `json:"slot_kind" binding:"required" enums:"free,purchased"`
	// When a running Reassignment cooldown ends: the held slot's while active,
	// the earliest purchased slot blocking a switch while inactive; null otherwise.
	ReassignmentDeadlineMs *int64 `json:"reassignment_deadline_ms" binding:"required"`
	// The Account's Character capacity: its one free slot before payment,
	// its purchased slots after.
	SlotCapacity int `json:"slot_capacity" binding:"required"`
}

// characterDetectionResponse is the exact 200 body. Character is null exactly
// when the outcome is confirmation_needed, and ConnectionHandle is set exactly
// then; WebsitePath is null exactly when the outcome is assigned.
type characterDetectionResponse struct {
	Outcome   string         `json:"outcome" binding:"required" enums:"assigned,inactive,confirmation_needed"`
	Character *characterJSON `json:"character" binding:"required"`
	// The opaque handle of the pending connection the website confirms.
	ConnectionHandle *string `json:"connection_handle" binding:"required"`
	WebsitePath      *string `json:"website_path" binding:"required"`
}

// @Summary      Resolve the Character logged in to RuneLite
// @Description  Plugin bearer only: a live Plugin session for a verified, active Account, with any scope (like GET /api/me it resolves the caller and needs no capability). A Browser session is 401. No query parameters. Content-Type must be application/json. The body is exactly account_hash (the canonical decimal spelling of RuneLite's account hash as a JSON string: a signed 64-bit integer, no leading zeros, plus sign, whitespace or "-0", and never the unavailable value "-1"; otherwise 422 invalid_account_hash), profile_type (only "standard"; otherwise 422 unsupported_profile_type), display_name (the observed name or null) and membership ("member", "f2p" or "unknown"). Outcomes: a linked Character with an assignment is "assigned"; a linked Character without one is "inactive" with its access state (unassigned, cooldown or no_capacity, with the earliest purchased slot deadline that blocks its switch when one runs) and a website_path, and no assignment changes; an unlinked identity on an Account with no Characters is linked, made the Primary character and assigned the free slot in one transaction ("assigned"), and a retry returns the same Character; an unlinked identity on an Account that already has Characters is "confirmation_needed": nothing is linked or assigned, and a pending connection bound to the Account and to the detected identity, name and membership opens for 30 minutes, named by an opaque connection_handle (only its digest is stored) and a website_path to the confirmation page that carries it. The handle is not proof of ownership or payment: only the Account's verified Browser can confirm it. Of two different first detections racing, exactly one connects and the other needs confirmation. A detection refreshes the display name and membership; a null name and "unknown" membership keep what is stored, and a rename keeps the Character and its assignment. The Character carries access_decision, billing_notice and allowance from the shared advice policy. The account hash never appears in a response. Requests are limited per Account to 30 per minute (burst 10); a limited request is a 429 with Retry-After. Every response is Cache-Control: no-store.
// @Tags         characters
// @Accept       json
// @Produce      json
// @Security     PluginBearer
// @Param        body  body      CharacterDetectionRequestDoc  true  "Detection"
// @Success      200   {object}  characterDetectionResponse
// @Failure      400   {object}  errorBody
// @Failure      401   {object}  errorBody
// @Failure      413   {object}  errorBody
// @Failure      422   {object}  errorBody
// @Failure      429   {object}  errorBody
// @Failure      500   {object}  errorBody
// @Router       /api/character-detections [post]
func (s *Server) handleCharacterDetection(w http.ResponseWriter, r *http.Request, _ pluginAuthInfo) {
	w.Header().Set("Cache-Control", "no-store")
	j, err := s.journalForPrincipal(r.Context())
	if err != nil {
		if errors.Is(err, errNoPrincipal) {
			writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Plugin bearer token is required.")
			return
		}
		s.logger.Printf("flip web: open journal for character detection: %v", err)
		writeError(w, http.StatusInternalServerError, "could not resolve character")
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/character-detections accepts no query parameters")
		return
	}
	if !hasJSONContentType(r) {
		writeError(w, http.StatusUnprocessableEntity, "Content-Type must be application/json.")
		return
	}
	if res := s.limits.detections.Take(string(j.UserID()), time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCharacterDetectionBodyBytes))
	if err != nil {
		status, detail := decodeErrorResponse(err, characterDetectionMalformedDetail)
		writeError(w, status, detail)
		return
	}
	detection, code, detail := decodeCharacterDetection(body)
	if detail != "" {
		writeErrorCode(w, http.StatusUnprocessableEntity, code, detail)
		return
	}
	if !s.settleRenewalGrace(w, r, j, "could not resolve character") {
		return
	}
	detection.NowMs = nowMS()

	result, err := j.Characters().Detect(r.Context(), detection)
	var resp characterDetectionResponse
	if err == nil {
		resp, err = toCharacterDetectionResponse(result)
	}
	if err != nil {
		// The error names no hash: journal errors never carry one, and
		// AccountHash formats as a placeholder.
		s.logger.Printf("flip web: detect character: %v", err)
		writeError(w, http.StatusInternalServerError, "could not resolve character")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// decodeCharacterDetection validates the whole body, returning the error code
// and detail of the first violation. No detail repeats a presented value.
func decodeCharacterDetection(body []byte) (journal.CharacterDetection, string, string) {
	var d journal.CharacterDetection
	if !singleJSONValue(body) {
		return d, "invalid_fields", characterDetectionMalformedDetail
	}
	var rawHash, rawProfile, rawName, rawMembership json.RawMessage
	if err := decodeClosedObject(body, map[string]*json.RawMessage{
		"account_hash": &rawHash, "profile_type": &rawProfile, "display_name": &rawName, "membership": &rawMembership,
	}); err != nil {
		return d, "invalid_fields", characterDetectionMalformedDetail
	}

	hashText, ok := decodeStrictJSONString(rawHash)
	if !ok {
		return d, "invalid_account_hash", "account_hash must be the canonical decimal spelling of RuneLite's account hash, as a JSON string."
	}
	hash, err := journal.ParseAccountHash(hashText)
	if err != nil {
		return d, "invalid_account_hash", "account_hash must be the canonical decimal spelling of a 64-bit integer, and not the unavailable value -1."
	}
	d.AccountHash = hash

	if profile, ok := decodeStrictJSONString(rawProfile); !ok || profile != standardProfileType {
		return d, "unsupported_profile_type", `profile_type must be "standard": only the ordinary game can be resolved to a Character.`
	}

	switch {
	case len(rawName) == 0:
		return d, "invalid_fields", "display_name is required: the observed name, or null."
	case string(rawName) == "null":
	default:
		raw, ok := decodeStrictJSONString(rawName)
		name, valid := journal.NormalizeCharacterDisplayName(raw)
		if !ok || !valid {
			return d, "invalid_fields", "display_name must be null or a name of at most 64 characters without control characters."
		}
		d.DisplayName = name
	}

	membership, ok := decodeStrictJSONString(rawMembership)
	switch m := journal.CharacterMembership(membership); {
	case ok && (m == journal.MembershipMember || m == journal.MembershipF2P || m == journal.MembershipUnknown):
		d.Membership = m
	default:
		return d, "invalid_fields", `membership must be "member", "f2p" or "unknown".`
	}
	return d, "", ""
}

func toCharacterDetectionResponse(result journal.CharacterDetectionResult) (characterDetectionResponse, error) {
	resp := characterDetectionResponse{}
	switch result.Outcome {
	case journal.DetectionAssigned:
		resp.Outcome = "assigned"
	case journal.DetectionInactive:
		resp.Outcome = "inactive"
	default:
		resp.Outcome = "confirmation_needed"
	}
	switch result.Outcome {
	case journal.DetectionAssigned:
	case journal.DetectionConfirmationNeeded:
		handle := string(result.ConnectionHandle)
		path := connectionWebsitePath + url.QueryEscape(handle)
		resp.ConnectionHandle, resp.WebsitePath = &handle, &path
	default:
		path := charactersWebsitePath
		resp.WebsitePath = &path
	}
	if result.Character != nil {
		character, err := toCharacterJSON(*result.Character)
		if err != nil {
			return characterDetectionResponse{}, err
		}
		resp.Character = character
	}
	return resp, nil
}

func toCharacterJSON(c journal.Character) (*characterJSON, error) {
	contract, err := decisionForCharacter(c)
	if err != nil {
		return nil, err
	}
	out := &characterJSON{
		AccessDecision:         contract.AccessDecision,
		BillingNotice:          contract.BillingNotice,
		Allowance:              contract.Allowance,
		CharacterID:            c.CharacterID,
		DisplayLabel:           c.Label(),
		IsPrimary:              c.Primary,
		LinkedAtMs:             c.LinkedAtMs,
		Membership:             string(c.Membership),
		MembershipObservedAtMs: c.MembershipObservedAtMs,
		Access:                 string(c.Access),
		ReassignmentDeadlineMs: c.ReassignmentDeadlineMs,
		SlotCapacity:           c.SlotCapacity,
	}
	if c.SlotKind != "" {
		kind := string(c.SlotKind)
		out.SlotKind = &kind
	}
	return out, nil
}
