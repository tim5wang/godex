// godex-feature: noderegistry
// Control Plane：轻量 Node Registry 与只读 Nodes Dashboard 观测多 GoDex runtime；
// Relay 中继（WSS 出站）、node exec/forward 跳板、guarded-remote 审批头。
// 入口：godex node、Web Nodes 面板
// 文档：docs/node-mesh-design.md、docs/node-onboarding.md、docs/node-center-bridge-design.md、README 核心特性
package noderegistry

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/platform/logger"
)

const (
	StatusOnline  = "online"
	StatusOffline = "offline"
)

// Node kinds. A node declares what it is so a client can tell a desktop agent
// host from a server or a phone bridge instead of inferring it from capabilities
// (which describe what a node can do, not what it is).
const (
	KindPC    = "pc"
	KindCloud = "cloud"
	KindPhone = "phone"
	// KindWatch is a paired wrist device.
	//
	// It is a node kind rather than a separate registry because the plan's unit is
	// DEVICES PER MEMBER, not "nodes plus watches": a watch occupies one of the same
	// allowance slots a laptop or phone does, so "2 devices" has to mean two across all
	// of them. Keeping it out of this enum is what made a watch uncountable — and an
	// uncountable device is one nobody can be charged for.
	KindWatch = "watch"

	// DefaultKind applies when a node declares nothing. "pc" is the honest
	// default: godex is a desktop-hosted agent, and a node that has not said
	// otherwise is almost always one.
	DefaultKind = KindPC
)

// NormalizeKind lowercases and validates a declared node kind, falling back to
// DefaultKind for anything unrecognised.
//
// An unknown value is treated as a typo rather than a new kind: keeping the set
// closed lets consumers switch on it exhaustively, and the warning makes the
// typo visible instead of silently persisting as a status no client recognises.
func NormalizeKind(kind string) string {
	switch normalized := strings.ToLower(strings.TrimSpace(kind)); normalized {
	case KindPC, KindCloud, KindPhone, KindWatch:
		return normalized
	case "":
		return DefaultKind
	default:
		logger.Warnf("noderegistry: unknown node kind %q, using %q", kind, DefaultKind)
		return DefaultKind
	}
}

// Exec-approval policies for a node's remote execution (node_exec).
const (
	// ExecApprovalApprove requires an interactive approval on every single call.
	// This is the DEFAULT, and the value every unrecognised input falls back to.
	ExecApprovalApprove = "approve"
	// ExecApprovalTrusted lets this node's node_exec calls run without asking.
	// Scoped to ONE node and ONE tool: it is not a session-wide allow, and the
	// permission layer refuses it entirely under a tightened security profile.
	ExecApprovalTrusted = "trusted"
	// ExecApprovalReview routes the call through the review subagent first and
	// only then falls back to manual approval.
	ExecApprovalReview = "review"
)

// NormalizeExecApproval validates a node's declared remote-execution policy,
// defaulting to approve.
//
// Approve is the default because it is the only failure mode that cannot
// weaken the gate: a typo, an empty field, or a value written by a future build
// all mean "still ask the human". A per-node automatic allow is exactly the kind
// of thing that must never be reachable by accident.
func NormalizeExecApproval(value string) string {
	switch normalized := strings.ToLower(strings.TrimSpace(value)); normalized {
	case ExecApprovalApprove, ExecApprovalTrusted, ExecApprovalReview:
		return normalized
	case "":
		return ExecApprovalApprove
	default:
		logger.Warnf("noderegistry: unknown node exec_approval %q, using %q", value, ExecApprovalApprove)
		return ExecApprovalApprove
	}
}

// NormalizeVisibility validates a node's declared visibility, defaulting to
// private (design §4.2, decision ⑥).
//
// Delegates to identity.NormalizeVisibility so the registry and the
// authorization policy cannot drift apart: if they disagreed, a node could be
// stored as tenant-visible while the policy read it as private (or worse, the
// reverse).
func NormalizeVisibility(value string) string {
	return identity.NormalizeVisibility(value)
}

