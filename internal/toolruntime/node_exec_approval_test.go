package toolruntime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/domain/automation"
	"github.com/tim5wang/godex/internal/domain/message"
)

func nodeExecRequest(sessionID, command string) PermissionRequest {
	return PermissionRequestFromCall(ToolCall{
		Name: "node_exec",
		NormalizedInput: map[string]interface{}{
			"id":      "node-a",
			"command": command,
		},
		SessionContext: automation.SessionContext{
			SessionID: sessionID,
			Source:    string(message.SourceWeb),
			Sender:    "taiwu",
		},
	})
}

// TestNodeExecIsRecognisedAsProtected: the interactive approval rule only fires
// for tools the hardcoded switch knows about, so a config entry alone would
// leave node_exec ungated.
func TestNodeExecIsRecognisedAsProtected(t *testing.T) {
	req := nodeExecRequest("session-1", "uptime")
	if req.Command != "uptime" {
		t.Fatalf("command was not extracted: %+v", req)
	}
	if !req.Mutation {
		t.Fatalf("node_exec must be treated as a mutation: %+v", req)
	}
	if req.Action != "exec" {
		t.Fatalf("unexpected action %q", req.Action)
	}
	if !requiresInteractiveApproval(req) {
		t.Fatal("node_exec must require interactive approval")
	}
	if !requiresPerCallApproval(req) {
		t.Fatal("node_exec must require per-call approval")
	}
	if !strings.Contains(PermissionRiskSummary(req), "remote node") {
		t.Fatalf("risk summary must say the command runs remotely: %s", PermissionRiskSummary(req))
	}
	if !strings.Contains(PermissionIntentSummary(PendingPermission{Request: req}), "remote node node-a") {
		t.Fatalf("intent summary must name the target node: %s", PermissionIntentSummary(PendingPermission{Request: req}))
	}
}

func TestNodeExecDefaultPolicyRequiresApproval(t *testing.T) {
	policy := DefaultPermissionPolicy()
	found := false
	for _, tool := range policy.InteractiveApproval.Tools {
		if tool == "node_exec" {
			found = true
		}
	}
	if !found {
		t.Fatalf("node_exec missing from the default interactive approval tools: %v", policy.InteractiveApproval.Tools)
	}

	manager := NewDefaultPermissionManager()
	result := manager.Evaluate(nodeExecRequest("session-1", "uptime"))
	if result.Decision != PermissionPending {
		t.Fatalf("expected node_exec to require approval, got %+v", result)
	}
	if !strings.Contains(result.Reason, "remote node") {
		t.Fatalf("pending reason should say the command runs on a remote node: %q", result.Reason)
	}
	if len(manager.ListPending("session-1")) != 1 {
		t.Fatalf("expected one pending approval, got %+v", manager.ListPending("session-1"))
	}
}

// TestNodeExecApprovalIsPerCall is the hard requirement: approving one call must
// not admit the next one, even for the exact same command.
func TestNodeExecApprovalIsPerCall(t *testing.T) {
	manager := NewDefaultPermissionManager()
	req := nodeExecRequest("session-1", "systemctl restart app")

	first := manager.Evaluate(req)
	if first.Decision != PermissionPending {
		t.Fatalf("first call must be pending, got %+v", first)
	}
	if _, err := manager.ApprovePending("session-1", first.RequestID, PermissionGrantOnce); err != nil {
		t.Fatalf("approve: %v", err)
	}

	// The approved call itself runs: the once-grant is consumed here.
	if approved := manager.Evaluate(req); approved.Decision != PermissionAllow {
		t.Fatalf("the approved call should run, got %+v", approved)
	}

	// The identical command must now ask again.
	second := manager.Evaluate(req)
	if second.Decision != PermissionPending {
		t.Fatalf("the identical command must re-enter approval on the next call, got %+v", second)
	}
	// The request id is derived from the request fingerprint, so re-entering
	// approval for the same command reuses it. What matters is that the pending
	// entry exists again and that only one call is admitted per approval.
	if second.RequestID == "" {
		t.Fatal("expected a pending request id")
	}
	if len(manager.ListPending("session-1")) != 1 {
		t.Fatalf("expected exactly one pending approval, got %+v", manager.ListPending("session-1"))
	}

	// Approving again admits exactly one more call, then it is pending again.
	if _, err := manager.ApprovePending("session-1", second.RequestID, PermissionGrantOnce); err != nil {
		t.Fatalf("approve second: %v", err)
	}
	if again := manager.Evaluate(req); again.Decision != PermissionAllow {
		t.Fatalf("second approval should admit one call, got %+v", again)
	}
	if third := manager.Evaluate(req); third.Decision != PermissionPending {
		t.Fatalf("third call must still be pending, got %+v", third)
	}
}

