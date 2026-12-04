package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/services/accounts"
	"github.com/tim5wang/godex/internal/services/noderegistry"
	"github.com/tim5wang/godex/internal/services/relay"
)

func registerRuntimeServiceRoutes(mux *http.ServeMux, serviceRuntime serviceRuntimeProvider, protected func(http.Handler) http.Handler) {
	// Service runtime control acts on the instance ANSWERING the request
	// (`godex service restart`), so it is platform administration, not a per-user
	// setting. Measured 2026-11-10 before this gate: a tenant member's session got
	// 400 "service runtime control is unavailable" — that 400 is the handler's own
	// nil-guard, so the request had already passed authentication and reached the
	// handler. On a configured instance the same call would have restarted the
	// service, letting any signed-in user of any tenant bounce the platform (and
	// every other tenant's traffic with it).
	//
	// Node actors stay admitted: /runtime/service is node-scoped in the UI, so a
	// node opening its own service panel must not be refused. The pass/deny set is
	// identical to requireCenterLocalData's.
	operatorOnly := requirePlatformAdminOrNodeActor(protected)
	mux.Handle("GET /runtime/service", operatorOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serviceRuntime == nil {
			writeJSON(w, http.StatusOK, map[string]any{"managed": false, "detail": "service runtime control is unavailable"})
			return
		}
		status, err := serviceRuntime.Status(r.Context())
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, status)
	})))
	mux.Handle("POST /runtime/service/restart", operatorOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serviceRuntime == nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("service runtime control is unavailable"))
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "message": "Service restart requested."})
		go func() {
			time.Sleep(300 * time.Millisecond)
			_ = serviceRuntime.Restart(context.Background())
		}()
	})))
}

