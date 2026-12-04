package toolruntime

import (
	"testing"

	"github.com/tim5wang/godex/internal/domain/automation"
	"github.com/tim5wang/godex/internal/domain/message"
)

// nodeExecFor builds a node_exec request for a specific node, so a test can
// exercise "trusted on one node" versus "approve on another" without editing
// the request by hand each time.
func nodeExecFor(sessionID, nodeID, command, source string) PermissionRequest {
	return PermissionRequestFromCall(ToolCall{
		Name: "node_exec",
		NormalizedInput: map[string]interface{}{
			"id":      nodeID,
			"command": command,
		},
		SessionContext: automation.SessionContext{
			SessionID: sessionID,
			Source:    source,
			Sender:    "taiwu",
		},
	})
}

// policyWithNodeExec builds a policy whose per-node resolver answers from a
// static table, so each test states only the mapping it cares about.
func policyWithNodeExec(execApproval map[string]string) PermissionPolicy {
	policy := DefaultPermissionPolicy()
	policy.NodeExecPolicy = func(nodeID string) string { return execApproval[nodeID] }
	return policy
}

func TestNodeExecPolicyApproveRequiresApproval(t *testing.T) {
	manager := NewPermissionManagerForPolicy(policyWithNodeExec(map[string]string{"node-a": NodeExecApprovalApprove}))
	result := manager.Evaluate(nodeExecFor("session-1", "node-a", "uptime", string(message.SourceWeb)))
	if result.Decision != PermissionPending {
		t.Fatalf("exec_approval=approve must require approval, got %+v", result)
	}
	if result.Scope != "approval" {
		t.Fatalf("approve must use the manual approval scope, got %q", result.Scope)
	}
	if len(manager.ListPending("session-1")) != 1 {
		t.Fatalf("expected one pending request, got %+v", manager.ListPending("session-1"))
	}
}

// TestNodeExecPolicyReviewUsesReviewScope: a review node must be tagged "review"
// so the interceptor routes it through the reviewer before manual approval. It is
// still a PENDING decision — review is not an allow.
func TestNodeExecPolicyReviewUsesReviewScope(t *testing.T) {
	manager := NewPermissionManagerForPolicy(policyWithNodeExec(map[string]string{"node-a": NodeExecApprovalReview}))
	result := manager.Evaluate(nodeExecFor("session-1", "node-a", "uptime", string(message.SourceWeb)))
	if result.Decision != PermissionPending {
		t.Fatalf("exec_approval=review must stay pending, got %+v", result)
	}
	if result.Scope != "review" {
		t.Fatalf("review node must use the review scope, got %q", result.Scope)
	}
}

func TestNodeExecPolicyTrustedAllowsWithoutApproval(t *testing.T) {
	manager := NewPermissionManagerForPolicy(policyWithNodeExec(map[string]string{"node-a": NodeExecApprovalTrusted}))
	result := manager.Evaluate(nodeExecFor("session-1", "node-a", "uptime", string(message.SourceWeb)))
	if result.Decision != PermissionAllow {
		t.Fatalf("exec_approval=trusted must allow, got %+v", result)
	}
	if pending := manager.ListPending("session-1"); len(pending) != 0 {
		t.Fatalf("a trusted node must not create a pending request, got %+v", pending)
	}
}

// TestNodeExecPolicyFailsClosed covers every "the resolver could not give a
// trustworthy answer" case. None of them may produce an allow.
func TestNodeExecPolicyFailsClosed(t *testing.T) {
	cases := []struct {
		name   string
		policy PermissionPolicy
		nodeID string
	}{
		{
			name:   "nil resolver",
			policy: DefaultPermissionPolicy(),
			nodeID: "node-a",
		},
		{
			name:   "unknown node",
			policy: policyWithNodeExec(map[string]string{"node-a": NodeExecApprovalTrusted}),
			nodeID: "node-not-in-the-table",
		},
		{
			name:   "empty node id",
			policy: policyWithNodeExec(map[string]string{"": NodeExecApprovalTrusted}),
			nodeID: "",
		},
		{
			name:   "unrecognised value",
			policy: policyWithNodeExec(map[string]string{"node-a": "yes-please"}),
			nodeID: "node-a",
		},
		{
			name:   "whitespace value",
			policy: policyWithNodeExec(map[string]string{"node-a": "   "}),
			nodeID: "node-a",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manager := NewPermissionManagerForPolicy(tc.policy)
			result := manager.Evaluate(nodeExecFor("session-1", tc.nodeID, "uptime", string(message.SourceWeb)))
			if result.Decision != PermissionPending {
				t.Fatalf("%s must fail closed to approval, got %+v", tc.name, result)
			}
		})
	}
}

