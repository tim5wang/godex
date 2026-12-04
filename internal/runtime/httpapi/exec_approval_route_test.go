package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/services/noderegistry"
)

// execApprovalCapableRegistry adds the optional nodeExecApprovalSetter capability
// that fakeControlRegistry lacks, so these tests reach the ownership and
// validation rules instead of stopping at the 501 capability check.
type execApprovalCapableRegistry struct {
	fakeControlRegistry
	// wrote records the last SetExecApproval call, so a refused request can be
	// shown to have changed nothing.
	wrote []string
}

func (r *execApprovalCapableRegistry) SetExecApproval(_ context.Context, id, execApproval string) (noderegistry.NodeView, error) {
	r.wrote = []string{id, execApproval}
	for i, node := range r.nodes {
		if node.ID == id {
			r.nodes[i].ExecApproval = noderegistry.NormalizeExecApproval(execApproval)
			return r.nodes[i], nil
		}
	}
	return noderegistry.NodeView{}, fmt.Errorf("node %s not found", id)
}

func postExecApproval(t *testing.T, registry controlNodeRegistry, nodeID, body, as string) *httptest.ResponseRecorder {
	t.Helper()
	mux := controlMuxWithPolicy(registry, identity.Policy{})
	req := httptest.NewRequest(http.MethodPost, "/control/nodes/"+nodeID+"/exec-approval", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if as != "" {
		req.Header.Set("X-Test-Principal", as)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// TestExecApprovalEndpointRequiresOwnership: being able to REACH a shared node is
// not permission to let it run commands unaided. The peer here is in the same
// tenant as the node and the node is tenant-visible, so reachability is real.
func TestExecApprovalEndpointRequiresOwnership(t *testing.T) {
	for _, wanted := range []string{noderegistry.ExecApprovalTrusted, noderegistry.ExecApprovalReview, noderegistry.ExecApprovalApprove} {
		registry := &execApprovalCapableRegistry{fakeControlRegistry: fakeControlRegistry{nodes: []noderegistry.NodeView{
			{ID: "peer-node", TenantID: "tenant-a", OwnerUserID: "user-b", Visibility: "tenant"},
		}}}
		rec := postExecApproval(t, registry, "peer-node",
			fmt.Sprintf(`{"exec_approval":%q}`, wanted), "tenant-a-user")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403 for a tenant peer: %s", wanted, rec.Code, rec.Body.String())
		}
		if registry.wrote != nil {
			t.Errorf("%s: a non-owner's request still wrote the policy: %v", wanted, registry.wrote)
		}
	}
}

// TestExecApprovalEndpointRefusesPlatformAdmin: stricter than visibility on
// purpose. Exposure is estate administration; "commands run on my machine
// without asking" is a risk the OWNER accepts for their own hardware.
func TestExecApprovalEndpointRefusesPlatformAdmin(t *testing.T) {
	registry := &execApprovalCapableRegistry{fakeControlRegistry: fakeControlRegistry{nodes: []noderegistry.NodeView{
		{ID: "own", TenantID: "tenant-a", OwnerUserID: "user-a"},
	}}}
	// The default X-Test-Principal is a platform admin ("local-operator").
	rec := postExecApproval(t, registry, "own", `{"exec_approval":"trusted"}`, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 even for a platform admin: %s", rec.Code, rec.Body.String())
	}
	if registry.wrote != nil {
		t.Errorf("an admin's request still wrote the policy: %v", registry.wrote)
	}
}

// TestExecApprovalEndpointAllowsOwner is the positive control: without it the
// refusals above could all pass simply because the route is broken.
func TestExecApprovalEndpointAllowsOwner(t *testing.T) {
	for _, wanted := range []string{
		noderegistry.ExecApprovalApprove,
		noderegistry.ExecApprovalTrusted,
		noderegistry.ExecApprovalReview,
	} {
		registry := &execApprovalCapableRegistry{fakeControlRegistry: fakeControlRegistry{nodes: []noderegistry.NodeView{
			{ID: "own", TenantID: "tenant-a", OwnerUserID: "user-a"},
		}}}
		rec := postExecApproval(t, registry, "own", fmt.Sprintf(`{"exec_approval":%q}`, wanted), "tenant-a-user")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200 for the owner: %s", wanted, rec.Code, rec.Body.String())
		}
		if len(registry.wrote) != 2 || registry.wrote[1] != wanted {
			t.Errorf("%s: SetExecApproval args = %v", wanted, registry.wrote)
		}
		var node noderegistry.NodeView
		if err := json.Unmarshal(rec.Body.Bytes(), &node); err != nil {
			t.Fatalf("%s: decode: %v", wanted, err)
		}
		if node.ExecApproval != wanted {
			t.Errorf("%s: response carries %q", wanted, node.ExecApproval)
		}
		// The endpoint may only touch the exec policy.
		if node.TenantID != "tenant-a" || node.OwnerUserID != "user-a" {
			t.Errorf("%s: ownership must be preserved, got %+v", wanted, node)
		}
	}
}

// TestExecApprovalEndpointRejectsUnknownValue: a caller who asked for "trusted"
// and misspelled it must be told nothing happened, rather than silently getting
// approve (or, worse, something the policy layer reads differently).
func TestExecApprovalEndpointRejectsUnknownValue(t *testing.T) {
	registry := &execApprovalCapableRegistry{fakeControlRegistry: fakeControlRegistry{nodes: []noderegistry.NodeView{
		{ID: "own", TenantID: "tenant-a", OwnerUserID: "user-a"},
	}}}
	for _, body := range []string{
		`{"exec_approval":"trusty"}`,
		`{"exec_approval":"always"}`,
		`{"exec_approval":"true"}`,
	} {
		rec := postExecApproval(t, registry, "own", body, "tenant-a-user")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400: %s", body, rec.Code, rec.Body.String())
		}
		if registry.wrote != nil {
			t.Fatalf("%s: a rejected request still wrote the policy: %v", body, registry.wrote)
		}
	}
}

