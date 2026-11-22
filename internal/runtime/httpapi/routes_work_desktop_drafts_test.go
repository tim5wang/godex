package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/backend"
)

func TestDesktopDraftHTTPRequiresCurrentOwnerConfirmation(t *testing.T) {
	service := backend.NewService(newTestConfig(t), nil, nil)
	t.Cleanup(func() { _ = service.CloseWorkContexts() })
	store, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	scope := workcontext.Scope{TenantID: "draft-tenant", OwnerID: "draft-owner"}
	owner := identity.NewPrincipal(scope.TenantID, scope.OwnerID, "", identity.KindUser, identity.EntitlementCenterExecution)
	opened, err := service.OpenSession(t.Context(), backend.SessionLocator{Channel: "web", Key: "draft-origin"})
	if err != nil {
		t.Fatal(err)
	}
	draft, err := store.ProposeDesktop(t.Context(), scope, opened.Ref.OwnerNodeID, opened.SessionID, "turn-1",
		workcontext.DesktopDraftInput{ContextInput: workcontext.ContextInput{Title: "Drafted desktop"}})
	if err != nil {
		t.Fatal(err)
	}
	principal := owner
	mux := http.NewServeMux()
	registerWorkContextRoutes(mux, service, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
		})
	})
	call := func(method, suffix string, want int) *httptest.ResponseRecorder {
		t.Helper()
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequest(method, "/v1/work-context-drafts/"+draft.ID+suffix, nil))
		if recorder.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, suffix, recorder.Code, want, recorder.Body.String())
		}
		return recorder
	}
	principal.UserID = "peer"
	call(http.MethodGet, "", http.StatusNotFound)
	call(http.MethodPost, "/confirm", http.StatusNotFound)
	principal = owner
	principal.Kind = identity.KindWatch
	call(http.MethodPost, "/confirm", http.StatusForbidden)
	principal = owner
	call(http.MethodGet, "", http.StatusOK)

	first := call(http.MethodPost, "/confirm", http.StatusOK)
	second := call(http.MethodPost, "/confirm", http.StatusOK)
	var receipt workcontext.DesktopDraftReceipt
	if err := json.Unmarshal(first.Body.Bytes(), &receipt); err != nil || receipt.Context.ID == "" ||
		receipt.Context.Title != "Drafted desktop" || receipt.Link != nil || first.Body.String() != second.Body.String() {
		t.Fatalf("creation or replay = %s / %s, %v", first.Body.String(), second.Body.String(), err)
	}
}