// TestNodeExecSessionWideApprovalCannotBypass: a client that asks for a session
// or pattern grant must be told, and given, one call only.
func TestNodeExecSessionWideApprovalCannotBypass(t *testing.T) {
	for _, requested := range []PermissionGrantScope{
		PermissionGrantSession, PermissionGrantTask, PermissionGrantPattern, "count:5", "timebox:1h",
	} {
		manager := NewDefaultPermissionManager()
		req := nodeExecRequest("session-1", "uptime")

		pending := manager.Evaluate(req)
		resolution, err := manager.ApprovePending("session-1", pending.RequestID, requested)
		if err != nil {
			t.Fatalf("scope %q: approve: %v", requested, err)
		}
		if resolution.Scope != PermissionGrantOnce {
			t.Fatalf("scope %q must be downgraded to once, got %q", requested, resolution.Scope)
		}
		// Exactly one call is admitted by the downgraded grant...
		if approved := manager.Evaluate(req); approved.Decision != PermissionAllow {
			t.Fatalf("scope %q should still admit the approved call, got %+v", requested, approved)
		}
		// ...and nothing more.
		if next := manager.Evaluate(req); next.Decision != PermissionPending {
			t.Fatalf("scope %q left a standing grant: %+v", requested, next)
		}
	}
}

// TestNodeExecRestoredWiderGrantIsDropped covers session restore: a persisted
// session grant from another build must not re-open the bypass.
func TestNodeExecRestoredWiderGrantIsDropped(t *testing.T) {
	req := nodeExecRequest("session-1", "uptime")

	persisted := NewDefaultPermissionManager()
	pending := persisted.Evaluate(req)
	if pending.Decision != PermissionPending {
		t.Fatalf("expected pending, got %+v", pending)
	}
	state := persisted.ExportSession("session-1")
	if len(state.Overrides) != 0 {
		t.Fatalf("no override should exist yet: %+v", state.Overrides)
	}
	// Simulate an older build that recorded a session-wide allow.
	state.Overrides = append(state.Overrides, PermissionOverrideState{
		Request: req,
		Result:  PermissionResult{Decision: PermissionAllow, Scope: string(PermissionGrantSession)},
	})

	restored := NewDefaultPermissionManager()
	restored.RestoreSession("session-1", state)
	if result := restored.Evaluate(req); result.Decision != PermissionPending {
		t.Fatalf("a restored session grant must not bypass node_exec approval, got %+v", result)
	}
}

