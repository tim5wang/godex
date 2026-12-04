package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/tim5wang/godex/internal/services/backend"
)

// Side question (/btw) routes.
//
// These are separate from POST /sessions/{id}/messages on purpose: that route
// submits a turn (queue, lock, journal), and a side question must do none of
// those. Sharing the route would have meant a queue_mode-shaped flag deciding
// whether the request takes the run lock, which is exactly the coupling the
// feature exists to avoid.
func registerSideQueryRoutes(
	mux *http.ServeMux,
	service *backend.Service,
	protected func(http.Handler) http.Handler,
) {
	// requireCenterExecution fails closed on a missing principal: a side
	// question reads conversation context, so it stays behind the same gate as
	// every other /sessions route.
	gated := requireCenterExecution(protected)

	mux.Handle("POST /sessions/{id}/side-query", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req sideQueryRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		question := strings.TrimSpace(req.Question)
		if question == "" && strings.TrimSpace(req.Text) != "" {
			question = strings.TrimSpace(req.Text)
		}
		if question == "" {
			writeError(w, http.StatusBadRequest, errors.New("question required"))
			return
		}
		result, err := service.SubmitSideQuery(r.Context(), r.PathValue("id"), question, backend.SideQueryOptions{
			Source: req.Source,
		})
		if err != nil {
			writeError(w, statusForSideQueryError(err), err)
			return
		}
		writeJSON(w, http.StatusAccepted, result)
	})))

	// Reconnect path. Nothing is journalled, so a client that still holds the id
	// re-fetches here instead of finding the answer in the timeline. An unknown
	// id is a 404 rather than an empty 200: the answer is either retained in
	// memory or genuinely gone, and pretending otherwise would leave the panel
	// waiting forever.
	mux.Handle("GET /sessions/{id}/side-query/{sqID}", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, err := service.SideQuery(r.Context(), r.PathValue("id"), r.PathValue("sqID"))
		if err != nil {
			writeError(w, statusForSideQueryError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})))
}

// statusForSideQueryError maps side-query failures onto HTTP statuses. Busy is
// 429 rather than 503: the limit is per session and the client's correct
// response is to wait for its own side question, not to retry the whole request
// on a schedule.
func statusForSideQueryError(err error) int {
	switch {
	case err == nil:
		return http.StatusOK
	case errors.Is(err, backend.ErrSideQueryNotFound):
		return http.StatusNotFound
	case errors.Is(err, backend.ErrSideQueryBusy):
		return http.StatusTooManyRequests
	case errors.Is(err, backend.ErrRuntimeStopping):
		return http.StatusServiceUnavailable
	default:
		return statusForSessionError(err)
	}
}
