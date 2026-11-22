package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/services/commands"
)

func TestDraftApprovalWithWebToken(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.WebToken = "runtime-draft-fixture-token"
	tool := func(id, name string, args map[string]any) protocol.Response {
		return protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock(id, name, args)}}
	}
	selectAction := func(action string) protocol.Response {
		return tool("select-"+action, "task_capabilities", map[string]any{"action": "select", "name": action})
	}
	done := protocol.Response{Content: []protocol.Block{protocol.TextBlock("Ready for review.")}}
	caller := &stubCaller{responses: []protocol.Response{
		selectAction("create_desktop_draft"),
		tool("desktop-draft", "create_desktop_draft", map[string]any{"title": "Orders desktop", "goal": "Review orders", "bind_session": true}),
		done,
		selectAction("prepare_agent_template_draft"),
		tool("template-draft", "prepare_agent_template_draft", map[string]any{
			"schema_version": 1, "if_revision": "", "template": map[string]any{"id": "review-orders", "name": "Orders reviewer"},
		}),
		done,
	}}
	service := backend.NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg))
	t.Cleanup(func() { _ = service.CloseWorkContexts() })
	server := httptest.NewServer(NewHandler(newTestManager(t, cfg), service, nil, nil, nil, nil, nil))
	t.Cleanup(server.Close)
	request := func(method, path string, input, output any, want int) {
		t.Helper()
		resp := doJSONWithToken(t, method, server.URL+path, input, cfg.WebToken)
		defer resp.Body.Close()
		if resp.StatusCode != want {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, want, body)
		}
		if output != nil {
			if err := json.NewDecoder(resp.Body).Decode(output); err != nil {
				t.Fatal(err)
			}
		}
	}
	var opened backend.OpenedSession
	request(http.MethodPost, "/sessions", map[string]any{
		"locator": backend.SessionLocator{Channel: "web", Key: "web-draft-approval",
			Metadata: map[string]string{"template": templates.BuiltinWorkDesk}},
	}, &opened, http.StatusOK)
	submit := func(prompt, kind string) protocol.DeliveryRef {
		t.Helper()
		var accepted backend.SubmitResult
		request(http.MethodPost, "/sessions/"+opened.SessionID+"/messages", map[string]any{
			"envelope": map[string]string{"source": "web", "text": prompt},
		}, &accepted, http.StatusAccepted)
		waitForHTTPSnapshot(t, service, opened.SessionID, func(snapshot backend.Snapshot) bool { return !snapshot.Running })
		var turn backend.TurnRecord
		request(http.MethodGet, "/sessions/"+opened.SessionID+"/turns/"+accepted.TurnID, nil, &turn, http.StatusOK)
		if turn.Capabilities == nil || len(turn.Capabilities.Receipts) != 1 {
			t.Fatalf("missing action receipt: %+v", turn.Capabilities)
		}
		delivery := turn.Capabilities.Receipts[0].Delivery
		if delivery.Kind != kind || delivery.ID == "" {
			t.Fatalf("unexpected delivery: %+v", delivery)
		}
		return delivery
	}
	desktop := submit("Prepare a desktop and link this conversation.", "desktop_create_draft")
	desktopPath := "/v1/work-context-drafts/" + desktop.ID
	request(http.MethodGet, desktopPath, nil, nil, http.StatusOK)
	var confirmed workcontext.DesktopDraftReceipt
	request(http.MethodPost, desktopPath+"/confirm", nil, &confirmed, http.StatusOK)
	if confirmed.Link == nil || confirmed.Link.SessionID != opened.SessionID {
		t.Fatalf("missing origin link: %+v", confirmed)
	}

	draft := submit("Propose an order reviewer template.", "agent_template_draft")
	draftPath := "/agent-template-drafts/" + draft.ID
	var proposed templates.TemplateDraft
	request(http.MethodGet, draftPath, nil, &proposed, http.StatusOK)
	if proposed.Published != nil || proposed.Proposed.Template.ID != "review-orders" {
		t.Fatalf("unexpected proposal: %+v", proposed)
	}
	var published templates.TemplateSnapshot
	request(http.MethodPost, draftPath+"/approve", nil, &published, http.StatusOK)
	if published.Revision != proposed.Proposed.Revision {
		t.Fatalf("approved revision = %s, want %s", published.Revision, proposed.Proposed.Revision)
	}
}

