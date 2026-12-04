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

// TestNodeExecApprovalRemembersNodeAndCommandPrefix replaces the old
// TestNodeExecApprovalIsPerCall. That test pinned "one approval admits exactly
// one call"; the card widened the rule to "same node + same command prefix is
// remembered", and this test pins exactly that much and no more:
//
//   - the first call is pending;
//   - after approving, the same prefix does NOT ask again;
//   - a different command prefix asks again.
//
// The "no wider than that" half is pinned by
// TestNodeExecSessionGrantOnlyCoversItsNodeAndPrefix below.
func TestNodeExecApprovalRemembersNodeAndCommandPrefix(t *testing.T) {
	manager := NewDefaultPermissionManager()
	req := nodeExecRequest("session-1", "systemctl restart app")

	first := manager.Evaluate(req)
	if first.Decision != PermissionPending {
		t.Fatalf("first call must be pending, got %+v", first)
	}
	resolution, err := manager.ApprovePending("session-1", first.RequestID, PermissionGrantSession)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if resolution.Scope != PermissionGrantPattern {
		t.Fatalf("a session grant on node_exec must be recorded as a pattern grant, got %q", resolution.Scope)
	}

	// The approved call runs.
	if approved := manager.Evaluate(req); approved.Decision != PermissionAllow {
		t.Fatalf("the approved call should run, got %+v", approved)
	}
	// A second call at the same prefix on the same node does not ask again.
	if again := manager.Evaluate(req); again.Decision != PermissionAllow {
		t.Fatalf("the remembered prefix must not re-enter approval, got %+v", again)
	}
	if pending := manager.ListPending("session-1"); len(pending) != 0 {
		t.Fatalf("no pending request should be left behind, got %+v", pending)
	}

	// A different prefix is an independent decision and must ask again.
	different := nodeExecRequest("session-1", "rm -rf /var/tmp/app")
	if result := manager.Evaluate(different); result.Decision != PermissionPending {
		t.Fatalf("a different command prefix must ask again, got %+v", result)
	}
}

// TestNodeExecSessionGrantOnlyCoversItsNodeAndPrefix replaces the old
// TestNodeExecSessionWideApprovalCannotBypass. A session grant is no longer
// collapsed to a single call; it becomes "this node + this command prefix".
// Everything wider still collapses, so the bypass the old test protected is
// still closed:
//
//   - task / count / timebox stay one-shot;
//   - the grant is bound to the node id, so the same command on another node
//     asks again;
//   - the grant does not cover a different command on the same node.
func TestNodeExecSessionGrantOnlyCoversItsNodeAndPrefix(t *testing.T) {
	// Only session and pattern reach pattern scope; the wider-or-repeating scopes
	// collapse to `once`, exactly as before this card.
	cases := []struct {
		requested PermissionGrantScope
		want      PermissionGrantScope
	}{
		{PermissionGrantSession, PermissionGrantPattern},
		{PermissionGrantPattern, PermissionGrantPattern},
		{PermissionGrantTask, PermissionGrantOnce},
		{PermissionGrantOnce, PermissionGrantOnce},
		{"count:5", PermissionGrantOnce},
		{"timebox:1h", PermissionGrantOnce},
	}
	for _, tc := range cases {
		t.Run(string(tc.requested), func(t *testing.T) {
			manager := NewDefaultPermissionManager()
			req := nodeExecRequest("session-1", "uptime")
			pending := manager.Evaluate(req)
			resolution, err := manager.ApprovePending("session-1", pending.RequestID, tc.requested)
			if err != nil {
				t.Fatalf("approve: %v", err)
			}
			if resolution.Scope != tc.want {
				t.Fatalf("scope %q recorded as %q, want %q", tc.requested, resolution.Scope, tc.want)
			}
			// The approved call always runs.
			if approved := manager.Evaluate(req); approved.Decision != PermissionAllow {
				t.Fatalf("the approved call should run, got %+v", approved)
			}
			if tc.want == PermissionGrantOnce {
				if next := manager.Evaluate(req); next.Decision != PermissionPending {
					t.Fatalf("scope %q must still admit exactly one call, got %+v", tc.requested, next)
				}
				return
			}
			// A pattern grant must not leak across nodes...
			onOtherNode := nodeExecRequest("session-1", "uptime")
			onOtherNode.Input["id"] = "node-b"
			if result := manager.Evaluate(onOtherNode); result.Decision != PermissionPending {
				t.Fatalf("scope %q must not cover another node, got %+v", tc.requested, result)
			}
			// ...nor across commands on the same node.
			otherCommand := nodeExecRequest("session-1", "reboot")
			if result := manager.Evaluate(otherCommand); result.Decision != PermissionPending {
				t.Fatalf("scope %q must not cover another command, got %+v", tc.requested, result)
			}
		})
	}
}

// TestNodeExecRestoredGrantsAreScopedToPattern covers session restore. The old
// TestNodeExecRestoredWiderGrantIsDropped dropped every non-`once` grant; now a
// pattern grant (which carries the node id in its key) may be restored, while
// anything above it — or a pattern that no longer satisfies the per-node
// policy — is still dropped.
func TestNodeExecRestoredGrantsAreScopedToPattern(t *testing.T) {
	req := nodeExecRequest("session-1", "uptime")

	// A pattern grant written by this build must survive a restart.
	restored := NewDefaultPermissionManager()
	restored.RestoreSession("session-1", PermissionSessionState{Overrides: []PermissionOverrideState{{
		Request: req,
		Result:  PermissionResult{Decision: PermissionAllow, Scope: string(PermissionGrantPattern)},
	}}})
	if result := restored.Evaluate(req); result.Decision != PermissionAllow {
		t.Fatalf("a restored pattern grant should be honoured, got %+v", result)
	}
	// ...but only for its own node.
	onOtherNode := nodeExecRequest("session-1", "uptime")
	onOtherNode.Input["id"] = "node-b"
	if result := restored.Evaluate(onOtherNode); result.Decision != PermissionPending {
		t.Fatalf("a restored pattern grant must not cover another node, got %+v", result)
	}

	// Every wider scope stays dropped, as before this card.
	for _, scope := range []PermissionGrantScope{PermissionGrantSession, PermissionGrantTask, "count:5", "timebox:1h"} {
		t.Run("drops "+string(scope), func(t *testing.T) {
			manager := NewDefaultPermissionManager()
			manager.RestoreSession("session-1", PermissionSessionState{Overrides: []PermissionOverrideState{{
				Request: req,
				Result:  PermissionResult{Decision: PermissionAllow, Scope: string(scope)},
			}}})
			if result := manager.Evaluate(req); result.Decision != PermissionPending {
				t.Fatalf("a restored %q grant must not bypass node_exec approval, got %+v", scope, result)
			}
		})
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
