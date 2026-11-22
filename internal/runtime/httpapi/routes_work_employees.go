package httpapi

import (
	"fmt"
	"net/http"

	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/backend"
)

func registerWorkEmployeeRoutes(handle func(string, workContextRoute), service *backend.Service, invalidJSON func(error) error) {
	const path = "/v1/work-contexts/{id}/employee"
	handle("GET "+path, func(r *http.Request, _ *workcontext.Store, scope workcontext.Scope) (any, error) {
		return service.WorkEmployee(r.Context(), scope, r.PathValue("id"))
	})
	handle("POST "+path, func(r *http.Request, _ *workcontext.Store, scope workcontext.Scope) (any, error) {
		var spec workcontext.EmployeeSpec
		if err := decodeJSON(r, &spec); err != nil {
			return nil, invalidJSON(err)
		}
		return service.CreateWorkEmployee(r.Context(), scope, r.PathValue("id"), spec)
	})
	handle("PATCH "+path, func(r *http.Request, _ *workcontext.Store, scope workcontext.Scope) (any, error) {
		var input struct {
			Enabled *bool `json:"enabled"`
		}
		if err := decodeJSON(r, &input); err != nil {
			return nil, invalidJSON(err)
		}
		if input.Enabled == nil {
			return nil, fmt.Errorf("%w: enabled is required", workcontext.ErrInvalid)
		}
		return service.SetWorkEmployeeEnabled(r.Context(), scope, r.PathValue("id"), *input.Enabled)
	})
	handle("POST "+path+"/runs", func(r *http.Request, _ *workcontext.Store, scope workcontext.Scope) (any, error) {
		return service.TriggerWorkEmployee(r.Context(), scope, r.PathValue("id"), r.Header.Get("Idempotency-Key"))
	})
}