func TestTemplateDraftHTTPRequiresOwnerAndReportsStaleRevision(t *testing.T) {
	cfg := newTestConfig(t)
	service := backend.NewService(cfg, nil, nil)
	opened, err := service.OpenSession(t.Context(), backend.SessionLocator{Channel: "web", Key: "template-origin"})
	if err != nil {
		t.Fatal(err)
	}
	owner := identity.NewPrincipal("tenant", "owner", "", identity.KindUser, identity.EntitlementCenterExecution)
	manager := templates.NewManager(cfg.StateDir, cfg.SkillsDir)
	draft, err := manager.CreateDraft(templates.TemplateDraftOwner{TenantID: owner.TenantID, UserID: owner.UserID, NodeID: opened.Ref.OwnerNodeID},
		opened.SessionID, "turn", templates.TemplateDraftInput{SchemaVersion: templates.TemplateDraftSchemaVersion,
			Template: templates.AgentTemplate{ID: "template-http-fixture", Name: "Proposed reviewer"}})
	if err != nil {
		t.Fatal(err)
	}
	principal := owner
	handler := func(service *backend.Service) http.Handler {
		mux := http.NewServeMux()
		registerAgentTemplateRoutes(mux, service, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
			})
		})
		return mux
	}
	mux := handler(service)
	call := func(method, path, body string, want int) []byte {
		t.Helper()
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(method, path, strings.NewReader(body)))
		if response.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, response.Code, want, response.Body.String())
		}
		return response.Body.Bytes()
	}
	path := "/agent-template-drafts/" + draft.ID
	principal = identity.NewPrincipal(owner.TenantID, owner.UserID, "", identity.KindUser)
	call(http.MethodPost, path+"/approve", "", http.StatusForbidden)
	principal = owner
	principal.TenantID = "another-tenant"
	call(http.MethodGet, path, "", http.StatusNotFound)
	principal = owner
	call(http.MethodGet, path, "", http.StatusOK)
	legacyPath := "/agent-templates/" + draft.Proposed.Template.ID
	call(http.MethodPut, legacyPath, `{"name":"Proposed reviewer","engine":"godex"}`, http.StatusOK)
	call(http.MethodPost, path+"/approve", "", http.StatusConflict)

	current, err := manager.InspectForDraft(draft.Proposed.Template.ID)
	if err != nil || current.Revision != draft.Proposed.Revision {
		t.Fatalf("legacy editor did not save the expected revision: %+v, %v", current, err)
	}
	current.Template.Name = "Approved reviewer"
	edit, err := manager.CreateDraft(draft.Owner, opened.SessionID, "edit", templates.TemplateDraftInput{
		SchemaVersion: templates.TemplateDraftSchemaVersion, IfRevision: current.Revision, Template: current.Template,
	})
	if err != nil {
		t.Fatal(err)
	}
	path = "/agent-template-drafts/" + edit.ID
	mux = handler(backend.NewService(cfg, nil, nil))
	first := call(http.MethodPost, path+"/approve", "", http.StatusOK)
	call(http.MethodPut, legacyPath, `{"name":"Later legacy edit"}`, http.StatusOK)
	mux = handler(backend.NewService(cfg, nil, nil))
	replayed := call(http.MethodPost, path+"/approve", "", http.StatusOK)
	if string(first) != string(replayed) {
		t.Fatalf("approval changed across reopen: %s vs %s", first, replayed)
	}
	var currentTemplate templates.AgentTemplate
	if err := json.Unmarshal(call(http.MethodGet, legacyPath, "", http.StatusOK), &currentTemplate); err != nil || currentTemplate.Name != "Later legacy edit" {
		t.Fatalf("replay overwrote legacy edit: %+v, %v", currentTemplate, err)
	}
}
