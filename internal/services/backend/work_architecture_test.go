package backend

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/tools"
)

func TestWorkArchitectureToolSharesOwnerOperationAndLoadsOnDemand(t *testing.T) {
	enable := protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("load-architecture", "tool_exchange", map[string]any{
		"enable_bundles": []string{"work_architecture"},
	})}}
	caller := &stubCaller{responses: []protocol.Response{
		enable, enable,
		{Content: []protocol.Block{protocol.ToolUseBlock("draft-architecture", "work_architecture", map[string]any{
			"action": "preview", "if_revision": 0,
			"draft": map[string]any{"nodes": []map[string]any{{"id": "api", "name": "API", "kind": "service"}}},
		})}},
		{Content: []protocol.Block{protocol.TextBlock("Draft ready for review.")}},
	}}
	service := newTestService(newTestConfig(t), caller)
	scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
	ctx := memory.WithOwner(t.Context(), memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID})
	store, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	desktop, err := store.Create(ctx, scope, workcontext.ContextInput{Title: "Shared architecture"})
	if err != nil {
		t.Fatal(err)
	}
	lead, err := service.LinkWorkSession(ctx, scope, desktop.ID, WorkSessionInput{Topic: "Architecture lead"})
	if err != nil || lead.Role != "lead" {
		t.Fatalf("lead link = %+v, %v", lead, err)
	}
	envelope := message.NewTextEnvelope(message.SourceGateway, lead.SessionID, "owner", "Prepare an architecture draft.", time.Now())
	submitted, err := service.SubmitAsync(ctx, lead.SessionID, envelope)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := waitForBackendSnapshot(t, service, lead.SessionID, func(s Snapshot) bool { return !s.Running })
	record, err := service.GetTurn(ctx, lead.SessionID, submitted.TurnID)
	if err != nil || record.PendingRequestID == "" {
		t.Fatalf("bundle activation should use the ordinary tool approval: %+v, %v", record, err)
	}
	approval, err := service.ApprovePermission(ctx, lead.SessionID, record.PendingRequestID, tools.PermissionGrantSession)
	if err != nil || approval.ResumeStatus != "completed" {
		t.Fatalf("bundle activation resume: %+v, %v", approval, err)
	}
	snapshot, err = service.Snapshot(ctx, lead.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	caller.mu.Lock()
	requests := append([]protocol.Request(nil), caller.requests...)
	caller.mu.Unlock()
	if len(requests) != 4 || architectureSchemaPresent(requests[0]) || !architectureSchemaPresent(requests[2]) {
		t.Fatalf("unexpected schema exposure across %d model requests, turns=%+v", len(requests), snapshot.Turns)
	}
	var preview workcontext.ArchitectureResult
	for _, msg := range snapshot.Messages {
		for _, block := range msg.Content {
			if block.Type == protocol.BlockToolResult && block.ToolUseID == "draft-architecture" {
				if block.IsError {
					t.Fatalf("tool preview failed: %s", block.Content)
				}
				if err := json.Unmarshal([]byte(block.Content), &preview); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	current, err := store.GetArchitecture(ctx, scope, desktop.ID)
	if err != nil || current.Revision != 0 || preview.PreviewID == "" {
		t.Fatalf("preview changed the live document or was missing: current=%+v preview=%+v err=%v", current, preview, err)
	}
	principal := identity.NewPrincipal(scope.TenantID, scope.OwnerID, "", identity.KindUser)
	command := workcontext.ArchitectureCommand{Action: identity.ArchitectureCommit, PreviewID: preview.PreviewID, IdempotencyKey: "confirm"}
	result, err := service.RunWorkArchitecture(ctx, principal, desktop.ID, command)
	if err != nil || result.Architecture.Revision != 1 || result.Architecture.Nodes[0].ID != "api" {
		t.Fatalf("owner could not publish agent draft: %+v, %v", result, err)
	}
	audit, err := service.SecurityAudit(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	var operations []string
	for _, event := range audit {
		if event.Category != architectureAuditCategory {
			continue
		}
		operations = append(operations, event.Action)
		if event.Action == string(identity.ArchitecturePreview) && event.SessionID != lead.SessionID {
			t.Fatalf("draft audit lost originating session: %+v", event)
		}
	}
	if len(operations) != 2 || operations[0] != string(identity.ArchitectureCommit) || operations[1] != string(identity.ArchitecturePreview) {
		t.Fatalf("missing shared architecture audit: %+v, %v", audit, err)
	}
	peer := memory.WithOwner(t.Context(), memory.Owner{TenantID: scope.TenantID, UserID: "peer"})
	otherAudit, err := service.SecurityAudit(peer, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range otherAudit {
		if event.Category == architectureAuditCategory {
			t.Fatal("peer can read another owner's architecture audit")
		}
	}
}

func architectureSchemaPresent(request protocol.Request) bool {
	for _, tool := range request.Tools {
		if tool.Name == "work_architecture" {
			return true
		}
	}
	return false
}