type NodeInput struct {
	ID           string            `json:"id"`
	Name         string            `json:"name,omitempty"`
	Endpoint     string            `json:"endpoint,omitempty"`
	WorkspaceDir string            `json:"workspace_dir,omitempty"`
	GodexHome    string            `json:"godex_home,omitempty"`
	Version      string            `json:"version,omitempty"`
	Capabilities []string          `json:"capabilities,omitempty"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	TrustLevel   string            `json:"trust_level,omitempty"`
	// Kind is what this node IS (pc | cloud | phone), as opposed to
	// Capabilities which describe what it can do. Empty normalises to pc.
	Kind string `json:"kind,omitempty"`
}

type NodeView struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Endpoint       string            `json:"endpoint,omitempty"`
	WorkspaceDir   string            `json:"workspace_dir,omitempty"`
	GodexHome      string            `json:"godex_home,omitempty"`
	Status         string            `json:"status"`
	Version        string            `json:"version,omitempty"`
	Capabilities   []string          `json:"capabilities,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	LastSeen       time.Time         `json:"last_seen,omitempty"`
	RegisteredAt   time.Time         `json:"registered_at,omitempty"`
	UpdatedAt      time.Time         `json:"updated_at,omitempty"`
	Source         string            `json:"source,omitempty"`
	CredentialHash string            `json:"credential_hash,omitempty"`
	// ProxyTokenHash is the digest of this node's per-node nk_ credential
	// (design §9 R2). Node-scoped, so the center can tell WHICH node a presented
	// nk_ belongs to — the global credential could not, which is why a node's
	// identity carried no id and no tenant. Like CredentialHash it is
	// deliberately absent from NodeInput: that DTO is decoded straight from the
	// request body, so a field there would let a node declare its own digest.
	ProxyTokenHash string `json:"proxy_token_hash,omitempty"`
	RelayStatus    string            `json:"relay_status,omitempty"`
	LastHealth     time.Time         `json:"last_health,omitempty"`
	TrustLevel     string            `json:"trust_level,omitempty"`
	// Kind is the node's declared type (pc | cloud | phone). Normalised on write
	// and defaulted on read, so a view never carries an empty kind.
	Kind string `json:"kind,omitempty"`

	// TenantID and OwnerUserID are the node's ownership (design §4.1). They are
	// deliberately absent from NodeInput: the register/heartbeat DTO is decoded
	// straight from the request body, so a field there would be an
	// attacker-controlled identity claim (§1.2). Ownership is written only by
	// the trusted paths — SetOwnership (admin claim) and config seeding.
	TenantID    string `json:"tenant_id,omitempty"`
	OwnerUserID string `json:"owner_user_id,omitempty"`
	// Visibility is "private" (default) or "tenant" (design §4.2, decision ⑥).
	// Normalised on read so a legacy record without it is never empty.
	Visibility string `json:"visibility,omitempty"`
	// ExecApproval is this node's remote-execution policy (approve | trusted |
	// review). Normalised on read, so a record written before the field existed
	// reads as approve rather than as an empty string a consumer might treat as
	// "no policy". Set only by SetExecApproval (owner-only route) and config
	// seeding — never from NodeInput, which is decoded straight from the wire.
	ExecApproval string `json:"exec_approval,omitempty"`
}

type Registry struct {
	mu           sync.Mutex
	path         string
	offlineAfter time.Duration
	now          func() time.Time
	nodes        map[string]NodeView
	deleted      map[string]time.Time
}

