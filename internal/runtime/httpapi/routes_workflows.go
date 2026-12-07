package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/core/background"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/tools"
)

func registerWorkflowRoutes(mux *http.ServeMux, service *backend.Service, protected func(http.Handler) http.Handler) {
	// Center-local workspace gate (design decision ⑨). Everything under
	// /sessions operates on THIS instance's own workspace: the operator's local
	// conversations and the agent runs inside them. A tenant principal holds
	// relay_only, so it is refused here — consistently, rather than the previous
	// split where the list and single-session reads were merely `protected` (any
	// authenticated caller) while only create was gated, letting a tenant read and
	// even DELETE sessions it does not own. Node actors stay exempt inside
	// requireCenterExecution, so driving a remote node from the center still works.
	gated := requireCenterExecution(protected)
	mux.Handle("GET /sessions/{id}/subagents", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		items, err := service.ListSubagents(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, items)
	})))
	mux.Handle("GET /sessions/{id}/subagents/{jobID}", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		item, err := service.GetSubagent(r.Context(), r.PathValue("id"), r.PathValue("jobID"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, item)
	})))
	mux.Handle("GET /sessions/{id}/subagents/{jobID}/review", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		review, err := service.ReviewSubagent(r.Context(), r.PathValue("id"), r.PathValue("jobID"))
		if err != nil {
			writeError(w, statusForSubagentActionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, review)
	})))
	mux.Handle("POST /sessions/{id}/subagents/{jobID}/capabilities/{action}/revoke", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		job, err := service.RevokeSubagentTaskAction(r.Context(), r.PathValue("id"), r.PathValue("jobID"), r.PathValue("action"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, job)
	})))
	mux.Handle("POST /sessions/{id}/subagents/{jobID}/cancel", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		item, err := service.CancelSubagent(r.Context(), r.PathValue("id"), r.PathValue("jobID"))
		if err != nil {
			writeError(w, statusForSubagentActionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, item)
	})))
	mux.Handle("POST /sessions/{id}/subagents/{jobID}/resume", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		item, err := service.ResumeSubagent(r.Context(), r.PathValue("id"), r.PathValue("jobID"))
		if err != nil {
			writeError(w, statusForSubagentActionError(err), err)
			return
		}
		writeJSON(w, http.StatusAccepted, item)
	})))
	mux.Handle("POST /sessions/{id}/subagents/{jobID}/merge", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, err := service.MergeSubagent(r.Context(), r.PathValue("id"), r.PathValue("jobID"))
		if err != nil {
			writeError(w, statusForSubagentActionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})))
	mux.Handle("GET /sessions/{id}/longtasks", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		items, err := service.ListLongTasks(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, items)
	})))
	mux.Handle("POST /sessions/{id}/longtasks", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req agent.LongTaskArgs
		if err := decodeJSONAllowEmpty(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		view, err := service.CreateLongTask(r.Context(), r.PathValue("id"), req)
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusCreated, view)
	})))
	mux.Handle("GET /sessions/{id}/longtasks/{workflowID}", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		view, err := service.GetLongTask(r.Context(), r.PathValue("id"), r.PathValue("workflowID"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	})))
	mux.Handle("POST /sessions/{id}/longtasks/{workflowID}/run", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req agent.LongTaskArgs
		if err := decodeJSONAllowEmpty(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		view, err := service.RunLongTask(r.Context(), r.PathValue("id"), r.PathValue("workflowID"), req)
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	})))
	mux.Handle("POST /sessions/{id}/longtasks/{workflowID}/cancel", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req longTaskNodeRequest
		if err := decodeJSONAllowEmpty(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		var (
			view agent.LongTaskView
			err  error
		)
		if req.CancelAll {
			view, err = service.CancelLongTaskAll(r.Context(), r.PathValue("id"), r.PathValue("workflowID"))
		} else {
			view, err = service.CancelLongTask(r.Context(), r.PathValue("id"), r.PathValue("workflowID"), req.NodeID)
		}
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	})))
	mux.Handle("POST /sessions/{id}/longtasks/{workflowID}/finalize", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req longTaskNodeRequest
		if err := decodeJSONAllowEmpty(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		view, err := service.FinalizeLongTaskStory(r.Context(), r.PathValue("id"), r.PathValue("workflowID"), req.NodeID)
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	})))
	// T12: commit-hash reverse lookup.
	mux.Handle("POST /sessions/{id}/longtasks/{workflowID}/lookup", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req longTaskLookupRequest
		if err := decodeJSONAllowEmpty(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if strings.TrimSpace(req.Commit) == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("missing commit"))
			return
		}
		out, err := service.LookupLongTask(r.Context(), r.PathValue("id"), req.Commit, r.PathValue("workflowID"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})))
	// T12: rollback. Empty reason is allowed; >1024 bytes is rejected.
	mux.Handle("POST /sessions/{id}/longtasks/{workflowID}/rollback", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req longTaskRollbackRequest
		if err := decodeJSONAllowEmpty(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if len(req.Reason) > 1024 {
			writeError(w, http.StatusBadRequest, fmt.Errorf("rollback reason exceeds 1024 bytes (got %d)", len(req.Reason)))
			return
		}
		result, err := service.RollbackLongTaskStory(r.Context(), r.PathValue("id"), r.PathValue("workflowID"), req.NodeID, req.Reason)
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})))
	// T12: explicit lazy GC. Default dry-run; older_than_seconds=0
	// means permanent retention (T12 default).
	mux.Handle("POST /sessions/{id}/longtasks/{workflowID}/gc", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req longTaskGCRequest
		if err := decodeJSONAllowEmpty(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		result, err := service.GCLongTaskArtifacts(r.Context(), r.PathValue("id"), r.PathValue("workflowID"), req.OlderThanSeconds, req.Apply)
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})))
	mux.Handle("GET /sessions/{id}/permissions", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// `?view=audit` returns the observability form: every remembered grant
		// with the `granted_by` that produced it, plus why each still-pending
		// approval would not be remembered. Plain GET keeps returning the bare
		// pending array, because an existing client (web, the watch PRD) decodes
		// exactly that.
		if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("view")), "audit") {
			audit, err := service.PermissionGrantAudit(r.Context(), r.PathValue("id"))
			if err != nil {
				writeError(w, statusForSessionError(err), err)
				return
			}
			writeJSON(w, http.StatusOK, audit)
			return
		}
		items, err := service.PendingPermissions(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, items)
	})))
	mux.Handle("POST /sessions/{id}/permissions/{requestID}/approve", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req permissionApproveRequest
		if err := decodeJSONAllowEmpty(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		scope := tools.PermissionGrantScope(strings.TrimSpace(req.Scope))
		resolution, err := service.ApprovePermission(r.Context(), r.PathValue("id"), r.PathValue("requestID"), scope)
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, resolution)
	})))
	mux.Handle("POST /sessions/{id}/permissions/{requestID}/deny", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req permissionDenyRequest
		if err := decodeJSONAllowEmpty(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		resolution, err := service.DenyPermission(r.Context(), r.PathValue("id"), r.PathValue("requestID"), req.Reason)
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, resolution)
	})))
	// Running background tasks owned by this session. They have no other HTTP
	// surface: the background tool reports results into the conversation, so
	// before this route the Status panel could show LongTasks but not the
	// processes the `background` tool had started in the same conversation.
	//
	// The manager behind this is process-wide, so the handler is session-scoped
	// and the service filters by Task.SessionID; a global list would publish
	// every conversation's commands to any authenticated caller.
	mux.Handle("GET /sessions/{id}/background-tasks", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		items, err := service.ListBackgroundTasks(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, items)
	})))
	// Cancel one running background task of this session, using the manager's
	// existing Cancel semantics (process tree killed, terminal status recorded).
	mux.Handle("POST /sessions/{id}/background-tasks/{taskID}/cancel", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := service.CancelBackgroundTask(r.Context(), r.PathValue("id"), r.PathValue("taskID"))
		if err != nil {
			writeError(w, statusForBackgroundTaskError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"canceled": true})
	})))
	// Captured stdout/stderr of one task of this session.
	//
	// Without this the panel could show that a long task is running but not what
	// it printed, which is the question the owner actually has ("is it stuck, or
	// working?"). Query parameters follow the manager's existing read contract:
	// tail_lines / offset / limit_bytes / query, with no offset and no tail_lines
	// defaulting to the manager's bounded head read.
	//
	// A task owned by another session reports 404 through
	// statusForBackgroundTaskError, for the same enumeration reason as cancel —
	// and here the response body would additionally have been the other
	// conversation's output, so the isolation check is load-bearing, not tidy.
	mux.Handle("GET /sessions/{id}/background-tasks/{taskID}/output", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		opts := background.OutputReadOptions{
			LimitBytes: backgroundOutputLimitBytes(query.Get("limit_bytes")),
			TailLines:  backgroundOutputInt(query.Get("tail_lines")),
			Query:      strings.TrimSpace(query.Get("query")),
		}
		if raw, ok := backgroundOutputOffset(query.Get("offset")); ok {
			opts.Offset = raw
		}
		output, err := service.ReadBackgroundTaskOutput(r.Context(), r.PathValue("id"), r.PathValue("taskID"), opts)
		if err != nil {
			writeError(w, statusForBackgroundTaskError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, output)
	})))
	// Agent templates (talent market): CRUD over builtin/user/package-derived
	// presets selected at session creation time.
}

