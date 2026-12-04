package noderegistry

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
)

func newExecApprovalTestRegistry(t *testing.T) *Registry {
	t.Helper()
	registry, err := New(filepath.Join(t.TempDir(), "nodes.json"), 60*time.Second)
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	return registry
}

// TestNormalizeExecApprovalDefaultsToApprove is the fail-closed property at the
// storage layer: every input that is not an explicit recognised policy reads as
// approve, so a typo or a legacy record can never look like "trusted".
func TestNormalizeExecApprovalDefaultsToApprove(t *testing.T) {
	cases := map[string]string{
		"":           ExecApprovalApprove,
		"   ":        ExecApprovalApprove,
		"TRUSTED":    ExecApprovalTrusted,
		"  review  ": ExecApprovalReview,
		"Approve":    ExecApprovalApprove,
		"trusted-xx": ExecApprovalApprove,
		"yes":        ExecApprovalApprove,
		"bypass":     ExecApprovalApprove,
		"reviews":    ExecApprovalApprove,
	}
	for input, want := range cases {
		if got := NormalizeExecApproval(input); got != want {
			t.Errorf("NormalizeExecApproval(%q) = %q, want %q", input, got, want)
		}
	}
}

// TestNodeViewNormalizedDefaultsExecApproval: a view must never carry an empty
// policy, because an empty string invites a consumer to invent its own meaning.
func TestNodeViewNormalizedDefaultsExecApproval(t *testing.T) {
	if got := (NodeView{}).Normalized().ExecApproval; got != ExecApprovalApprove {
		t.Fatalf("an empty view must read as approve, got %q", got)
	}
	if got := (NodeView{ExecApproval: ExecApprovalTrusted}).Normalized().ExecApproval; got != ExecApprovalTrusted {
		t.Fatalf("a stored policy must survive normalisation, got %q", got)
	}
}

// TestLegacyRecordWithoutExecApprovalReadsAsApprove: a nodes.json written before
// this field existed must not become trusted by omission.
func TestLegacyRecordWithoutExecApprovalReadsAsApprove(t *testing.T) {
	registry := newExecApprovalTestRegistry(t)
	if _, err := registry.Register(context.Background(), NodeInput{ID: "legacy"}); err != nil {
		t.Fatalf("register: %v", err)
	}
	node, err := registry.Get(context.Background(), "legacy")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if node.ExecApproval != ExecApprovalApprove {
		t.Fatalf("a node registered without a policy must read as approve, got %q", node.ExecApproval)
	}
}

func TestSetExecApprovalPersistsAndNormalises(t *testing.T) {
	registry := newExecApprovalTestRegistry(t)
	ctx := context.Background()
	if _, err := registry.Register(ctx, NodeInput{ID: "node-a"}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, err := registry.SetExecApproval(ctx, "node-a", "  TRUSTED "); err != nil {
		t.Fatalf("set: %v", err)
	}
	node, err := registry.Get(ctx, "node-a")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if node.ExecApproval != ExecApprovalTrusted {
		t.Fatalf("expected trusted, got %q", node.ExecApproval)
	}
	// An unrecognised write must land on approve, not be stored verbatim.
	if _, err := registry.SetExecApproval(ctx, "node-a", "definitely-not-a-policy"); err != nil {
		t.Fatalf("set unknown: %v", err)
	}
	node, err = registry.Get(ctx, "node-a")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if node.ExecApproval != ExecApprovalApprove {
		t.Fatalf("an unknown policy must be stored as approve, got %q", node.ExecApproval)
	}
}

func TestSetExecApprovalRejectsUnknownNode(t *testing.T) {
	registry := newExecApprovalTestRegistry(t)
	if _, err := registry.SetExecApproval(context.Background(), "no-such-node", ExecApprovalTrusted); err == nil {
		t.Fatal("setting a policy on an unknown node must fail rather than create one")
	}
}

// TestSetExecApprovalSurvivesRestart: the policy is node state, so it must be on
// disk, not only in memory.
func TestSetExecApprovalSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nodes.json")
	ctx := context.Background()
	registry, err := New(path, 60*time.Second)
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	if _, err := registry.Register(ctx, NodeInput{ID: "node-a"}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, err := registry.SetExecApproval(ctx, "node-a", ExecApprovalReview); err != nil {
		t.Fatalf("set: %v", err)
	}

	reopened, err := New(path, 60*time.Second)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	node, err := reopened.Get(ctx, "node-a")
	if err != nil {
		t.Fatalf("get after restart: %v", err)
	}
	if node.ExecApproval != ExecApprovalReview {
		t.Fatalf("exec policy lost across restart: %q", node.ExecApproval)
	}
}

// TestSeedConfiguredExecApprovalsOnlyWritesDeclaredValues: an absent key means
// the config says nothing, so it must not overwrite a policy the owner chose in
// the Nodes panel. Otherwise every restart would undo the panel.
func TestSeedConfiguredExecApprovalsOnlyWritesDeclaredValues(t *testing.T) {
	registry := newExecApprovalTestRegistry(t)
	ctx := context.Background()
	for _, id := range []string{"declared", "silent"} {
		if _, err := registry.Register(ctx, NodeInput{ID: id}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	// The owner picked review for the node the config does not mention.
	if _, err := registry.SetExecApproval(ctx, "silent", ExecApprovalReview); err != nil {
		t.Fatalf("set: %v", err)
	}

	policies := ConfiguredExecApprovals([]config.ControlNodeConfig{
		{ID: "declared", ExecApproval: ExecApprovalTrusted},
		{ID: "silent"},
	})
	if err := registry.SeedConfiguredExecApprovals(ctx, policies); err != nil {
		t.Fatalf("seed: %v", err)
	}

	declared, err := registry.Get(ctx, "declared")
	if err != nil {
		t.Fatalf("get declared: %v", err)
	}
	if declared.ExecApproval != ExecApprovalTrusted {
		t.Fatalf("a declared config policy must win, got %q", declared.ExecApproval)
	}
	silent, err := registry.Get(ctx, "silent")
	if err != nil {
		t.Fatalf("get silent: %v", err)
	}
	if silent.ExecApproval != ExecApprovalReview {
		t.Fatalf("an undeclared node must keep the panel's choice, got %q", silent.ExecApproval)
	}
}

// TestConfiguredNodesIgnoresExecApproval: NodeInput is decoded straight from a
// node's own register/heartbeat body, so it must have no field a node could use
// to declare itself trusted. This asserts the projection never carries one.
func TestConfiguredNodesIgnoresExecApproval(t *testing.T) {
	inputs := ConfiguredNodes([]config.ControlNodeConfig{{ID: "node-a", ExecApproval: ExecApprovalTrusted}})
	if len(inputs) != 1 {
		t.Fatalf("expected one node, got %+v", inputs)
	}
	registry := newExecApprovalTestRegistry(t)
	if _, err := registry.Register(context.Background(), inputs[0]); err != nil {
		t.Fatalf("register: %v", err)
	}
	node, err := registry.Get(context.Background(), "node-a")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if node.ExecApproval != ExecApprovalApprove {
		t.Fatalf("a node's own register payload must not grant trusted, got %q", node.ExecApproval)
	}
}
