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
	cfg := newTestConfig(t)
	service := backend.NewService(cfg, nil, nil)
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
	if err := json.Unmarshal(saved.Body.Bytes(), &proposal); err != nil || proposal.PreviewID != preview.PreviewID || proposal.PreviewStatus != "draft" ||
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
	call(http.MethodPut, "", draft, http.StatusForbidden)
	principal = owner
	call(http.MethodPost, "/commit", commit, http.StatusOK)
	if saved := call(http.MethodGet, previewPath, nil, http.StatusOK); json.Unmarshal(saved.Body.Bytes(), &proposal) != nil || proposal.PreviewStatus != "committed" {
		t.Fatalf("committed preview = %s", saved.Body.String())
	}
	result := call(http.MethodGet, "", nil, http.StatusOK)
	var published workcontext.Architecture
	if err := json.Unmarshal(result.Body.Bytes(), &published); err != nil || published.Revision != 1 || len(published.Nodes) != 1 {
		t.Fatalf("unrecognized legacy response: %s, %v", result.Body.String(), err)
	}
	commit.IdempotencyKey = "withdraw"
	call(http.MethodPost, "/withdraw", commit, http.StatusOK)
	if saved := call(http.MethodGet, previewPath, nil, http.StatusOK); json.Unmarshal(saved.Body.Bytes(), &proposal) != nil || proposal.PreviewStatus != "withdrawn" {
		t.Fatalf("withdrawn preview = %s", saved.Body.String())
	}

	replacement := func(revision int) any {
		return map[string]any{"nodes": draft.Nodes, "if_revision": revision}
	}
	call(http.MethodPut, "", replacement(-1), http.StatusBadRequest)
	call(http.MethodPut, "", replacement(1), http.StatusConflict)
	call(http.MethodPut, "", replacement(2), http.StatusOK)
	call(http.MethodPut, "", draft, http.StatusOK)
	detail, err := store.Get(t.Context(), scope, desktop.ID)
	if err != nil || detail.Architecture.Revision != 4 {
		t.Fatalf("architecture after PUT = %+v, %v", detail.Architecture, err)
	}
	var conditional, legacy bool
	for _, event := range detail.Events {
		if event.Kind != "architecture_saved" {
			continue
		}
		entry, err := store.EventDetail(t.Context(), scope, desktop.ID, event.ID)
		if err != nil || entry.Architecture == nil {
			t.Fatalf("architecture audit = %+v, %v", entry, err)
		}
		if entry.Architecture.Action == identity.ArchitectureReplace {
			conditional = conditional || (entry.Architecture.Revision == 3 && !entry.Architecture.Unconditional)
			legacy = legacy || (entry.Architecture.Revision == 4 && entry.Architecture.Unconditional)
		}
	}
	if !conditional || !legacy {
		t.Fatalf("PUT audit did not distinguish conditional and legacy writes")
	}
	strict := *cfg
	strict.Runtime.RequireArchitectureRevision = true
	if err := service.ApplyConfig(&strict); err != nil {
		t.Fatal(err)
	}
	call(http.MethodPut, "", draft, http.StatusPreconditionRequired)
	call(http.MethodPut, "", replacement(4), http.StatusOK)
}
