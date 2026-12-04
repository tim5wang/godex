package httpapi

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/backend"
)

type workContextRoute = func(*http.Request, *workcontext.Store, workcontext.Scope) (any, error)

func registerWorkArchitectureRoutes(handle func(string, workContextRoute), service *backend.Service, invalidJSON func(error) error) {
	contextID := func(r *http.Request) string { return strings.TrimSpace(r.PathValue("id")) }
	run := func(r *http.Request, command workcontext.ArchitectureCommand) (workcontext.ArchitectureResult, error) {
		principal, ok := PrincipalFromContext(r.Context())
		if !ok || !principal.Valid() {
			return workcontext.ArchitectureResult{}, fmt.Errorf("missing authenticated principal")
		}
		return service.RunWorkArchitecture(r.Context(), principal, contextID(r), command)
	}

	handle("GET /v1/work-contexts/{id}/architecture", func(r *http.Request, _ *workcontext.Store, _ workcontext.Scope) (any, error) {
		result, err := run(r, workcontext.ArchitectureCommand{Action: identity.ArchitectureRead})
		if err != nil {
			return nil, err
		}
		return result.Architecture, nil
	})
	handle("GET /v1/work-contexts/{id}/architecture/previews/{previewID}", func(r *http.Request, _ *workcontext.Store, _ workcontext.Scope) (any, error) {
		principal, _ := PrincipalFromContext(r.Context())
		return service.ReadWorkArchitecturePreview(r.Context(), principal, contextID(r), r.PathValue("previewID"))
	})
	handle("DELETE /v1/work-contexts/{id}/architecture/previews/{previewID}", func(r *http.Request, _ *workcontext.Store, _ workcontext.Scope) (any, error) {
		principal, _ := PrincipalFromContext(r.Context())
		return map[string]bool{"discarded": true}, service.DiscardWorkArchitecturePreview(r.Context(), principal, contextID(r), r.PathValue("previewID"))
	})
	handle("GET /v1/work-contexts/{id}/architecture/deliveries", func(r *http.Request, _ *workcontext.Store, _ workcontext.Scope) (any, error) {
		principal, _ := PrincipalFromContext(r.Context())
		return service.WorkArchitectureDeliveries(r.Context(), principal, contextID(r))
	})
	// PUT, not PATCH: an architecture is one document (see workcontext.Architecture), so
	// the whole tree is replaced and validated as a unit.
	handle("PUT /v1/work-contexts/{id}/architecture", func(r *http.Request, _ *workcontext.Store, _ workcontext.Scope) (any, error) {
		var input struct {
			workcontext.Architecture
			IfRevision *int `json:"if_revision"`
		}
		if err := decodeJSON(r, &input); err != nil {
			return nil, invalidJSON(err)
		}
		result, err := run(r, workcontext.ArchitectureCommand{
			Action: identity.ArchitectureReplace, Draft: &input.Architecture, IfRevision: input.IfRevision,
		})
		if err != nil {
			return nil, err
		}
		return result.Architecture, nil
	})
	// The owner marking state by hand. Separate from the document PUT: it bumps no revision.
	handle("PUT /v1/work-contexts/{id}/architecture/progress", func(r *http.Request, store *workcontext.Store, scope workcontext.Scope) (any, error) {
		var input struct {
			Updates []workcontext.ProgressUpdate `json:"updates"`
		}
		if err := decodeJSON(r, &input); err != nil {
			return nil, invalidJSON(err)
		}
		return store.UpdateArchitectureProgress(r.Context(), scope, contextID(r), input.Updates)
	})
	registerArchitectureCommandRoute(handle, run, invalidJSON, "preview", identity.ArchitecturePreview)
	registerArchitectureCommandRoute(handle, run, invalidJSON, "commit", identity.ArchitectureCommit)
	registerArchitectureCommandRoute(handle, run, invalidJSON, "withdraw", identity.ArchitectureWithdraw)
}

func registerArchitectureCommandRoute(handle func(string, workContextRoute), run func(*http.Request, workcontext.ArchitectureCommand) (workcontext.ArchitectureResult, error), invalidJSON func(error) error, operation string, action identity.Action) {
	handle("POST /v1/work-contexts/{id}/architecture/"+operation, func(r *http.Request, _ *workcontext.Store, _ workcontext.Scope) (any, error) {
		var command workcontext.ArchitectureCommand
		if err := decodeJSON(r, &command); err != nil {
			return nil, invalidJSON(err)
		}
		command.Action = action
		return run(r, command)
	})
}