func New(path string, offlineAfter time.Duration) (*Registry, error) {
	if offlineAfter <= 0 {
		offlineAfter = 60 * time.Second
	}
	r := &Registry{
		path:         path,
		offlineAfter: offlineAfter,
		now:          time.Now,
		nodes:        map[string]NodeView{},
		deleted:      map[string]time.Time{},
	}
	if err := r.load(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *Registry) SetNow(now func() time.Time) {
	if now == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = now
}

func (r *Registry) Register(ctx context.Context, input NodeInput) (NodeView, error) {
	_ = ctx
	input.ID = strings.TrimSpace(input.ID)
	if input.ID == "" {
		return NodeView{}, fmt.Errorf("missing node id")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	// Re-registering the same id clears its delete tombstone: a genuinely
	// re-onboarded node (fresh credential) may join again.
	delete(r.deleted, input.ID)
	node := r.mergeLocked(input, now)
	node.Status = StatusOnline
	node.LastSeen = now
	node.Source = firstNonEmpty(node.Source, "registered")
	r.nodes[node.ID] = node
	return node, r.saveLocked()
}

func (r *Registry) Heartbeat(ctx context.Context, id string, input NodeInput) (NodeView, error) {
	_ = ctx
	id = strings.TrimSpace(id)
	if id == "" {
		return NodeView{}, fmt.Errorf("missing node id")
	}
	input.ID = id
	r.mu.Lock()
	defer r.mu.Unlock()
	// A deleted node must not resurrect itself through heartbeat; only an
	// explicit re-register (new onboarding) clears the tombstone.
	if _, gone := r.deleted[id]; gone {
		return NodeView{}, fmt.Errorf("node %s was deleted; re-register it to rejoin", id)
	}
	now := r.now()
	node := r.mergeLocked(input, now)
	node.Status = StatusOnline
	node.LastSeen = now
	node.Source = firstNonEmpty(node.Source, "heartbeat")
	r.nodes[node.ID] = node
	return node, r.saveLocked()
}

// Touch refreshes a node's liveness timestamps without changing its
// registration data. It is used by the relay activity hook: a node that
// answers relay pings is alive right now, so its last-seen time must advance
// even when the node never sends an HTTP heartbeat (e.g. a join-onboarded
// node whose web token differs from the center's).
func (r *Registry) Touch(ctx context.Context, id string) error {
	_ = ctx
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("missing node id")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.nodes[id]
	if !ok {
		return os.ErrNotExist
	}
	now := r.now()
	node.Status = StatusOnline
	node.LastSeen = now
	node.LastHealth = now
	node.UpdatedAt = now
	r.nodes[id] = node
	return r.saveLocked()
}

func (r *Registry) SeedConfigured(ctx context.Context, inputs []NodeInput) error {
	_ = ctx
	if len(inputs) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for _, input := range inputs {
		input.ID = strings.TrimSpace(input.ID)
		if input.ID == "" {
			continue
		}
		node := r.mergeLocked(input, now)
		if node.LastSeen.IsZero() || now.Sub(node.LastSeen) > r.offlineAfter {
			node.Status = StatusOffline
		}
		node.Source = "config"
		r.nodes[node.ID] = node
	}
	return r.saveLocked()
}

// SetCredentialHash stores the hash of a per-node credential. The plaintext
// credential is never persisted; only the digest is kept for hello validation.
// Delete removes a node from the registry and records a tombstone so the node
// cannot resurrect itself via heartbeat. The node's credential hash is dropped
// with it, so any live relay connection is invalidated on its next hello.
func (r *Registry) Delete(ctx context.Context, id string) (NodeView, error) {
	_ = ctx
	id = strings.TrimSpace(id)
	if id == "" {
		return NodeView{}, fmt.Errorf("missing node id")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.nodes[id]
	if !ok {
		return NodeView{}, os.ErrNotExist
	}
	delete(r.nodes, id)
	r.deleted[id] = r.now()
	node.Status = StatusOffline
	return node, r.saveLocked()
}

func (r *Registry) SetCredentialHash(ctx context.Context, id, hash string) error {
	_ = ctx
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("missing node id")
	}
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return fmt.Errorf("missing credential hash")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.nodes[id]
	if !ok {
		return os.ErrNotExist
	}
	node.CredentialHash = hash
	node.UpdatedAt = r.now()
	r.nodes[id] = node
	return r.saveLocked()
}

// SetProxyTokenHash stores the digest of a node's per-node nk_ credential.
//
// Mirrors SetCredentialHash: only the digest is persisted, and the plaintext is
// returned to the caller exactly once. An empty hash is refused rather than
// stored, because a node with an empty digest would otherwise be matchable by
// an empty credential.
func (r *Registry) SetProxyTokenHash(ctx context.Context, id, hash string) error {
	_ = ctx
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("missing node id")
	}
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return fmt.Errorf("missing proxy token hash")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.nodes[id]
	if !ok {
		return os.ErrNotExist
	}
	node.ProxyTokenHash = hash
	node.UpdatedAt = r.now()
	r.nodes[id] = node
	return r.saveLocked()
}

// NodeByProxyTokenHash resolves a presented per-node nk_ digest back to its node.
//
// This is the whole point of the per-node migration: it is what turns "some node
// presented a valid nk_" into "node X of tenant T presented it", from which the
// principal's id and tenant are derived.
//
// An empty hash never matches, so a node that has no per-node token yet cannot be
// resolved by an empty credential.
func (r *Registry) NodeByProxyTokenHash(hash string) (NodeView, bool) {
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return NodeView{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, node := range r.nodes {
		if node.ProxyTokenHash != "" && node.ProxyTokenHash == hash {
			return r.viewLocked(node), true
		}
	}
	return NodeView{}, false
}

// NodeByCredentialHash resolves a presented ck_ node credential back to its node.
//
// Used by the node-authenticated token rotation endpoint: a node proves who it is
// with the credential it already holds, and the digest names the node, so the
// request body never carries a node id it could lie about.
func (r *Registry) NodeByCredentialHash(hash string) (NodeView, bool) {
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return NodeView{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, node := range r.nodes {
		if node.CredentialHash != "" && node.CredentialHash == hash {
			return r.viewLocked(node), true
		}
	}
	return NodeView{}, false
}

// SetRelayStatus updates the relay channel state and health timestamp for a node.
func (r *Registry) SetRelayStatus(ctx context.Context, id, status string) error {
	_ = ctx
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("missing node id")
	}
	status = strings.TrimSpace(status)
	if status == "" {
		return fmt.Errorf("missing relay status")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.nodes[id]
	if !ok {
		return os.ErrNotExist
	}
	node.RelayStatus = status
	node.LastHealth = r.now()
	node.UpdatedAt = r.now()
	r.nodes[id] = node
	return r.saveLocked()
}

// Normalized returns the view with visibility and exec-approval defaulted, so
// callers never see an empty value.
func (v NodeView) Normalized() NodeView {
	v.Visibility = NormalizeVisibility(v.Visibility)
	v.ExecApproval = NormalizeExecApproval(v.ExecApproval)
	return v
}

// NodeRef projects the view onto the authorization policy's input, so registry
// consumers can call identity.Policy.Authorize without the policy importing
// this package.
func (v NodeView) NodeRef() identity.NodeRef {
	return identity.NodeRef{
		ID:          v.ID,
		TenantID:    v.TenantID,
		OwnerUserID: v.OwnerUserID,
		Visibility:  NormalizeVisibility(v.Visibility),
	}
}

// NodeRefs projects a list of views for identity.Policy.VisibleNodeIDs.
func NodeRefs(views []NodeView) []identity.NodeRef {
	refs := make([]identity.NodeRef, 0, len(views))
	for _, view := range views {
		refs = append(refs, view.NodeRef())
	}
	return refs
}

// ErrDeviceLimitReached is returned when assigning a device to a MEMBER would push
// that member past their device allowance.
//
// A sentinel rather than a bare message so the HTTP seam can map it onto a distinct
// status: "this user is at their device limit" is an actionable refusal, not a
// malformed request.
//
// Named for DEVICES rather than nodes because the limit counts one member's devices:
// a pc, a phone and a watch all consume the same allowance, which is exactly the
// property a "max nodes per tenant" name would hide.
var ErrDeviceLimitReached = errors.New("device limit reached for this member")

// ErrNodeAlreadyRegistered is returned by RegisterOwned when the id is taken.
//
// The enrolment route checks this before spending a one-time join token, but that
// check cannot be the only one: between the check and the write, another request
// can register the same id. Re-checking under the lock closes that window, and a
// distinct sentinel lets the seam answer 409 rather than blaming the request.
var ErrNodeAlreadyRegistered = errors.New("node is already registered")

// countDevicesForOwnerLocked counts the devices one MEMBER currently owns inside a
// tenant. Caller holds r.mu.
//
// Scoped to (tenant, owner) rather than to the tenant, because the allowance is per
// member: a tenant-wide count would make each member's limit shrink as colleagues
// joined, so the second person to sign in would find the allowance already spent.
//
// An empty tenantID or owner counts nothing: an unowned node is not anybody's
// occupancy, so raising an allowance can never be blocked by a machine nobody claimed.
func (r *Registry) countDevicesForOwnerLocked(tenantID, ownerUserID string) int {
	tenantID = strings.TrimSpace(tenantID)
	ownerUserID = strings.TrimSpace(ownerUserID)
	if tenantID == "" || ownerUserID == "" {
		return 0
	}
	count := 0
	for _, node := range r.nodes {
		if strings.TrimSpace(node.TenantID) == tenantID && strings.TrimSpace(node.OwnerUserID) == ownerUserID {
			count++
		}
	}
	return count
}

// countTenantDevicesLocked counts every device the tenant owns, across all members.
// Caller holds r.mu. Used for reporting ("3 of 4 members' devices"), never for the
// allowance: see countDevicesForOwnerLocked for why the limit is per member.
func (r *Registry) countTenantDevicesLocked(tenantID string) int {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return 0
	}
	count := 0
	for _, node := range r.nodes {
		if strings.TrimSpace(node.TenantID) == tenantID {
			count++
		}
	}
	return count
}

// checkDeviceAllowanceLocked refuses an assignment that would ADD a device to a
// member already at their allowance. Caller holds r.mu; maxDevices <= 0 means
// unlimited.
//
// A device that already belongs to this member is not a new occupant, so re-saving
// one never counts against the limit. Moving it to a DIFFERENT member of the same
// tenant does count: the device changes whose allowance it consumes, so the new
// owner's headroom is the thing to check.
func (r *Registry) checkDeviceAllowanceLocked(id, tenantID, ownerUserID string, maxDevices int) error {
	tenantID = strings.TrimSpace(tenantID)
	if maxDevices <= 0 || tenantID == "" {
		return nil
	}
	if existing, ok := r.nodes[strings.TrimSpace(id)]; ok &&
		strings.TrimSpace(existing.TenantID) == tenantID &&
		strings.TrimSpace(existing.OwnerUserID) == strings.TrimSpace(ownerUserID) {
		return nil
	}
	if used := r.countDevicesForOwnerLocked(tenantID, ownerUserID); used >= maxDevices {
		return fmt.Errorf("%w: member %s already owns %d of %d allowed devices",
			ErrDeviceLimitReached, ownerUserID, used, maxDevices)
	}
	return nil
}

// applyOwnershipLocked writes ownership onto a node. Caller holds r.mu.
func (r *Registry) applyOwnershipLocked(node NodeView, tenantID, ownerUserID, visibility string) NodeView {
	// Ownership is a center-side decision, so it is set as a whole rather than
	// merged: an empty value explicitly clears, which is how a node is returned
	// to "unclaimed" after a mistaken assignment.
	node.TenantID = strings.TrimSpace(tenantID)
	node.OwnerUserID = strings.TrimSpace(ownerUserID)
	if strings.TrimSpace(visibility) != "" {
		node.Visibility = NormalizeVisibility(visibility)
	}
	node.Visibility = NormalizeVisibility(node.Visibility)
	node.UpdatedAt = r.now()
	return node
}

// RegisterOwned registers a node AND assigns its ownership under one lock,
// checking the new owner's device allowance before anything is written.
//
// This exists because doing it as two calls is not equivalent. Register-then-assign
// leaves a registered but unowned node behind whenever the assignment is refused —
// and because the id is then taken, the same device can never retry: it gets
// "already registered" for a node no tenant ever owned. That phantom is worth
// avoiding, so the refusal has to happen before the write.
//
// Unlike Register, an id that is already taken is REFUSED rather than upserted:
// the enrolment contract is "a new device joins", and letting it take over an
// existing node is exactly the tenant-A-claims-tenant-B's-machine hole the join
// route guards against.
func (r *Registry) RegisterOwned(ctx context.Context, input NodeInput, tenantID, ownerUserID, visibility string, maxDevicesPerUser int) (NodeView, error) {
	_ = ctx
	input.ID = strings.TrimSpace(input.ID)
	if input.ID == "" {
		return NodeView{}, fmt.Errorf("missing node id")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.nodes[input.ID]; ok && existing.ID != "" {
		return NodeView{}, fmt.Errorf("%w: %s", ErrNodeAlreadyRegistered, input.ID)
	}
	if err := r.checkDeviceAllowanceLocked(input.ID, tenantID, ownerUserID, maxDevicesPerUser); err != nil {
		return NodeView{}, err
	}
	now := r.now()
	// Re-registering clears the delete tombstone, mirroring Register: a genuinely
	// re-onboarded node may join again.
	delete(r.deleted, input.ID)
	node := r.mergeLocked(input, now)
	node.Status = StatusOnline
	node.LastSeen = now
	node.Source = firstNonEmpty(node.Source, "registered")
	node = r.applyOwnershipLocked(node, tenantID, ownerUserID, visibility)
	r.nodes[node.ID] = node
	return r.viewLocked(node), r.saveLocked()
}

// SetOwnership assigns ownership with no allowance check.
//
// Kept as the plain entry point for the admin repair path
// (POST /admin/nodes/{id}/claim): an operator fixing a mis-assigned node must not
// be blocked by the very quota they may be repairing. Tenant-facing enrolment
// uses SetOwnershipWithin instead.
func (r *Registry) SetOwnership(ctx context.Context, id, tenantID, ownerUserID, visibility string) (NodeView, error) {
	return r.SetOwnershipWithin(ctx, id, tenantID, ownerUserID, visibility, 0)
}

// SetOwnershipWithin is SetOwnership plus the tenant's node allowance, checked
// and applied under ONE lock.
//
// maxNodes <= 0 means unlimited. The check has to happen inside the same critical
// section as the write: two concurrent enrolments that each read "4 of 5" would
// both succeed and land the tenant at 6, which is exactly what a quota must not
// allow.
//
// Only an assignment that ADDS an occupant is refused:
//
//   - re-saving a node that already belongs to the same member costs nothing;
//   - lowering an allowance never evicts existing devices. It only refuses new
//     enrolments, so a policy change cannot silently orphan machines that are
//     already running — the operator decides what to do with the excess.
func (r *Registry) SetOwnershipWithin(ctx context.Context, id, tenantID, ownerUserID, visibility string, maxDevicesPerUser int) (NodeView, error) {
	_ = ctx
	id = strings.TrimSpace(id)
	if id == "" {
		return NodeView{}, fmt.Errorf("missing node id")
	}
	tenantID = strings.TrimSpace(tenantID)
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.nodes[id]
	if !ok {
		return NodeView{}, os.ErrNotExist
	}
	if err := r.checkDeviceAllowanceLocked(id, tenantID, ownerUserID, maxDevicesPerUser); err != nil {
		return NodeView{}, err
	}
	node = r.applyOwnershipLocked(node, tenantID, ownerUserID, visibility)
	r.nodes[id] = node
	return r.viewLocked(node), r.saveLocked()
}

func (r *Registry) List(ctx context.Context) ([]NodeView, error) {
	_ = ctx
	r.mu.Lock()
	defer r.mu.Unlock()
	items := make([]NodeView, 0, len(r.nodes))
	for _, node := range r.nodes {
		items = append(items, r.viewLocked(node))
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Status != items[j].Status {
			return items[i].Status == StatusOnline
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
	return items, nil
}

func (r *Registry) Get(ctx context.Context, id string) (NodeView, error) {
	_ = ctx
	id = strings.TrimSpace(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.nodes[id]
	if !ok {
		return NodeView{}, os.ErrNotExist
	}
	return r.viewLocked(node), nil
}

func (r *Registry) mergeLocked(input NodeInput, now time.Time) NodeView {
	node := r.nodes[input.ID]
	if node.ID == "" {
		node.ID = input.ID
		node.RegisteredAt = now
	}
	node.UpdatedAt = now
	if v := strings.TrimSpace(input.Name); v != "" {
		node.Name = v
	}
	if node.Name == "" {
		node.Name = input.ID
	}
	if v := strings.TrimSpace(input.Endpoint); v != "" {
		node.Endpoint = v
	}
	if v := strings.TrimSpace(input.WorkspaceDir); v != "" {
		node.WorkspaceDir = v
	}
	if v := strings.TrimSpace(input.GodexHome); v != "" {
		node.GodexHome = v
	}
	if v := strings.TrimSpace(input.Version); v != "" {
		node.Version = v
	}
	if len(input.Capabilities) > 0 {
		node.Capabilities = cleanStrings(input.Capabilities)
	}
	if len(input.Metadata) > 0 {
		node.Metadata = cleanMap(input.Metadata)
	}
	if v := strings.TrimSpace(input.TrustLevel); v != "" {
		node.TrustLevel = v
	}
	// A heartbeat that omits kind (an older node, or one whose config has no
	// value) must not erase a kind already declared: only an explicit value
	// updates it. The default is applied once, so re-normalising an unknown
	// stored value does not re-log on every poll.
	if v := strings.TrimSpace(input.Kind); v != "" {
		node.Kind = NormalizeKind(v)
	}
	if node.Kind == "" {
		node.Kind = DefaultKind
	}
	return node
}

func (r *Registry) viewLocked(node NodeView) NodeView {
	if !node.LastSeen.IsZero() && r.now().Sub(node.LastSeen) > r.offlineAfter {
		node.Status = StatusOffline
	}
	if node.Status == "" {
		node.Status = StatusOffline
	}
	// Applied here, not only on write: a snapshot written before Kind existed
	// (or by an older node) loads without one, and a view that can be empty
	// would force every consumer to re-derive the default. No warning on this
	// path — a legacy record is expected, not a typo, and logging per read
	// would be noise.
	if node.Kind == "" {
		node.Kind = DefaultKind
	}
	// Same reasoning as Kind: a record written before ownership existed loads
	// with an empty visibility, and "private" is the safe reading of that.
	node.Visibility = NormalizeVisibility(node.Visibility)
	// Same reasoning again: a node that has never had a policy set must read as
	// approve, not as "unknown, assume the best".
	node.ExecApproval = NormalizeExecApproval(node.ExecApproval)
	node.Capabilities = append([]string{}, node.Capabilities...)
	node.Metadata = cleanMap(node.Metadata)
	return node
}

func (r *Registry) load() error {
	if strings.TrimSpace(r.path) == "" {
		return nil
	}
	data, err := os.ReadFile(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var stored struct {
		Nodes   []NodeView `json:"nodes"`
		Deleted []struct {
			ID        string    `json:"id"`
			DeletedAt time.Time `json:"deleted_at"`
		} `json:"deleted,omitempty"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		return fmt.Errorf("parse node registry: %w", err)
	}
	for _, node := range stored.Nodes {
		node.ID = strings.TrimSpace(node.ID)
		if node.ID == "" {
			continue
		}
		if node.Name == "" {
			node.Name = node.ID
		}
		r.nodes[node.ID] = node
	}
	for _, del := range stored.Deleted {
		if id := strings.TrimSpace(del.ID); id != "" {
			r.deleted[id] = del.DeletedAt
		}
	}
	return nil
}

func (r *Registry) saveLocked() error {
	if strings.TrimSpace(r.path) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0755); err != nil {
		return err
	}
	nodes := make([]NodeView, 0, len(r.nodes))
	for _, node := range r.nodes {
		nodes = append(nodes, node)
	}
	sort.SliceStable(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	deleted := make([]struct {
		ID        string    `json:"id"`
		DeletedAt time.Time `json:"deleted_at"`
	}, 0, len(r.deleted))
	for id, at := range r.deleted {
		deleted = append(deleted, struct {
			ID        string    `json:"id"`
			DeletedAt time.Time `json:"deleted_at"`
		}{ID: id, DeletedAt: at})
	}
	sort.SliceStable(deleted, func(i, j int) bool { return deleted[i].ID < deleted[j].ID })
	payload, err := json.MarshalIndent(struct {
		Nodes   []NodeView `json:"nodes"`
		Deleted []struct {
			ID        string    `json:"id"`
			DeletedAt time.Time `json:"deleted_at"`
		} `json:"deleted,omitempty"`
	}{Nodes: nodes, Deleted: deleted}, "", "  ")
	if err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	if err := os.WriteFile(tmp, append(payload, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, r.path)
}

func EnsureNodeID(stateDir, preferred string) (string, error) {
	path := filepath.Join(stateDir, "node.json")
	preferred = strings.TrimSpace(preferred)
	if preferred != "" {
		// An explicitly configured node_id (control.node_id / node join --id)
		// is the source of truth: it wins over any earlier auto-generated or
		// stale id in node.json, and node.json is updated to match so the id
		// stays consistent across restarts.
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return "", err
		}
		payload, _ := json.MarshalIndent(map[string]string{"id": preferred}, "", "  ")
		if err := os.WriteFile(path, append(payload, '\n'), 0600); err != nil {
			return "", err
		}
		return preferred, nil
	}
	data, err := os.ReadFile(path)
	if err == nil {
		var stored struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(data, &stored) == nil && strings.TrimSpace(stored.ID) != "" {
			return strings.TrimSpace(stored.ID), nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	id, err := randomID("node_")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return "", err
	}
	payload, _ := json.MarshalIndent(map[string]string{"id": id}, "", "  ")
	if err := os.WriteFile(path, append(payload, '\n'), 0600); err != nil {
		return "", err
	}
	return id, nil
}

func SelfNode(cfg *config.Config, endpoint string) (NodeInput, error) {
	return SelfNodeWithVersion(cfg, endpoint, "dev")
}

func SelfNodeWithVersion(cfg *config.Config, endpoint, godexVersion string) (NodeInput, error) {
	id, err := EnsureNodeID(cfg.StateDir, cfg.Control.NodeID)
	if err != nil {
		return NodeInput{}, err
	}
	name := strings.TrimSpace(cfg.Control.NodeName)
	if name == "" {
		if host, hostErr := os.Hostname(); hostErr == nil {
			name = host
		}
	}
	if name == "" {
		name = filepath.Base(cfg.WorkspaceDir)
	}
	return NodeInput{
		ID:           id,
		Name:         name,
		Endpoint:     endpoint,
		WorkspaceDir: cfg.WorkspaceDir,
		GodexHome:    cfg.HomeDir,
		Version:      firstNonEmpty(godexVersion, "dev"),
		TrustLevel:   strings.TrimSpace(cfg.Control.TrustLevel),
		Capabilities: RuntimeCapabilities(cfg),
		Kind:         NormalizeKind(cfg.Control.Kind),
	}, nil
}

// SetExecApproval stores one node's remote-execution policy (approve | trusted |
// review).
//
// Kept off NodeInput on purpose: NodeInput is decoded straight from a node's own
// register/heartbeat body, so a field there would let a node declare itself
// trusted. Only the owner-only control route and config seeding reach this.
//
// An unknown value is normalised to approve rather than rejected: the registry
// must never be left storing something the policy layer would read as "no
// policy", and approve is the only reading that cannot weaken the gate.
func (r *Registry) SetExecApproval(ctx context.Context, id, execApproval string) (NodeView, error) {
	_ = ctx
	id = strings.TrimSpace(id)
	if id == "" {
		return NodeView{}, fmt.Errorf("missing node id")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.nodes[id]
	if !ok {
		return NodeView{}, os.ErrNotExist
	}
	node.ExecApproval = NormalizeExecApproval(execApproval)
	node.UpdatedAt = r.now()
	r.nodes[id] = node
	return r.viewLocked(node), r.saveLocked()
}

// SeedConfiguredExecApprovals applies config-declared exec policies at startup.
//
// Only DECLARED (non-empty) values are written: an absent key means "this config
// says nothing about the node", so a policy the owner chose in the Nodes panel
// survives a restart. A declared value wins, because the config file is the
// operator's standing intent for that node.
func (r *Registry) SeedConfiguredExecApprovals(ctx context.Context, policies map[string]string) error {
	_ = ctx
	if len(policies) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := false
	for id, declared := range policies {
		id = strings.TrimSpace(id)
		if id == "" || strings.TrimSpace(declared) == "" {
			continue
		}
		node, ok := r.nodes[id]
		if !ok {
			continue
		}
		node.ExecApproval = NormalizeExecApproval(declared)
		r.nodes[id] = node
		changed = true
	}
	if !changed {
		return nil
	}
	return r.saveLocked()
}

// ConfiguredExecApprovals projects the config-declared per-node exec policies
// onto the id→policy map SeedConfiguredExecApprovals consumes. Nodes that
// declare nothing are absent rather than mapped to "approve", so seeding cannot
// overwrite a panel choice with an unstated default.
func ConfiguredExecApprovals(items []config.ControlNodeConfig) map[string]string {
	policies := make(map[string]string, len(items))
	for _, item := range items {
		id := strings.TrimSpace(item.ID)
		declared := strings.TrimSpace(item.ExecApproval)
		if id == "" || declared == "" {
			continue
		}
		policies[id] = declared
	}
	return policies
}

// ConfiguredNodes projects config-declared nodes onto the register DTO.
func ConfiguredNodes(items []config.ControlNodeConfig) []NodeInput {
	nodes := make([]NodeInput, 0, len(items))
	for _, item := range items {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		nodes = append(nodes, NodeInput{
			ID:           id,
			Name:         item.Name,
			Endpoint:     item.Endpoint,
			WorkspaceDir: item.WorkspaceDir,
			GodexHome:    item.GodexHome,
			Version:      item.Version,
			Capabilities: append([]string{}, item.Capabilities...),
		})
	}
	return nodes
}

// CapabilityProviderRelay identifies nodes that support the scoped model route.
const CapabilityProviderRelay = "provider_relay"

const CapabilityWorkspaceTool = "workspace_list_relay"

func RuntimeCapabilities(cfg *config.Config) []string {
	capabilities := []string{"chat", "sessions", "session_ref_replay", "tools", "skills", "packages", "memory", CapabilityProviderRelay}
	if strings.TrimSpace(cfg.Control.ToolExportDir) != "" {
		capabilities = append(capabilities, CapabilityWorkspaceTool)
	}
	if cfg.Tools.Subagent.MaxBatchSize > 0 || cfg.Tools.Subagent.MaxConcurrentJobs > 0 {
		capabilities = append(capabilities, "subagent")
	}
	if cfg.Cron.Enabled || cfg.Heartbeat.Enabled {
		capabilities = append(capabilities, "automation")
	}
	if cfg.Tools.Browser.Enabled {
		capabilities = append(capabilities, "browser")
	}
	if cfg.Feishu.Enabled {
		capabilities = append(capabilities, "feishu")
	}
	if cfg.Weixin.Enabled {
		capabilities = append(capabilities, "weixin")
	}
	return cleanStrings(capabilities)
}

func EndpointForAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
			return addr
		}
		return "http://" + addr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func randomID(prefix string) (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(buf), nil
}

func cleanStrings(values []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func cleanMap(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		out[key] = strings.TrimSpace(value)
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