func registerControlNodeRoutes(mux *http.ServeMux, controlRegistry controlNodeRegistry, overviewProvider nodeOverviewProvider, protected func(http.Handler) http.Handler, nodeProxyRead func(http.Handler) http.Handler, policy identity.Policy, accountsService *accounts.Service) {
	// The registry's WRITE surface is platform administration, not a per-user
	// setting: it registers machines, mints their credentials and removes nodes.
	//
	// Measured 2026-11-10 with a TENANT MEMBER's session and a wired registry,
	// before this gate:
	//
	//	POST   /control/nodes/register          -> 200 (registered a node)
	//	POST   /control/nodes/{id}/credential    -> 200, returned a fresh ck_ credential
	//	DELETE /control/nodes/{id}               -> 200, removed the operator's node
	//	POST   /control/nodes/{id}/heartbeat     -> 200
	//
	// So any signed-in user of any tenant could enrol machines into the platform's
	// registry, mint credentials for someone else's node, and destroy nodes.
	//
	// The READ routes above deliberately KEEP accepting a login session (the Web UI's
	// node pages use one, and tenancy is enforced by masking inside the handler) —
	// that split is asserted by TestNodeProxyReadAcceptsSessionWithoutEscalation, so
	// "the node surface takes a session" is true of reads and false of writes.
	//
	// Node actors stay admitted: a node's own registry page is reached by proxying to
	// it, where it serves as the relay-trust identity. Tenant node ENROLMENT is the
	// join-token route (/control/join, §3.5) and is untouched by this.
	nodeAdmin := requireCenterLocalData(protected)
	mux.Handle("GET /control/nodes", nodeProxyRead(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if controlRegistry == nil {
			writeJSON(w, http.StatusOK, []noderegistry.NodeView{})
			return
		}
		nodes, err := controlRegistry.List(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		// NodeAccess (§1.3): the list must be masked to the nodes this caller may
		// reach. Without this the nk_ credential enumerated every node on the
		// platform — the registry itself is global, so filtering has to happen
		// here rather than in List.
		writeJSON(w, http.StatusOK, filterVisibleNodes(policy, r, nodes, accountsService))
	})))
	mux.Handle("GET /control/nodes/{id}", nodeProxyRead(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if controlRegistry == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("control node registry is unavailable"))
			return
		}
		node, err := controlRegistry.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		// Same seam as the list: reading one node by id must not leak a node the
		// caller cannot see, otherwise masking the list would be cosmetic. The
		// node is passed whole so the decision sees its tenant/owner/visibility.
		if decision := authorizeNodeAccess(policy, r, node.NodeRef()); !decision.Allowed {
			writeError(w, http.StatusForbidden, fmt.Errorf("node access denied: %s", decision.Reason))
			return
		} else {
			recordDelegatedRead(accountsService, r, decision, "node "+node.ID)
		}
		writeJSON(w, http.StatusOK, node)
	})))
	mux.Handle("DELETE /control/nodes/{id}", nodeAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if controlRegistry == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("control node registry is unavailable"))
			return
		}
		id := r.PathValue("id")
		node, err := controlRegistry.Delete(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		// Drop the node's live relay connection if the registry is wired to
		// the relay hub (center server); otherwise the node would keep its
		// tunnel open after deletion.
		if disconnector, ok := controlRegistry.(nodeDisconnector); ok {
			disconnector.DisconnectNode(id)
		}
		writeJSON(w, http.StatusOK, node)
	})))
	mux.Handle("POST /control/nodes/register", nodeAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if controlRegistry == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("control node registry is unavailable"))
			return
		}
		var input noderegistry.NodeInput
		if err := decodeJSON(r, &input); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		node, err := controlRegistry.Register(r.Context(), input)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, node)
	})))
	mux.Handle("POST /control/nodes/{id}/heartbeat", nodeAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if controlRegistry == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("control node registry is unavailable"))
			return
		}
		var input noderegistry.NodeInput
		if err := decodeJSONAllowEmpty(r, &input); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		node, err := controlRegistry.Heartbeat(r.Context(), r.PathValue("id"), input)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, node)
	})))
	mux.Handle("POST /control/nodes/{id}/credential", nodeAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Mints a NEW ck_ credential for the named node, which is what the node
		// then authenticates its relay channel with — i.e. whoever may call this
		// may hand themselves a machine's identity.
		if controlRegistry == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("control node registry is unavailable"))
			return
		}
		id := r.PathValue("id")
		if _, err := controlRegistry.Get(r.Context(), id); err != nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("node not found: %s", id))
			return
		}
		credential, err := relay.GenerateCredential()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if err := controlRegistry.SetCredentialHash(r.Context(), id, relay.HashCredential(credential)); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"node_id":    id,
			"credential": credential,
		})
	})))
	mux.Handle("GET /control/nodes/{id}/overview", nodeProxyRead(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if controlRegistry == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("control node registry is unavailable"))
			return
		}
		id := r.PathValue("id")
		node, err := controlRegistry.Get(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		// Same seam as GET /control/nodes/{id}: the overview carries the node and
		// its activity, so it must not be readable for a node the caller cannot
		// reach.
		if decision := authorizeNodeAccess(policy, r, node.NodeRef()); !decision.Allowed {
			writeError(w, http.StatusForbidden, fmt.Errorf("node access denied: %s", decision.Reason))
			return
		} else {
			recordDelegatedRead(accountsService, r, decision, "overview "+node.ID)
		}
		var overview relay.NodeOverview
		if overviewProvider != nil {
			if ov, ok := overviewProvider.Overview(id); ok {
				overview = ov
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"node":     node,
			"overview": overview,
		})
	})))

	// POST /admin/nodes/{id}/claim — point an existing node at a tenant/owner
	// (design §4.4, decision ③). This is the ONLY way ownership is ever set:
	// nodes cannot self-report it (NodeInput lacks the fields), so without this
	// route TenantID/OwnerUserID would stay empty forever and every node would
	// remain unclaimed, making visibility a setting nobody could change.
	//
	// Operator-only with no exemptions (requirePlatformAdmin, not
	// requireCenterExecution): reassigning ownership is administration, so a
	// joined node must not be able to claim other nodes.
	mux.Handle("POST /admin/nodes/{id}/claim", requirePlatformAdmin(protected)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if controlRegistry == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("control node registry is unavailable"))
			return
		}
		setter, ok := controlRegistry.(nodeOwnerSetter)
		if !ok {
			writeError(w, http.StatusNotImplemented, fmt.Errorf("node registry does not support ownership changes"))
			return
		}
		var req struct {
			TenantID    string `json:"tenant_id"`
			OwnerUserID string `json:"owner_user_id"`
			Visibility  string `json:"visibility,omitempty"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		// An owner without a tenant would create a node nobody can reach (the
		// policy compares tenants first), so require the pair together.
		if strings.TrimSpace(req.TenantID) == "" || strings.TrimSpace(req.OwnerUserID) == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("tenant_id and owner_user_id are required"))
			return
		}
		node, err := setter.SetOwnership(r.Context(), r.PathValue("id"), req.TenantID, req.OwnerUserID, req.Visibility)
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, http.StatusOK, node)
	})))

	// POST /control/nodes/{id}/visibility — the OWNER flips their own node between
	// private and tenant-visible (design §4.2, decisions ④⑥).
	//
	// Separate from /admin/nodes/{id}/claim on purpose: claiming assigns ownership
	// (platform administration), while this is the node owner's own control. A
	// tenant peer that can REACH a tenant-visible node must not be able to change
	// how far it is exposed — reach and ownership are different questions, which is
	// why maySetNodeVisibility checks ownership rather than reachability.
	mux.Handle("POST /control/nodes/{id}/visibility", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if controlRegistry == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("control node registry is unavailable"))
			return
		}
		setter, ok := controlRegistry.(nodeOwnerSetter)
		if !ok {
			writeError(w, http.StatusNotImplemented, fmt.Errorf("node registry does not support visibility changes"))
			return
		}
		node, err := controlRegistry.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		if !maySetNodeVisibility(r, node) {
			writeError(w, http.StatusForbidden, fmt.Errorf("only the node owner may change its visibility"))
			return
		}
		var req struct {
			Visibility string `json:"visibility"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		visibility := identity.NormalizeVisibility(req.Visibility)
		// The superadmin's sharing switch governs exposure to peers: turning a node
		// tenant-visible while sharing is off would advertise a node nobody may
		// reach, so refuse it with the reason instead of storing a misleading state.
		if visibility == identity.VisibilityTenant && !policy.TenantSharingAllowed(node.TenantID) {
			writeError(w, http.StatusForbidden, fmt.Errorf(
				"tenant sharing is disabled by the platform administrator, so this node cannot be made tenant-visible"))
			return
		}
		updated, err := setter.SetOwnership(r.Context(), node.ID, node.TenantID, node.OwnerUserID, visibility)
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, http.StatusOK, updated)
	})))

	// POST /control/nodes/{id}/exec-approval — the OWNER sets this node's remote
	// execution policy: approve (every call asks), trusted (this node runs
	// unaided), or review (the reviewer subagent decides first).
	//
	// Shaped after the visibility route, with ONE deliberate difference: there is
	// no platform-admin exemption. Exposure is an administrative question about a
	// whole estate; "commands may run on my machine without asking me" is a risk
	// the owner accepts for their own hardware, so maySetNodeExecApproval is
	// owner-only rather than owner-or-operator.
	//
	// The handler lives in registerNodeExecApprovalRoute below, not inline here: this
	// function is already at its declared complexity budget, and the budget is meant
	// to force a split rather than be raised.
	registerNodeExecApprovalRoute(mux, controlRegistry, protected)
}

