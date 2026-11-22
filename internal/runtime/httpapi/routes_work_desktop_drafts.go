package httpapi

import (
	"net/http"

	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/backend"
)

func registerDesktopDraftRoutes(handle func(string, workContextRoute), service *backend.Service) {
	handle("GET /v1/work-context-drafts/{id}", func(r *http.Request, _ *workcontext.Store, _ workcontext.Scope) (any, error) {
		principal, _ := PrincipalFromContext(r.Context())
		return service.ReadDesktopDraft(r.Context(), principal, r.PathValue("id"))
	})
	handle("POST /v1/work-context-drafts/{id}/confirm", func(r *http.Request, _ *workcontext.Store, _ workcontext.Scope) (any, error) {
		principal, _ := PrincipalFromContext(r.Context())
		return service.ConfirmDesktopDraft(r.Context(), principal, r.PathValue("id"))
	})
}
