package httpapi

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/services/commands"
)

func registerTurnRoutes(
	mux *http.ServeMux,
	manager *config.Manager,
	service *backend.Service,
	protected func(http.Handler) http.Handler,
) {
	// Center-local workspace gate (design decision ⑨). Everything under
	// /sessions operates on THIS instance's own workspace: the operator's local
	// conversations and the agent runs inside them. A tenant principal holds
	// relay_only, so it is refused here — consistently, rather than the previous
	// split where the list and single-session reads were merely `protected` (any
	// authenticated caller) while only create was gated, letting a tenant read and
	// even DELETE sessions it does not own. Node actors stay exempt inside
	// requireCenterExecution, so driving a remote node from the center still works.
	gated := requireCenterExecution(protected)
	mux.Handle("POST /sessions/{id}/messages", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req submitMessageRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		envelope := req.Envelope
		if strings.TrimSpace(envelope.Text) == "" && strings.TrimSpace(req.Text) != "" {
			envelope = message.NewRuntimeEnvelope(message.SourceGateway, r.PathValue("id"), req.Sender, req.Text, time.Now(), nil)
		}
		if strings.TrimSpace(envelope.BodyText()) == "" && len(envelope.Attachments) == 0 {
			writeError(w, http.StatusBadRequest, fmt.Errorf("message text or attachments required"))
			return
		}
		ref := backend.SessionRef{SessionID: r.PathValue("id")}
		principal, _ := PrincipalFromContext(r.Context())
		ctx := r.Context()
		if principal.AuthMethod == AuthMethodRelayTrust {
			ctx = conversation.WithGatewayRelayAuth(ctx, manager.Current().Control.CenterURL, bearerValue(r))
		}
		result, err := service.SubmitTurn(ctx, ref, envelope, backend.TurnOptions{
			Entrypoint:          backend.TurnEntrypointHTTP,
			QueueMode:           backend.QueueMode(req.QueueMode),
			AllowTemplateDrafts: principal.IsHumanOperator(),
		})
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusAccepted, result)
	})))
	mux.Handle("GET /sessions/{id}/turns/{turnID}", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, err := requestSessionRef(r)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		record, err := service.GetTurnRef(r.Context(), ref, r.PathValue("turnID"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, projectSessionTurn(*record))
	})))
	mux.Handle("GET /sessions/{id}/turns/{turnID}/flow-deliveries/{runID}", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		run, err := service.GetTurnFlowDelivery(r.Context(), r.PathValue("id"), r.PathValue("turnID"), r.PathValue("runID"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, run)
	})))
	mux.Handle("POST /sessions/{id}/turns/{turnID}/capabilities/revoke", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query["action"]) > 1 {
			writeError(w, http.StatusBadRequest, fmt.Errorf("expected at most one valid action"))
			return
		}
		if query.Has("action") {
			action := strings.TrimSpace(query.Get("action"))
			if action == "" {
				writeError(w, http.StatusBadRequest, fmt.Errorf("action is required"))
				return
			}
			summary, err := service.RevokeTurnCapability(r.Context(), r.PathValue("id"), r.PathValue("turnID"), action)
			if err != nil {
				writeError(w, statusForSessionError(err), err)
				return
			}
			writeJSON(w, http.StatusOK, summary)
			return
		}
		summary, err := service.RevokeTurnCapabilities(r.Context(), r.PathValue("id"), r.PathValue("turnID"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, summary)
	})))
	mux.Handle("POST /sessions/{id}/turns/{turnID}/cancel", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, err := service.CancelTurn(r.Context(), r.PathValue("id"), r.PathValue("turnID"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})))
	mux.Handle("POST /sessions/{id}/queued/{queueID}/cancel", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, err := service.CancelQueuedTurn(r.Context(), r.PathValue("id"), r.PathValue("queueID"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})))
	mux.Handle("POST /sessions/{id}/queued/{queueID}/steer", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, err := service.SteerQueuedTurn(r.Context(), r.PathValue("id"), r.PathValue("queueID"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusAccepted, result)
	})))
	mux.Handle("POST /sessions/{id}/turns/{turnID}/retry", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, err := service.RetryTurnAsync(r.Context(), r.PathValue("id"), r.PathValue("turnID"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusAccepted, result)
	})))
	mux.Handle("POST /sessions/{id}/turns/{turnID}/resume", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, err := service.ResumeTurnAsync(r.Context(), r.PathValue("id"), r.PathValue("turnID"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		writeJSON(w, http.StatusAccepted, result)
	})))
	mux.Handle("POST /sessions/{id}/attachments", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, backend.MaxAttachmentUploadBytes()+(1<<20))
		if err := r.ParseMultipartForm(64 << 20); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		if r.MultipartForm == nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("no multipart files uploaded"))
			return
		}

		var uploaded []message.AttachmentRef
		for _, files := range r.MultipartForm.File {
			for _, header := range files {
				file, err := header.Open()
				if err != nil {
					writeError(w, http.StatusBadRequest, err)
					return
				}
				attachment, err := service.StoreAttachment(r.Context(), r.PathValue("id"), backend.AttachmentUpload{
					Name:     header.Filename,
					MIMEType: header.Header.Get("Content-Type"),
					Reader:   file,
				})
				closeErr := file.Close()
				if err != nil {
					writeError(w, statusForSessionError(err), err)
					return
				}
				if closeErr != nil {
					writeError(w, http.StatusInternalServerError, closeErr)
					return
				}
				uploaded = append(uploaded, attachment)
			}
		}
		if len(uploaded) == 0 {
			writeError(w, http.StatusBadRequest, fmt.Errorf("no files uploaded"))
			return
		}
		writeJSON(w, http.StatusOK, attachmentListResponse{Attachments: uploaded})
	})))
	mux.Handle("GET /sessions/{id}/attachments/{attachmentID}", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attachment, absolutePath, err := service.ResolveAttachment(r.PathValue("id"), r.PathValue("attachmentID"))
		if err != nil {
			writeError(w, statusForSessionError(err), err)
			return
		}
		if attachment.MIMEType != "" {
			w.Header().Set("Content-Type", attachment.MIMEType)
		}
		if attachment.Name != "" {
			w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": attachment.Name}))
		}
		http.ServeFile(w, r, absolutePath)
	})))
	mux.Handle("POST /sessions/{id}/commands", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req commandRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		cmd, err := normalizeCommandRequest(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		result, err := service.ExecuteCommand(r.Context(), r.PathValue("id"), cmd)
		if err != nil && !errors.Is(err, commands.ErrUnknownCommand) {
			writeError(w, statusForSessionError(err), err)
			return
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"result": result,
				"error":  err.Error(),
			})
			return
		}
		writeJSON(w, http.StatusOK, result)
	})))
	mux.Handle("GET /sessions/{id}/events", gated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, err := requestSessionRef(r)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		serveSessionEventStream(w, r, service, ref)
	})))
}

func requestSessionRef(r *http.Request) (backend.SessionRef, error) {
	ref := backend.SessionRef{SessionID: r.PathValue("id")}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return ref, err
	}
	if nodes, specified := query["owner_node_id"]; specified {
		if len(nodes) != 1 || strings.TrimSpace(nodes[0]) == "" {
			return ref, fmt.Errorf("expected one non-empty owner_node_id")
		}
		ref.OwnerNodeID = strings.TrimSpace(nodes[0])
	}
	return ref, nil
}
