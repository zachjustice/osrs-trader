package web

// client_errors_api.go is the browser's one route to hosted error reporting
// (ADR 0014). The page posts here, never to the provider, so the provider
// sees neither the browser's address nor anything its request carried; the
// relay builds the provider's event from the decoded Report alone.
//
// It is public and takes no CSRF token because a failure report must still
// reach the server when the page could not get one. It refuses a cookie and
// an Authorization header instead of ignoring them: the client sends with
// credentials omitted, so a credential here is a contract violation, and an
// unauthenticated route that never reads one cannot be confused about whose
// report it is.

import (
	"net/http"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/errorreport"
)

// ErrorReports accepts a validated browser failure without waiting for its
// delivery. *errorreport.Relay is the production implementation.
type ErrorReports interface {
	Submit(errorreport.Report) bool
}

// unmatchedRoute is the route identifier for a page outside the registered
// shells; the client never reports the path itself.
const unmatchedRoute = "unmatched"

// @Summary      Report a browser application failure
// @Description  Public relay from the web client to hosted error reporting. The body is closed: kind is render, uncaught or unhandled-rejection; route is a registered page path or "unmatched"; type is one of a fixed set of error names; frames are at most 30 positions in the application's own /assets/*.js bundles, innermost first. No message, URL, query, user, header, storage or console value is accepted, and any unlisted member is refused. The server adds its release and environment and forwards asynchronously; the answer never depends on the provider. A deployment without reporting validates and discards. Requests carrying a cookie or Authorization header, a query string, or a non-JSON body are refused. Budgeted per client address.
// @Tags         client-errors
// @Accept       json
// @Param        body  body  clientErrorReportDoc  true  "the failure"
// @Success      202  "accepted for delivery, or discarded"
// @Failure      400  {object}  errorBody
// @Failure      413  {object}  errorBody
// @Failure      415  {object}  errorBody
// @Failure      422  {object}  errorBody
// @Failure      429  {object}  errorBody
// @Router       /api/client-errors [post]
func (s *Server) handleClientError(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
		writeError(w, http.StatusBadRequest, "This endpoint accepts no credentials.")
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusUnprocessableEntity, "POST /api/client-errors accepts no query parameters")
		return
	}
	if !hasJSONContentType(r) {
		writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json.")
		return
	}
	clientAddr, ok := s.security.resolveClientAddr(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if !ok {
		writeError(w, http.StatusBadRequest, "Request forwarding information is malformed.")
		return
	}
	if res := s.limits.clientErrors.Take(clientAddr.String(), time.Now()); !res.Allowed {
		writeRetryAfter(w, res.RetryAfter)
		return
	}
	report, err := errorreport.Decode(http.MaxBytesReader(w, r.Body, errorreport.MaxBodyBytes), s.isReportedRoute)
	if err != nil {
		status, detail := decodeErrorResponse(err, errorreport.ErrInvalid.Error())
		writeError(w, status, detail)
		return
	}
	if s.errorReports != nil {
		s.errorReports.Submit(report)
	}
	w.WriteHeader(http.StatusAccepted)
}

// isReportedRoute admits exactly the page shells routes() registered.
func (s *Server) isReportedRoute(route string) bool {
	return route == unmatchedRoute || s.pages[route]
}

// clientErrorReportDoc documents errorreport.Report for Swagger.
type clientErrorReportDoc struct {
	Kind   string                `json:"kind" enums:"render,uncaught,unhandled-rejection"`
	Route  string                `json:"route" example:"/login"`
	Type   string                `json:"type" example:"TypeError"`
	Frames []clientErrorFrameDoc `json:"frames"`
}

type clientErrorFrameDoc struct {
	File   string `json:"file" example:"index-Bx1a.js"`
	Line   int    `json:"line" example:"1"`
	Column int    `json:"column" example:"2048"`
}