// TestNodeExecIgnoresYOLO is the headline requirement of the card: node
// approvals moved out of the global mode, so `interactive_approval_mode: yolo`
// must no longer auto-approve remote execution.
func TestNodeExecIgnoresYOLO(t *testing.T) {
	for _, execApproval := range []string{NodeExecApprovalApprove, NodeExecApprovalReview} {
		policy := policyWithNodeExec(map[string]string{"node-a": execApproval})
		policy.InteractiveApproval.Mode = InteractiveApprovalModeYOLO
		manager := NewPermissionManagerForPolicy(policy)
		result := manager.Evaluate(nodeExecFor("session-1", "node-a", "rm -rf /tmp/x", string(message.SourceWeb)))
		if result.Decision != PermissionPending {
			t.Fatalf("yolo must not auto-approve node_exec with exec_approval=%s, got %+v", execApproval, result)
		}
	}

	// Positive control: yolo still governs the OTHER tools, so the card did not
	// simply disable yolo globally.
	policy := DefaultPermissionPolicy()
	policy.InteractiveApproval.Mode = InteractiveApprovalModeYOLO
	manager := NewPermissionManagerForPolicy(policy)
	bash := PermissionRequest{SessionID: "session-1", Source: string(message.SourceWeb), ToolName: "bash", Command: "uptime", Mutation: true}
	if result := manager.Evaluate(bash); result.Decision != PermissionAllow {
		t.Fatalf("yolo must still auto-approve bash, got %+v", result)
	}
}

// TestNodeExecIgnoresSourceWhitelist: a cron or heartbeat turn is not in the
// interactive_approval_sources list, and before this card that made the whole
// rule return "not handled" — i.e. node_exec ran ungated from automation.
func TestNodeExecIgnoresSourceWhitelist(t *testing.T) {
	for _, source := range []string{string(message.SourceCron), string(message.SourceHeartbeat)} {
		policy := policyWithNodeExec(map[string]string{"node-a": NodeExecApprovalApprove})
		policy.InteractiveApproval.Sources = []string{string(message.SourceWeb)}
		manager := NewPermissionManagerForPolicy(policy)
		result := manager.Evaluate(nodeExecFor("session-1", "node-a", "uptime", source))
		if result.Decision != PermissionPending {
			t.Fatalf("node_exec from source %q must stay gated, got %+v", source, result)
		}
	}
}

// TestNodeExecIgnoresInteractiveApprovalEnabled pins the fail-open hole found
// after dispatch: newInteractiveApprovalRule returns nil when Enabled is false,
// which used to remove node_exec's gate entirely. The node_exec rule must not
// consult that switch at all.
func TestNodeExecIgnoresInteractiveApprovalEnabled(t *testing.T) {
	for _, execApproval := range []string{NodeExecApprovalApprove, NodeExecApprovalReview} {
		policy := policyWithNodeExec(map[string]string{"node-a": execApproval})
		policy.InteractiveApproval.Enabled = false
		manager := NewPermissionManagerForPolicy(policy)
		result := manager.Evaluate(nodeExecFor("session-1", "node-a", "uptime", string(message.SourceWeb)))
		if result.Decision != PermissionPending {
			t.Fatalf("interactive_approval_enabled=false must not un-gate node_exec (exec_approval=%s), got %+v", execApproval, result)
		}
	}

	// A trusted node is still allowed when the global switch is off: the switch
	// is simply not what decides for node_exec.
	policy := policyWithNodeExec(map[string]string{"node-a": NodeExecApprovalTrusted})
	policy.InteractiveApproval.Enabled = false
	manager := NewPermissionManagerForPolicy(policy)
	if result := manager.Evaluate(nodeExecFor("session-1", "node-a", "uptime", string(message.SourceWeb))); result.Decision != PermissionAllow {
		t.Fatalf("a trusted node must still be allowed when the global switch is off, got %+v", result)
	}
}

