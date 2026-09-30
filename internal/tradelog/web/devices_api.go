package web

// devices_api.go is issue #95's Linked-device visibility and revocation:
// GET /api/devices and DELETE /api/devices/{id}. A device is the durable
// installation identity a Plugin's revocable access periods (Plugin
// sessions) are layered on top of -- see internal/journal/plugin_devices.go
// -- so this file deliberately never returns a Plugin session, code, or
// token, and revoking a device here never deletes it: it tombstones the
// device plus every session/refresh credential minted for it, while keeping
// the device row (and its provenance) so a later re-approval can restore it.
import (
	"errors"
	"net/http"
	"time"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

type deviceJSON struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	CreatedAtMs  int64  `json:"created_at_ms"`
	LastSeenAtMs *int64 `json:"last_seen_at_ms"`
	RevokedAtMs  *int64 `json:"revoked_at_ms"`
}

type devicesResponse struct {
	Devices []deviceJSON `json:"devices"`
}

// @Summary      List Linked devices
// @Description  Browser (pending Accounts included). No query or body. Returns every owned Linked device, revoked ones included, in a deterministic order with only safe timestamps -- never a grant, code, or token.
// @Tags         devices
// @Produce      json
// @Success      200  {object}  DevicesResponseDoc
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Security     BrowserSession
// @Router       /api/devices [get]
func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	if rejectQueryAndBody(w, r, "GET /api/devices") {
		return
	}
	u := principalFromContext(r.Context())
	if u == nil {
		writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Browser session is required.")
		return
	}
	if err := s.commitSession(r.Context(), w); err != nil {
		s.logger.Printf("flip web: refresh session before listing devices: %v", err)
	}
	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for device list: %v", err)
		writeError(w, http.StatusInternalServerError, "could not list devices")
		return
	}
	listed, err := j.PluginDevices().List(r.Context(), u.UserID)
	if err != nil {
		s.logger.Printf("flip web: list devices: %v", err)
		writeError(w, http.StatusInternalServerError, "could not list devices")
		return
	}
	response := devicesResponse{Devices: make([]deviceJSON, 0, len(listed))}
	for _, device := range listed {
		response.Devices = append(response.Devices, deviceJSON{
			ID: device.ID, Name: device.Name, CreatedAtMs: device.CreatedAtMs,
			LastSeenAtMs: device.LastSeenAtMs, RevokedAtMs: device.RevokedAtMs,
		})
	}
	writeJSON(w, http.StatusOK, response)
}

// @Summary      Revoke one Linked device
// @Description  Browser (pending Accounts included), requires X-CSRF-Token. No query or body. Soft-revokes an owned device and every Plugin session/access credential minted for it in one transaction; the device row and its provenance are retained. Missing and foreign identifiers return the same 404.
// @Tags         devices
// @Param        id  path  string  true  "linked device id"
// @Param        X-CSRF-Token  header  string  true  "token issued by GET /api/auth/csrf"
// @Success      204  "no content"
// @Failure      400  {object}  errorBody
// @Failure      401  {object}  errorBody
// @Failure      403  {object}  errorBody
// @Failure      404  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody
// @Failure      500  {object}  errorBody
// @Security     BrowserSession
// @Router       /api/devices/{id} [delete]
func (s *Server) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	if rejectQueryAndBody(w, r, "DELETE /api/devices/{id}") {
		return
	}
	u := principalFromContext(r.Context())
	if u == nil {
		writeErrorCode(w, http.StatusUnauthorized, "authentication_required", "A valid Browser session is required.")
		return
	}
	if result := s.limits.accountMuts.Take(string(u.UserID), time.Now()); !result.Allowed {
		writeRetryAfter(w, result.RetryAfter)
		return
	}
	j, err := s.rawJournal()
	if err != nil {
		s.logger.Printf("flip web: open journal for device revocation: %v", err)
		writeError(w, http.StatusInternalServerError, "could not revoke device")
		return
	}
	err = j.PluginDevices().Revoke(r.Context(), u.UserID, r.PathValue("id"), nowMS())
	if errors.Is(err, journal.ErrNoSuchLinkedDevice) {
		writeErrorCode(w, http.StatusNotFound, "not_found", "Device not found.")
		return
	}
	if err != nil {
		s.logger.Printf("flip web: revoke device: %v", err)
		writeError(w, http.StatusInternalServerError, "could not revoke device")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