// registerNodeExecApprovalRoute mounts POST /control/nodes/{id}/exec-approval.
//
// This endpoint only stores the policy. The enforcement lives in toolruntime's
// node_exec rule, which reads the stored value through the injected NodeExecPolicy
// callback — this route cannot widen it, and a value written here still loses to a
// tightened security profile (sandboxed / strict / dev-repair ignore "trusted").
func registerNodeExecApprovalRoute(mux *http.ServeMux, controlRegistry controlNodeRegistry, protected func(http.Handler) http.Handler) {
	mux.Handle("POST /control/nodes/{id}/exec-approval", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if controlRegistry == nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("control node registry is unavailable"))
			return
		}
		setter, ok := controlRegistry.(nodeExecApprovalSetter)
		if !ok {
			writeError(w, http.StatusNotImplemented, fmt.Errorf("node registry does not support exec approval changes"))
			return
		}
		node, err := controlRegistry.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		if !maySetNodeExecApproval(r, node) {
			writeError(w, http.StatusForbidden, fmt.Errorf("only the node owner may change its exec approval policy"))
			return
		}
		execApproval, err := decodeNodeExecApproval(r)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		updated, err := setter.SetExecApproval(r.Context(), node.ID, execApproval)
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, http.StatusOK, updated)
	})))
}

// decodeNodeExecApproval reads and validates the requested policy.
//
// An unrecognised value is REFUSED rather than silently stored as approve: a
// caller that asked for "trusted" and misspelled it must be told the request did
// nothing, rather than left believing the node is now trusted. An empty value is
// not an error — it means "back to the default" — and resolves to approve, so
// omitting the body can never mean anything but the safe policy.
func decodeNodeExecApproval(r *http.Request) (string, error) {
	var req struct {
		ExecApproval string `json:"exec_approval"`
	}
	if err := decodeJSON(r, &req); err != nil {
		return "", err
	}
	switch execApproval := strings.ToLower(strings.TrimSpace(req.ExecApproval)); execApproval {
	case "":
		return noderegistry.ExecApprovalApprove, nil
	case noderegistry.ExecApprovalApprove, noderegistry.ExecApprovalTrusted, noderegistry.ExecApprovalReview:
		return execApproval, nil
	default:
		return "", fmt.Errorf("exec_approval must be %q, %q or %q",
			noderegistry.ExecApprovalApprove, noderegistry.ExecApprovalTrusted, noderegistry.ExecApprovalReview)
	}
}