// TestNodeExecInterceptorStopsTheCallBeforeItRuns proves the gate is wired at
// the runtime interceptor, not just in the policy table.
func TestNodeExecInterceptorStopsTheCallBeforeItRuns(t *testing.T) {
	manager := NewDefaultPermissionManager()
	handler := NewToolHandler()
	handler.AddBeforeInterceptors(NewPermissionInterceptor(manager))

	executed := 0
	handler.Register(NewTypedTool(NewToolSpec("node_exec", "remote exec", map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"id":      map[string]string{"type": "string"},
			"command": map[string]string{"type": "string"},
		},
		"required": []string{"id", "command"},
	}, nil), func(ctx context.Context, args struct {
		ID      string `json:"id"`
		Command string `json:"command"`
	}) (ToolResult, error) {
		_ = ctx
		executed++
		return ToolResult{Text: "ran on " + args.ID}, nil
	}))

	ctx := WithSessionContext(context.Background(), automation.SessionContext{
		SessionID: "web-session",
		Source:    string(message.SourceWeb),
		Sender:    "taiwu",
	})
	args := map[string]interface{}{"id": "node-a", "command": "uptime"}

	_, err := handler.Handle(ctx, "node_exec", args)
	var pending ErrPermissionPending
	if !errors.As(err, &pending) {
		t.Fatalf("expected pending approval, got %v", err)
	}
	if executed != 0 {
		t.Fatalf("the command must not run before approval, ran %d times", executed)
	}

	if _, err := manager.ApprovePending("web-session", pending.RequestID, PermissionGrantOnce); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if _, err := handler.Handle(ctx, "node_exec", args); err != nil {
		t.Fatalf("approved call should run: %v", err)
	}
	if executed != 1 {
		t.Fatalf("expected exactly one execution, got %d", executed)
	}

	// Same command again: back to pending, no silent second run.
	_, err = handler.Handle(ctx, "node_exec", args)
	if !errors.As(err, &pending) {
		t.Fatalf("second call must require approval again, got %v", err)
	}
	if executed != 1 {
		t.Fatalf("the second call must not execute before approval, got %d", executed)
	}
}

// TestNodeExecDeniedApprovalBlocksExecution: deny is terminal for that call.
func TestNodeExecDeniedApprovalBlocksExecution(t *testing.T) {
	manager := NewDefaultPermissionManager()
	req := nodeExecRequest("session-1", "reboot")
	pending := manager.Evaluate(req)
	if _, err := manager.DenyPending("session-1", pending.RequestID, "not allowed"); err != nil {
		t.Fatalf("deny: %v", err)
	}
	if result := manager.Evaluate(req); result.Decision != PermissionDeny {
		t.Fatalf("expected deny to stick for this fingerprint, got %+v", result)
	}
	// A different command is still an independent decision.
	if result := manager.Evaluate(nodeExecRequest("session-1", "uptime")); result.Decision != PermissionPending {
		t.Fatalf("a different command must ask again, got %+v", result)
	}
}

// TestNodeExecGateSurvivesAnApprovalToolsListWithoutIt: an operator list that
// omits node_exec must not silently turn remote execution into an ungated tool.
// The per-call predicate is what makes this true.
func TestNodeExecGateSurvivesAnApprovalToolsListWithoutIt(t *testing.T) {
	manager := NewPermissionManagerForPolicy(PermissionPolicy{
		BlockAutomationMutations: true,
		InteractiveApproval: InteractiveApprovalPolicy{
			Enabled: true,
			Mode:    InteractiveApprovalModeManual,
			Sources: []string{string(message.SourceWeb)},
			Tools:   []string{"bash"},
		},
	})
	if result := manager.Evaluate(nodeExecRequest("session-1", "uptime")); result.Decision != PermissionPending {
		t.Fatalf("node_exec must stay gated even when omitted from the tools list, got %+v", result)
	}
	// Another unlisted tool keeps the old bypass behaviour, so this is not a
	// blanket "every tool is gated" change.
	if result := manager.Evaluate(nodeExecRequest("session-1", "uptime")); result.Decision != PermissionPending {
		t.Fatalf("expected pending again, got %+v", result)
	}
	other := PermissionRequest{SessionID: "session-1", Source: string(message.SourceWeb), ToolName: "write_file", Action: "write", Paths: []string{"a.txt"}, Mutation: true}
	if result := manager.Evaluate(other); result.Decision != PermissionAbstain {
		t.Fatalf("unlisted write_file should still abstain, got %+v", result)
	}
}
