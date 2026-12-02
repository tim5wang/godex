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

// The owner marks blueprint state through its own route: the document PUT carries edges, the
// progress PUT changes state without a new revision, and the detail read returns both.
func TestWorkArchitectureProgressHTTP(t *testing.T) {
	service := backend.NewService(newTestConfig(t), nil, nil)
	t.Cleanup(func() { _ = service.CloseWorkContexts() })
	store, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	scope := workcontext.Scope{TenantID: "tenant-a", OwnerID: "alice"}
	desktop, err := store.Create(t.Context(), scope, workcontext.ContextInput{Title: "Blueprint"})
	if err != nil {
		t.Fatal(err)
	}
	principal := identity.NewPrincipal(scope.TenantID, scope.OwnerID, "", identity.KindUser, identity.EntitlementCenterExecution)
	mux := http.NewServeMux()
	registerWorkContextRoutes(mux, service, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
		})
	})
	base := "/v1/work-contexts/" + desktop.ID
	call := func(method, path string, payload any, expected int) workcontext.Architecture {
		t.Helper()
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(method, base+path, bytes.NewReader(data)))
		if response.Code != expected {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, response.Code, expected, response.Body.String())
		}
		var arch workcontext.Architecture
		if expected == http.StatusOK {
			if err := json.Unmarshal(response.Body.Bytes(), &arch); err != nil {
				t.Fatal(err)
			}
		}
		return arch
	}
	mark := map[string]any{"updates": []workcontext.ProgressUpdate{{Node: "api", Status: "active", Note: "接入中"}}}
	call(http.MethodPut, "/architecture/progress", mark, http.StatusBadRequest) // nothing published yet

	saved := call(http.MethodPut, "/architecture", map[string]any{
		"if_revision": 0,
		"nodes":       []workcontext.ArchitectureNode{{ID: "api", Name: "API"}, {ID: "db", Name: "DB", Kind: "store"}},
		"edges":       []workcontext.ArchitectureEdge{{From: "api", To: "db", Label: "写入"}},
	}, http.StatusOK)
	if len(saved.Edges) != 1 || saved.Edges[0].Label != "写入" {
		t.Fatalf("saved edges = %+v", saved.Edges)
	}
	marked := call(http.MethodPut, "/architecture/progress", mark, http.StatusOK)
	if marked.Revision != saved.Revision || marked.Progress == nil || marked.Progress.Nodes["api"].Note != "接入中" {
		t.Fatalf("marked = %+v (progress %+v)", marked, marked.Progress)
	}
	call(http.MethodPut, "/architecture/progress", map[string]any{"updates": []workcontext.ProgressUpdate{{From: "db", To: "api", Status: "done"}}}, http.StatusBadRequest)

	// The overview reads the blueprint off the detail, so the overlay has to ride along.
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, base, nil))
	var detail workcontext.Detail
	if err := json.Unmarshal(response.Body.Bytes(), &detail); err != nil || response.Code != http.StatusOK {
		t.Fatalf("detail = %d, %v", response.Code, err)
	}
	if detail.Architecture.Progress == nil || detail.Architecture.Progress.Nodes["api"].Status != "active" || len(detail.Architecture.Edges) != 1 {
		t.Fatalf("detail architecture = %+v", detail.Architecture)
	}
}
