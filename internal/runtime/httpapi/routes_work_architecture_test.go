package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/backend"
)

func TestWorkArchitectureHTTPOperations(t *testing.T) {
	service := backend.NewService(newTestConfig(t), nil, nil)
	t.Cleanup(func() { _ = service.CloseWorkContexts() })
	store, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	scope := workcontext.Scope{TenantID: "tenant-a", OwnerID: "alice"}
	desktop, err := store.Create(t.Context(), scope, workcontext.ContextInput{Title: "Architecture"})
	if err != nil {
		t.Fatal(err)
	}
	owner := identity.NewPrincipal(scope.TenantID, scope.OwnerID, "", identity.KindUser, identity.EntitlementCenterExecution)
	principal := owner
	mux := http.NewServeMux()
	registerWorkContextRoutes(mux, service, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
		})
	})
	path := "/v1/work-contexts/" + desktop.ID + "/architecture"
	call := func(method, suffix string, payload any, expected int) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(method, path+suffix, bytes.NewReader(data)))
		if response.Code != expected {
			t.Fatalf("%s %s = %d, want %d: %s", method, suffix, response.Code, expected, response.Body.String())
		}
		return response
	}
	draft := workcontext.Architecture{Nodes: []workcontext.ArchitectureNode{{ID: "api", Name: "API", Kind: "service"}}}
	call(http.MethodPost, "/preview", workcontext.ArchitectureCommand{Draft: &draft}, http.StatusBadRequest)
	zero := 0
	response := call(http.MethodPost, "/preview", workcontext.ArchitectureCommand{Draft: &draft, IfRevision: &zero}, http.StatusOK)
	var preview workcontext.ArchitectureResult
	if err := json.Unmarshal(response.Body.Bytes(), &preview); err != nil || preview.PreviewID == "" {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	commit := workcontext.ArchitectureCommand{PreviewID: preview.PreviewID, IdempotencyKey: "publish"}
	previewPath := "/previews/" + preview.PreviewID
	saved := call(http.MethodGet, previewPath, nil, http.StatusOK)
	var proposal workcontext.ArchitectureResult
	if err := json.Unmarshal(saved.Body.Bytes(), &proposal); err != nil || proposal.PreviewID != preview.PreviewID ||
		len(proposal.Architecture.Nodes) != 1 || proposal.Architecture.Nodes[0].Name != "API" {
		t.Fatalf("saved preview = %+v, %v", proposal, err)
	}
	originalPath := path
	other, err := store.Create(t.Context(), scope, workcontext.ContextInput{Title: "Another desktop"})
	if err != nil {
		t.Fatal(err)
	}
	path = "/v1/work-contexts/" + other.ID + "/architecture"
	call(http.MethodGet, previewPath, nil, http.StatusNotFound)
	path = originalPath
	principal.UserID = "bob"
	call(http.MethodGet, previewPath, nil, http.StatusNotFound)
	call(http.MethodPost, "/commit", commit, http.StatusNotFound)
	principal = owner
	principal.Kind = identity.KindWatch
	call(http.MethodGet, "", nil, http.StatusOK)
	call(http.MethodGet, previewPath, nil, http.StatusForbidden)
	call(http.MethodPost, "/commit", commit, http.StatusForbidden)
	principal = owner
	call(http.MethodPost, "/commit", commit, http.StatusOK)
	result := call(http.MethodGet, "", nil, http.StatusOK)
	var published workcontext.Architecture
	if err := json.Unmarshal(result.Body.Bytes(), &published); err != nil || published.Revision != 1 || len(published.Nodes) != 1 {
		t.Fatalf("unrecognized legacy response: %s, %v", result.Body.String(), err)
	}
	commit.IdempotencyKey = "withdraw"
	call(http.MethodPost, "/withdraw", commit, http.StatusOK)
}