// TestExecApprovalEndpointDefaultsEmptyBodyToApprove: an empty value is not an
// error (an omitted body is the same as "back to the default"), and it must
// resolve to approve rather than to whatever the node had before.
func TestExecApprovalEndpointDefaultsEmptyBodyToApprove(t *testing.T) {
	registry := &execApprovalCapableRegistry{fakeControlRegistry: fakeControlRegistry{nodes: []noderegistry.NodeView{
		{ID: "own", TenantID: "tenant-a", OwnerUserID: "user-a", ExecApproval: noderegistry.ExecApprovalTrusted},
	}}}
	rec := postExecApproval(t, registry, "own", `{}`, "tenant-a-user")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if len(registry.wrote) != 2 || registry.wrote[1] != noderegistry.ExecApprovalApprove {
		t.Fatalf("an empty body must write approve, got %v", registry.wrote)
	}
}

// TestExecApprovalEndpointRejectsUnclaimedNode: with no owner, nobody owns the
// policy. Refusing beats letting the first caller to guess the id set it.
func TestExecApprovalEndpointRejectsUnclaimedNode(t *testing.T) {
	registry := &execApprovalCapableRegistry{fakeControlRegistry: fakeControlRegistry{nodes: []noderegistry.NodeView{
		{ID: "unclaimed"},
	}}}
	rec := postExecApproval(t, registry, "unclaimed", `{"exec_approval":"trusted"}`, "tenant-a-user")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for an unclaimed node: %s", rec.Code, rec.Body.String())
	}
	if registry.wrote != nil {
		t.Errorf("an unclaimed node's policy was written: %v", registry.wrote)
	}
}

// TestExecApprovalEndpointIs501WithoutCapability keeps the optional-capability
// contract: a registry that cannot store the policy must say so, not pretend.
func TestExecApprovalEndpointIs501WithoutCapability(t *testing.T) {
	registry := &fakeControlRegistry{nodes: []noderegistry.NodeView{
		{ID: "own", TenantID: "tenant-a", OwnerUserID: "user-a"},
	}}
	rec := postExecApproval(t, registry, "own", `{"exec_approval":"trusted"}`, "tenant-a-user")
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501: %s", rec.Code, rec.Body.String())
	}
}

func TestExecApprovalEndpointUnknownNodeIs404(t *testing.T) {
	registry := &execApprovalCapableRegistry{}
	rec := postExecApproval(t, registry, "no-such-node", `{"exec_approval":"trusted"}`, "tenant-a-user")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", rec.Code, rec.Body.String())
	}
}