// backgroundOutputLimitBytes parses limit_bytes, clamping rather than rejecting.
//
// The manager already clamps to 32 KiB default / 512 KiB ceiling, so a client
// asking for 10 MiB gets the ceiling instead of an error: the panel's "read more"
// must not fail because it guessed higher than the server allows. A malformed
// value is treated as absent for the same reason — the poll then still returns a
// bounded tail instead of an empty screen.
func backgroundOutputLimitBytes(raw string) int64 {
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || value <= 0 {
		return 0
	}
	return value
}

// backgroundOutputInt parses a non-negative int query parameter, returning 0
// (meaning "unset") for anything malformed.
func backgroundOutputInt(raw string) int {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 {
		return 0
	}
	return value
}

// backgroundOutputOffset parses offset and reports whether it was present.
//
// The distinction matters: offset=0 is a meaningful request ("read from the
// start") and must not be confused with "no offset given", which the manager
// answers with a bounded head read. Negative values clamp to zero rather than
// erroring, matching readTaskOutput's own handling.
func backgroundOutputOffset(raw string) (int64, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	value, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		return 0, false
	}
	if value < 0 {
		value = 0
	}
	return value, true
}

// statusForBackgroundTaskError maps a background cancel failure to its HTTP form.
//
// A task owned by another session reports not-found, not forbidden: the endpoint
// takes only a task id, and "forbidden" would confirm that the id exists
// somewhere else, turning it into an enumeration oracle across conversations.
func statusForBackgroundTaskError(err error) int {
	if errors.Is(err, background.ErrTaskNotFound) {
		return http.StatusNotFound
	}
	if errors.Is(err, background.ErrTaskNotRunning) {
		return http.StatusConflict
	}
	return statusForSessionError(err)
}