// TestNodeExecTrustedIsScopedToOneNodeAndOneTool: "trusted" is a property of a
// node, not a session-wide unlock.
func TestNodeExecTrustedIsScopedToOneNodeAndOneTool(t *testing.T) {
	policy := policyWithNodeExec(map[string]string{"node-a": NodeExecApprovalTrusted})
	manager := NewPermissionManagerForPolicy(policy)

	if result := manager.Evaluate(nodeExecFor("session-1", "node-a", "uptime", string(message.SourceWeb))); result.Decision != PermissionAllow {
		t.Fatalf("trusted node must be allowed, got %+v", result)
	}
	// Another node of the same session: still gated.
	if result := manager.Evaluate(nodeExecFor("session-1", "node-b", "uptime", string(message.SourceWeb))); result.Decision != PermissionPending {
		t.Fatalf("trusted must not leak to another node, got %+v", result)
	}
	// Another tool of the same session: still gated.
	bash := PermissionRequest{SessionID: "session-1", Source: string(message.SourceWeb), ToolName: "bash", Command: "uptime", Mutation: true}
	if result := manager.Evaluate(bash); result.Decision != PermissionPending {
		t.Fatalf("trusted must not leak to bash, got %+v", result)
	}
}

// TestNodeExecTrustedIsDisabledByTightenedProfiles is the decision recorded on
// the card: sandboxed / strict / dev-repair provide no execution isolation
// (LocalSandbox holds directories only, and an empty execution mode normalises to
// direct local execution), so their entire model is manual approval. A per-node
// trusted policy would remove the only layer in place.
func TestNodeExecTrustedIsDisabledByTightenedProfiles(t *testing.T) {
	for _, profile := range []string{SecurityProfileSandboxed, SecurityProfileStrict, SecurityProfileDevRepair} {
		t.Run(profile, func(t *testing.T) {
			policy := PermissionPolicyForSecurityProfile(profile, InteractiveApprovalModeManual)
			policy.NodeExecPolicy = func(string) string { return NodeExecApprovalTrusted }
			manager := NewPermissionManagerForPolicy(policy)
			result := manager.Evaluate(nodeExecFor("session-1", "node-a", "uptime", string(message.SourceWeb)))
			if result.Decision != PermissionPending {
				t.Fatalf("profile %q must ignore per-node trusted and require approval, got %+v", profile, result)
			}
		})
	}

	// Positive control: a lax profile honours trusted, so the three cases above
	// are not passing merely because trusted never works anywhere.
	for _, profile := range []string{SecurityProfileGuardedLocal, SecurityProfileTrustedLocal} {
		t.Run(profile+" honours trusted", func(t *testing.T) {
			policy := PermissionPolicyForSecurityProfile(profile, InteractiveApprovalModeManual)
			policy.NodeExecPolicy = func(string) string { return NodeExecApprovalTrusted }
			manager := NewPermissionManagerForPolicy(policy)
			if result := manager.Evaluate(nodeExecFor("session-1", "node-a", "uptime", string(message.SourceWeb))); result.Decision != PermissionAllow {
				t.Fatalf("profile %q must honour per-node trusted, got %+v", profile, result)
			}
		})
	}
}

// TestNodeExecResolverSurvivesApplyPolicy: ApplyPolicy rebuilds the rule set from
// the config-derived policy, which cannot know the registry. Dropping the
// resolver there would silently turn every trusted node back into manual approval
// on the first config reload.
func TestNodeExecResolverSurvivesApplyPolicy(t *testing.T) {
	manager := NewPermissionManagerForPolicy(DefaultPermissionPolicy())
	manager.SetNodeExecPolicy(func(string) string { return NodeExecApprovalTrusted })

	// A reload: policy comes from config, so it carries no resolver.
	manager.ApplyPolicy(DefaultPermissionPolicy())

	if result := manager.Evaluate(nodeExecFor("session-1", "node-a", "uptime", string(message.SourceWeb))); result.Decision != PermissionAllow {
		t.Fatalf("the per-node resolver must survive ApplyPolicy, got %+v", result)
	}
}

// TestNodeExecPolicyNamesAreTheWireValues pins the three policy names. They are
// duplicated in noderegistry (toolruntime keeps no dependency on
// internal/services, so the constants cannot be shared by import), and
// noderegistry's own test pins the same literals — together the two tests are
// what prevents the two halves drifting apart.
func TestNodeExecPolicyNamesAreTheWireValues(t *testing.T) {
	pairs := map[string]string{
		NodeExecApprovalApprove: "approve",
		NodeExecApprovalTrusted: "trusted",
		NodeExecApprovalReview:  "review",
	}
	for got, want := range pairs {
		if got != want {
			t.Errorf("policy name = %q, want %q", got, want)
		}
	}
}
