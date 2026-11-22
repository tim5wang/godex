package httpapi

import (
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/services/relay"
	"github.com/tim5wang/godex/internal/services/remotetools"
)

func registerWorkspaceToolRelay(mux *http.ServeMux, manager *config.Manager) {
	trusted := relayTrustChecker(manager)
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		actor, ok := relay.DecodeVouch(r.Header.Get(relay.VouchIdentityHeader))
		if !trusted(r) || !ok {
			http.Error(w, "workspace list requires a trusted relay actor", http.StatusUnauthorized)
			return
		}
		id, err := uuid.Parse(r.Header.Get(protocol.WorkspaceToolCallIDHeader))
		if err != nil || id == uuid.Nil || r.ContentLength != 0 || r.URL.RawQuery != "" {
			http.Error(w, "workspace list requires a scoped call ID and an empty request", http.StatusBadRequest)
			return
		}
		cfg := manager.Current()
		export := remotetools.WorkspaceExport{
			StateDir: cfg.StateDir, WorkspaceDir: cfg.WorkspaceDir,
			Directory: cfg.Control.ToolExportDir, NodeID: selfNodeID(manager),
		}
		receipt, err := export.List(r.Context(), actor.TenantID, actor.UserID, id, r.Method == http.MethodPost)
		logger.Infof("workspace tool result: call_id=%s attempt=%d node=%q actor=%q tenant=%q status=%q success=%t",
			id, receipt.Attempt, export.NodeID, actor.UserID, actor.TenantID, receipt.Status, err == nil)
		switch {
		case errors.Is(err, remotetools.ErrExportUnavailable):
			http.Error(w, "workspace export unavailable", http.StatusServiceUnavailable)
		case err != nil:
			http.Error(w, "workspace receipt unavailable", http.StatusInternalServerError)
		default:
			writeJSON(w, http.StatusOK, receipt)
		}
	}
	mux.HandleFunc("POST "+protocol.RelayedWorkspaceToolPath, handler)
	mux.HandleFunc("GET "+protocol.RelayedWorkspaceToolPath, handler)
}
