package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/tim5wang/godex/internal/services/backend"
)

func registerSessionRoutes(mux *http.ServeMux, service *backend.Service, protected func(http.Handler) http.Handler) {
	// Center-local workspace gate (design decision ⑨). Everything under
	// /sessions operates on THIS instance's own workspace: the operator's local
	// conversations and the agent runs inside them. A tenant principal holds
	// relay_only, so it is refused here — consistently, rather than the previous
	// split where the list and single-session reads were merely `protected` (any
	// authenticated caller) while only create was gated, letting a tenant read and
	// even DELETE sessions it does not own. Node actors stay exempt inside
	// requireCenterExecution, so driving a remote node from the center still works.
	gated := requireCenterExecution(protected)
	mux.Handle("POST /sessions", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleOpenSession(w, r, service)
	})))
	mux.Handle("GET /sessions", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list, err := service.ListSessions(r.Context(), backend.SessionListFilter{
			Channel: strings.TrimSpace(r.URL.Query().Get("channel")),
		})
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, list)
	})))
	mux.Handle("DELETE /sessions/{id}", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := service.DeleteSession(r.Context(), r.PathValue("id")); err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})))
	mux.Handle("PATCH /sessions/{id}/title", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req renameSessionRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		item, err := service.RenameSession(r.Context(), r.PathValue("id"), req.Title)
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, item)
	})))
	mux.Handle("POST /sessions/{id}/fork", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req forkSessionRequest
		if err := decodeJSONAllowEmpty(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		opened, err := service.ForkSession(r.Context(), r.PathValue("id"), backend.ForkRequest{
			TurnID:       strings.TrimSpace(req.TurnID),
			MessageIndex: req.MessageIndex,
			Title:        strings.TrimSpace(req.Title),
		})
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, opened)
	})))
	mux.Handle("POST /sessions/{id}/model", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req setSessionModelRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		view, err := service.SetSessionModelProfileWithReasoning(r.Context(), r.PathValue("id"), strings.TrimSpace(req.ProfileID), strings.TrimSpace(req.ReasoningEffort))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	})))
	// Sets the ACP model override for a session whose template engine routes
	// turns to an external ACP agent (e.g. "acp:dsh"). The value is a raw ACP
	// model id forwarded via the harness's session config "model" option.
	// Sets the ACP reasoning-effort override for a session whose template
	// engine routes turns to an external ACP agent (e.g. "acp:dsh"). The
	// value is a raw ACP config value (e.g. "high") forwarded via the
	// harness's session config "reasoning_effort" option.
	mux.Handle("POST /sessions/{id}/acp-reasoning-effort", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req setSessionACPAgentReasoningEffortRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		view, err := service.SetSessionACPAgentReasoningEffort(r.Context(), r.PathValue("id"), strings.TrimSpace(req.ReasoningEffort))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	})))
	mux.Handle("POST /sessions/{id}/acp-model", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req setSessionACPAgentModelRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		view, err := service.SetSessionACPAgentModel(r.Context(), r.PathValue("id"), strings.TrimSpace(req.Model))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	})))
	mux.Handle("GET /sessions/{id}", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		snapshot, err := service.Snapshot(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		for i, turn := range snapshot.Turns {
			snapshot.Turns[i] = projectSessionTurn(turn)
		}
		projectSessionEvents(snapshot.Timeline)
		writeJSON(w, http.StatusOK, snapshot)
	})))
	mux.Handle("GET /sessions/{id}/context-inspector", gated(sessionContextInspectorHandler(service)))
	mux.Handle("GET /sessions/{id}/context-usage", gated(sessionContextUsageHandler(service)))
	mux.Handle("GET /sessions/{id}/transcript/{ref}", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		messages, err := service.ReadTranscript(r.PathValue("id"), r.PathValue("ref"))
		if err != nil {
			if errors.Is(err, backend.ErrSessionNotFound) || errors.Is(err, backend.ErrTranscriptNotFound) {
				writeError(w, http.StatusNotFound, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ref":      r.PathValue("ref"),
			"messages": messages,
		})
	})))
	mux.Handle("GET /sessions/{id}/ledger", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ledger, err := service.ProjectLedger(r.PathValue("id"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, ledger)
	})))
	mux.Handle("POST /sessions/{id}/ledger", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req updateProjectLedgerRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		ledger, err := service.UpdateProjectLedger(r.PathValue("id"), backend.ProjectLedgerPatch{
			Goal:         req.Goal,
			CurrentPhase: req.CurrentPhase,
			ChangedFiles: req.ChangedFiles,
			Validation:   req.Validation,
			Decisions:    req.Decisions,
			Risks:        req.Risks,
			Blockers:     req.Blockers,
			NextSteps:    req.NextSteps,
		})
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, ledger)
	})))
	mux.Handle("GET /sessions/{id}/timeline", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := 0
		if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 0 {
				writeError(w, http.StatusBadRequest, fmt.Errorf("invalid timeline limit"))
				return
			}
			limit = parsed
		}
		items, err := service.Timeline(r.Context(), r.PathValue("id"), limit)
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		projectSessionEvents(items)
		writeJSON(w, http.StatusOK, items)
	})))
	mux.Handle("GET /sessions/{id}/timeline/page", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		limit := 50
		if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed <= 0 {
				writeError(w, http.StatusBadRequest, fmt.Errorf("invalid timeline limit"))
				return
			}
			limit = parsed
		}
		if raw := strings.TrimSpace(query.Get("cursor")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 0 {
				writeError(w, http.StatusBadRequest, fmt.Errorf("invalid timeline cursor"))
				return
			}
		}
		var types []string
		for _, typ := range strings.Split(query.Get("type"), ",") {
			if typ = strings.TrimSpace(typ); typ != "" {
				types = append(types, typ)
			}
		}
		page, err := service.TimelinePage(r.Context(), r.PathValue("id"), backend.TimelinePageRequest{
			Limit:  limit,
			Cursor: strings.TrimSpace(query.Get("cursor")),
			Types:  types,
			Query:  strings.TrimSpace(query.Get("q")),
			JobID:  strings.TrimSpace(query.Get("job_id")),
			TurnID: strings.TrimSpace(query.Get("turn_id")),
		})
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		projectSessionEvents(page.Items)
		writeJSON(w, http.StatusOK, page)
	})))
	mux.Handle("GET /sessions/{id}/compactions", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		items, err := service.Compactions(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, items)
	})))
}

func sessionContextInspectorHandler(service *backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		inspector, err := service.ContextInspector(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, inspector)
	}
}

func sessionContextUsageHandler(service *backend.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		usage, err := service.ContextUsage(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, usage)
	}
}

func handleOpenSession(w http.ResponseWriter, r *http.Request, service *backend.Service) {
	var req openSessionRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	// Fold the optional workspace_dir into the locator's project_dir
	// metadata so the backend sees a single source of truth.  An
	// explicit locator metadata entry wins when both are set.
	if dir := strings.TrimSpace(req.WorkspaceDir); dir != "" {
		if req.Locator.Metadata == nil {
			req.Locator.Metadata = map[string]string{}
		}
		if strings.TrimSpace(req.Locator.Metadata["project_dir"]) == "" {
			req.Locator.Metadata["project_dir"] = dir
		}
	}
	var opened *backend.OpenedSession
	var err error
	if req.Ref != nil {
		opened, err = service.OpenSessionRef(r.Context(), *req.Ref)
	} else {
		opened, err = service.OpenSession(r.Context(), req.Locator)
	}
	if err != nil {
		writeError(w, statusForSessionError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, opened)
}
