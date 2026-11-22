package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/services/commands"
	"github.com/tim5wang/godex/internal/toolruntime"
)

type turnCapabilityCaller func(context.Context, protocol.Request) (*protocol.Response, error)

func (f turnCapabilityCaller) Call(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
	return f(ctx, req)
}

func TestTurnCapabilityRevocationQuery(t *testing.T) {
	const action = "desktop_architecture_preview"
	modelReady := make(chan struct{}, 1)
	caller := turnCapabilityCaller(func(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
		modelReady <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	cfg := newTestConfig(t)
	service := backend.NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := service.CancelIdleSessions(ctx); err != nil {
			t.Error(err)
		}
		_ = service.CloseWorkContexts()
	})
	scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
	owner := memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID}
	ctx := memory.WithOwner(t.Context(), owner)
	store, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	desktop, err := store.Create(ctx, scope, workcontext.ContextInput{Title: "Architecture"})
	if err != nil {
		t.Fatal(err)
	}
	link, err := service.LinkWorkSession(ctx, scope, desktop.ID, backend.WorkSessionInput{Topic: "Architecture lead"})
	if err != nil {
		t.Fatal(err)
	}
	msg := message.NewTextEnvelope(message.SourceWeb, link.SessionID, "owner", "Prepare an architecture preview.", time.Now())
	turn, err := service.SubmitTurn(ctx, backend.SessionRef{SessionID: link.SessionID}, msg, backend.TurnOptions{Entrypoint: backend.TurnEntrypointHTTP})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-modelReady:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not reach the model")
	}
	principal := identity.NewPrincipal(scope.TenantID, scope.OwnerID, "", identity.KindUser, identity.EntitlementCenterExecution)
	mux := http.NewServeMux()
	registerTurnRoutes(mux, nil, service, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(WithPrincipal(memory.WithOwner(r.Context(), owner), principal)))
		})
	})
	path := "/sessions/" + link.SessionID + "/turns/" + turn.TurnID + "/capabilities/revoke"
	post := func(query string, status int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path+query, nil))
		if rec.Code != status {
			t.Fatalf("POST %s: got %d, want %d (%s)", query, rec.Code, status, rec.Body)
		}
		return rec
	}
	post("?action=", http.StatusBadRequest)
	post("?action=%ZZ", http.StatusBadRequest)
	post("?action="+action+"&action=", http.StatusBadRequest)
	post("?action=outside_scope", http.StatusNotFound)
	response := post("?action="+action, http.StatusOK)
	var summary toolruntime.TaskCapabilitySummary
	if err := json.Unmarshal(response.Body.Bytes(), &summary); err != nil || summary.State != "open" ||
		!slices.Equal(summary.RevokedActions, []string{action}) || summary.CallsStarted != 0 {
		t.Fatalf("single revoke = %+v, %v", summary, err)
	}
	response = post("", http.StatusOK)
	if err := json.Unmarshal(response.Body.Bytes(), &summary); err != nil || summary.State != "revoked" {
		t.Fatalf("scope revoke = %+v, %v", summary, err)
	}
}
