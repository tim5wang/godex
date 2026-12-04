package toolruntime

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/platform/tooling"
)

// PermissionDecision represents the outcome of one permission check.
type PermissionDecision string

const (
	PermissionAbstain PermissionDecision = "abstain"
	PermissionAllow   PermissionDecision = "allow"
	PermissionDeny    PermissionDecision = "deny"
	PermissionPending PermissionDecision = "pending"
)

// PermissionStatus is the durable lifecycle state of an approval request.
type PermissionStatus string

const (
	PermissionStatusPending  PermissionStatus = "pending"
	PermissionStatusApproved PermissionStatus = "approved"
	PermissionStatusDenied   PermissionStatus = "denied"
	PermissionStatusExpired  PermissionStatus = "expired"
	PermissionStatusResumed  PermissionStatus = "resumed"
)

// PermissionGrantScope controls how long an approval should remain effective.
type PermissionGrantScope string

const (
	PermissionGrantOnce    PermissionGrantScope = "once"
	PermissionGrantTask    PermissionGrantScope = "task"
	PermissionGrantSession PermissionGrantScope = "session"
	PermissionGrantPattern PermissionGrantScope = "pattern"
)

const (
	InteractiveApprovalModeManual = "manual"
	InteractiveApprovalModeReview = "review"
	InteractiveApprovalModeYOLO   = "yolo"
)

// Per-node remote-execution policies for node_exec.
//
// These mirror noderegistry's constants. toolruntime deliberately keeps no
// dependency on internal/services, so the two sets cannot be shared by import;
// noderegistry's exec_approval_test.go asserts they agree, which is what keeps
// them from drifting apart.
const (
	// NodeExecApprovalApprove requires an interactive approval on every call.
	// This is the DEFAULT: a nil resolver, an unknown node, an empty field and an
	// unrecognised value all land here.
	NodeExecApprovalApprove = "approve"
	// NodeExecApprovalTrusted lets ONE node's node_exec calls run unaided.
	NodeExecApprovalTrusted = "trusted"
	// NodeExecApprovalReview routes the call through the review subagent first.
	NodeExecApprovalReview = "review"
)

const (
	SecurityProfileTrustedLocal   = "trusted-local"
	SecurityProfileGuardedLocal   = "guarded-local"
	SecurityProfileSandboxed      = "sandboxed"
	SecurityProfileStrict         = "strict"
	SecurityProfileHostPrivileged = "host-privileged"
	SecurityProfileDevRepair      = "dev/repair"
)

var defaultTrustedCommandPrefixes = []string{
	"cat ",
	"curl ",
	"date",
	"diff ",
	"echo ",
	"find ",
	"git diff",
	"git log",
	"git show",
	"git status",
	"grep ",
	"head ",
	"jq ",
	"ls",
	"pwd",
	"rg ",
	"sed -n",
	"tail ",
	"uname",
	"wc ",
	"wget ",
	"whoami",
}

// PermissionPolicy controls workspace-wide permission behavior.
type PermissionPolicy struct {
	BlockAutomationMutations bool                      `json:"block_automation_mutations"`
	InteractiveApproval      InteractiveApprovalPolicy `json:"interactive_approval"`
	SecurityProfile          string                    `json:"security_profile,omitempty"`
	// NodeExecPolicy resolves ONE node's remote-execution policy
	// (approve | trusted | review) for node_exec. It is a callback rather than a
	// map so this package keeps its no-dependency posture: the node registry
	// lives in internal/services, which cannot be imported here.
	//
	// nil is not "no policy", it is "approve": a missing wiring must make the
	// gate louder, never quieter. An unknown node id or an unrecognised return
	// value is treated the same way for the same reason.
	NodeExecPolicy func(nodeID string) string `json:"-"`
	// NodeExecTrustedDisabled forfeits per-node "trusted" for this policy. The
	// tightened security profiles set it, because those profiles have no
	// execution isolation behind them — their whole model is manual approval, so
	// an automatic per-node allow would remove the only layer in place.
	NodeExecTrustedDisabled bool `json:"-"`
	// WorkspaceDir is the directory bash / background commands start in (the
	// executor's cmd.Dir). The approval prefix resolves relative paths against it,
	// so `rm -rf ./build` and `rm -rf ./dist` are different grants instead of the
	// same two tokens. Empty means "unknown": a relative path is then refused a
	// pattern rather than being stored relative.
	WorkspaceDir string `json:"workspace_dir,omitempty"`
	// NodeExecWorkspace resolves ONE node's default working directory, used as the
	// containment baseline for node_exec when the call does not name a
	// `workspace_dir` of its own. Like NodeExecPolicy it is a callback so this
	// package keeps its no-dependency posture (the node registry lives in
	// internal/services).
	//
	// nil is not "any directory": an unresolved baseline makes the escape check
	// fail closed, so the command simply is not remembered. That is deliberately
	// the louder direction.
	NodeExecWorkspace func(nodeID string) string `json:"-"`
}

// InteractiveApprovalPolicy configures which remote tool calls require approval.
type InteractiveApprovalPolicy struct {
	Mode                   string   `json:"mode,omitempty"`
	Enabled                bool     `json:"enabled"`
	Sources                []string `json:"sources,omitempty"`
	Tools                  []string `json:"tools,omitempty"`
	TrustedPathPrefixes    []string `json:"trusted_path_prefixes,omitempty"`
	TrustedCommandPrefixes []string `json:"trusted_command_prefixes,omitempty"`
	PendingTTLSeconds      int      `json:"pending_ttl_seconds,omitempty"`
}

// PermissionRequest is the normalized security context for one tool call.
type PermissionRequest struct {
	SessionID string                 `json:"session_id,omitempty"`
	TurnID    string                 `json:"turn_id,omitempty"`
	Source    string                 `json:"source,omitempty"`
	Sender    string                 `json:"sender,omitempty"`
	ToolName  string                 `json:"tool_name"`
	Action    string                 `json:"action,omitempty"`
	Paths     []string               `json:"paths,omitempty"`
	Command   string                 `json:"command,omitempty"`
	Mutation  bool                   `json:"mutation,omitempty"`
	Input     map[string]interface{} `json:"input,omitempty"`
}

// PendingPermission is one request waiting for explicit approval.
type PendingPermission struct {
	ID        string            `json:"id"`
	Status    PermissionStatus  `json:"status,omitempty"`
	Request   PermissionRequest `json:"request"`
	Reason    string            `json:"reason,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	ExpiresAt time.Time         `json:"expires_at,omitempty"`
}

// PermissionOverrideState is one persisted session-scoped override.
type PermissionOverrideState struct {
	Request PermissionRequest `json:"request"`
	Result  PermissionResult  `json:"result"`
	// GrantedBy is a projection of Result.GrantedBy, repeated at the top level so
	// an operator reading GET /sessions/{id}/permissions does not have to look
	// inside the nested result to answer "who gave this". It is never
	// authoritative on its own: Result carries the value that mattered.
	GrantedBy PermissionGrantSource `json:"granted_by,omitempty"`
	Remaining int                   `json:"remaining"`
	ExpiresAt time.Time             `json:"expires_at,omitempty"`
}

// PendingPermissionAudit is one pending approval plus the reason its approval,
// once given, would NOT be remembered as a pattern grant ("" when it would).
//
// The reason is derived at read time from the same fail-closed predicate that
// refuses the grant, so it can never disagree with what the manager would do:
// it answers "why does this keep asking?" without recording anything.
type PendingPermissionAudit struct {
	PendingPermission
	NotRememberedReason string `json:"not_remembered_reason,omitempty"`
}

// PermissionGrantAudit is the read-only observability view of one session:
// which remembered grants exist, who supplied each one, and why the pending
// approvals would not become grants.
type PermissionGrantAudit struct {
	Overrides []PermissionOverrideState `json:"overrides"`
	Pending   []PendingPermissionAudit  `json:"pending"`
}

// PermissionSessionState contains all persisted permission data for one session.
type PermissionSessionState struct {
	Overrides []PermissionOverrideState `json:"overrides,omitempty"`
	Pending   []PendingPermission       `json:"pending,omitempty"`
}

// PermissionResolution describes one completed approval action.
type PermissionResolution struct {
	RequestID              string               `json:"request_id"`
	Decision               PermissionDecision   `json:"decision"`
	Status                 PermissionStatus     `json:"status,omitempty"`
	Scope                  PermissionGrantScope `json:"scope,omitempty"`
	Reason                 string               `json:"reason,omitempty"`
	Request                PermissionRequest    `json:"request"`
	ResolvedAt             time.Time            `json:"resolved_at"`
	Resumed                bool                 `json:"resumed,omitempty"`
	ResumeTurnID           string               `json:"resume_turn_id,omitempty"`
	ResumeStatus           string               `json:"resume_status,omitempty"`
	ResumeOutput           string               `json:"resume_output,omitempty"`
	ResumePendingRequestID string               `json:"resume_pending_request_id,omitempty"`
	ResumeError            string               `json:"resume_error,omitempty"`
}

// PermissionGrantSource names WHO supplied an allow decision. It is a pure
// observation field: nothing in the decision path reads it, so attaching it can
// never widen or narrow access.
type PermissionGrantSource string

const (
	// PermissionGrantedByHuman is a decision a person made through the approval
	// surface (ApprovePending / DenyPending).
	PermissionGrantedByHuman PermissionGrantSource = "human"
	// PermissionGrantedByReviewer is a decision the review subagent made, which
	// AllowPattern then remembers as a prefix grant.
	PermissionGrantedByReviewer PermissionGrantSource = "reviewer"
	// PermissionGrantedByPolicy is a rule that allowed the call by configuration
	// (yolo mode, a trusted command/path prefix, a `trusted` node).
	PermissionGrantedByPolicy PermissionGrantSource = "policy"
)

// PermissionResult is the evaluated policy decision.
type PermissionResult struct {
	Decision PermissionDecision `json:"decision"`
	Reason   string             `json:"reason,omitempty"`
	Scope    string             `json:"scope,omitempty"`
	// GrantedBy records which of the three sources produced this decision, so a
	// reader can tell a human click from an automatic review from a rule. Empty
	// means "not attributed" (older persisted records, and the legacy
	// AllowSession / AllowOnce entry points, which have no provenance to claim).
	GrantedBy PermissionGrantSource `json:"granted_by,omitempty"`
	RequestID string                `json:"request_id,omitempty"`
}

// PermissionRule evaluates a request and optionally returns a policy decision.
type PermissionRule interface {
	Evaluate(PermissionRequest) (PermissionResult, bool)
}

// PermissionReviewer performs an automatic secondary review before deciding
// whether a protected tool call should be allowed or escalated to manual approval.
type PermissionReviewer func(context.Context, PermissionRequest) (PermissionResult, error)

// PermissionRuleFunc adapts a function into a permission rule.
type PermissionRuleFunc func(PermissionRequest) (PermissionResult, bool)

// Evaluate implements PermissionRule.
func (f PermissionRuleFunc) Evaluate(req PermissionRequest) (PermissionResult, bool) {
	return f(req)
}

type permissionOverride struct {
	request   PermissionRequest
	result    PermissionResult
	remaining int
	expiresAt time.Time
	// shellOp is set for a shell pattern grant (bash / background / node_exec).
	// Such a grant is remembered per operation — "this node may run `rm -rf`
	// inside /tmp/scratch" — and matching walks the entries of the same family
	// to check every segment of the incoming command. nil for every other tool.
	shellOp *shellOperation
}

// permissionOverrideTarget is one entry permissionOverrideTargets asks the
// manager to write. Shell pattern grants expand to one target per operation; all
// other scopes produce a single target, exactly as before.
type permissionOverrideTarget struct {
	key string
	op  *shellOperation
}

type parsedPermissionGrant struct {
	kind     PermissionGrantScope
	count    int
	duration time.Duration
}

// PermissionManager stores rules, pending requests, and session-scoped overrides.
type PermissionManager struct {
	mu         sync.RWMutex
	rules      []PermissionRule
	decisions  map[string]permissionOverride
	pending    map[string]PendingPermission
	pendingKey map[string]string
	pendingTTL time.Duration
	now        func() time.Time
	// policy is the last applied policy, kept so a resolver installed AFTER the
	// policy (the node registry only exists once the server starts) can rebuild
	// the rules without waiting for the next ApplyPolicy.
	policy PermissionPolicy
	// nodeExecPolicy outlives ApplyPolicy on purpose: config reloads rebuild the
	// policy from the config file, which knows nothing about the registry. Without
	// this field a reload would silently un-wire the per-node gate.
	nodeExecPolicy func(nodeID string) string
	// nodeExecWorkspace outlives ApplyPolicy for the same reason as nodeExecPolicy:
	// the registry that answers "what is this node's working directory" only exists
	// after the server starts, and a config reload must not un-wire it.
	nodeExecWorkspace func(nodeID string) string
}

// NewPermissionManager creates a permission manager with the provided rules.
func NewPermissionManager(rules ...PermissionRule) *PermissionManager {
	manager := &PermissionManager{
		decisions:  make(map[string]permissionOverride),
		pending:    make(map[string]PendingPermission),
		pendingKey: make(map[string]string),
		pendingTTL: 5 * time.Minute,
		now:        time.Now,
	}
	manager.AddRules(rules...)
	return manager
}

// NewPermissionManagerForPolicy creates a permission manager from one policy.
func NewPermissionManagerForPolicy(policy PermissionPolicy) *PermissionManager {
	manager := NewPermissionManager()
	manager.ApplyPolicy(policy)
	return manager
}

// NewDefaultPermissionManager creates the default workspace permission policy.
func NewDefaultPermissionManager() *PermissionManager {
	return NewPermissionManagerForPolicy(DefaultPermissionPolicy())
}

// DefaultPermissionPolicy returns the default workspace permission policy.
func DefaultPermissionPolicy() PermissionPolicy {
	return PermissionPolicy{
		BlockAutomationMutations: true,
		InteractiveApproval: InteractiveApprovalPolicy{
			Mode:              InteractiveApprovalModeManual,
			Enabled:           true,
			PendingTTLSeconds: 300,
			Sources: []string{
				string(message.SourceWeb),
				string(message.SourceGateway),
				string(message.SourceFeishu),
				string(message.SourceWeixin),
				string(message.SourceCLI),
				string(message.SourceTUI),
				string(message.SourceACP),
			},
			Tools: []string{
				"bash",
				"background",
				"write_file",
				"edit_file",
				"attach_file",
				"skill",
				"memory",
				"task",
				"install_package",
				"remove_package",
				"tool_exchange",
				"cron",
				"heartbeat",
				"browser",
				"desktop",
				// node_exec runs shell on a remote node through the relay. It is
				// also forced through this rule by requiresPerCallApproval, so
				// omitting it from a custom tools list cannot silence the gate.
				"node_exec",
			},
			TrustedPathPrefixes:    []string{},
			TrustedCommandPrefixes: append([]string{}, defaultTrustedCommandPrefixes...),
		},
	}
}

func PermissionPolicyForSecurityProfile(profile, approvalMode string) PermissionPolicy {
	policy := DefaultPermissionPolicy()
	policy.SecurityProfile = normalizeSecurityProfile(profile)
	policy.InteractiveApproval.Mode = normalizeInteractiveApprovalMode(approvalMode)
	switch policy.SecurityProfile {
	case SecurityProfileTrustedLocal:
		policy.InteractiveApproval.Sources = []string{
			string(message.SourceWeb),
			string(message.SourceGateway),
			string(message.SourceFeishu),
			string(message.SourceWeixin),
			string(message.SourceCLI),
			string(message.SourceTUI),
			string(message.SourceACP),
		}
	case SecurityProfileGuardedLocal:
		// Default posture: local CLI/TUI/ACP and remote sources all flow
		// through the same interactive approval rule so the configured
		// mode (manual / review / yolo) is honored uniformly across
		// channels. trusted-local and other profiles inherit the same
		// expanded source list above; only the sandboxed / strict /
		// dev-repair overrides below change it.
	case SecurityProfileSandboxed:
		policy.InteractiveApproval.Mode = InteractiveApprovalModeManual
		policy.InteractiveApproval.TrustedCommandPrefixes = nil
		policy.InteractiveApproval.TrustedPathPrefixes = nil
		// Trusted commands and trusted paths are cleared above for the same
		// reason a per-node trusted policy is refused here: this profile does
		// NOT isolate execution (LocalSandbox holds only directories, and an
		// empty execution mode normalises to direct local execution). The
		// entire security model is "a human approves", so no automatic allow
		// may survive — including one attached to a single node.
		policy.NodeExecTrustedDisabled = true
	case SecurityProfileStrict:
		policy.InteractiveApproval.Mode = InteractiveApprovalModeManual
		policy.InteractiveApproval.TrustedCommandPrefixes = nil
		policy.InteractiveApproval.TrustedPathPrefixes = nil
		// See SecurityProfileSandboxed: no isolation, so no automatic allow.
		policy.NodeExecTrustedDisabled = true
	case SecurityProfileHostPrivileged:
		if policy.InteractiveApproval.Mode == InteractiveApprovalModeYOLO {
			policy.InteractiveApproval.Mode = InteractiveApprovalModeManual
		}
	case SecurityProfileDevRepair:
		policy.InteractiveApproval.Mode = InteractiveApprovalModeManual
		policy.InteractiveApproval.TrustedCommandPrefixes = nil
		policy.InteractiveApproval.TrustedPathPrefixes = nil
		// See SecurityProfileSandboxed: no isolation, so no automatic allow.
		policy.NodeExecTrustedDisabled = true
	}
	return policy
}

// ApplyPolicy replaces the active rule set while preserving pending approvals
// and session-scoped allow/deny overrides.
func (m *PermissionManager) ApplyPolicy(policy PermissionPolicy) {
	if m == nil {
		return
	}
	policy = normalizePermissionPolicy(policy)
	// Reuse the already-installed resolver unless the caller supplies a new one:
	// in production the policy comes from the config file, which cannot know the
	// node registry, so dropping it here would mean the first config reload
	// silently turned every trusted node back into a manual approval.
	m.mu.Lock()
	if policy.NodeExecPolicy == nil {
		policy.NodeExecPolicy = m.nodeExecPolicy
	} else {
		m.nodeExecPolicy = policy.NodeExecPolicy
	}
	if policy.NodeExecWorkspace == nil {
		policy.NodeExecWorkspace = m.nodeExecWorkspace
	} else {
		m.nodeExecWorkspace = policy.NodeExecWorkspace
	}
	m.policy = policy
	m.mu.Unlock()
	m.setPendingTTL(policy.InteractiveApproval.PendingTTLSeconds)
	m.ReplaceRules(permissionRulesForPolicy(policy)...)
}

// SetNodeExecPolicy installs the callback that resolves ONE node's remote
// execution policy (approve | trusted | review) for node_exec.
//
// Separate from ApplyPolicy because the resolver arrives later than the policy:
// the node registry is created when the HTTP server starts, while the permission
// manager is built with the agent's dependencies. Installing it here also makes
// it survive later ApplyPolicy calls (config reloads).
//
// nil is accepted and means "no resolver", which the node_exec rule reads as
// approve for every node — the loud direction, never a silent allow.
func (m *PermissionManager) SetNodeExecPolicy(resolver func(nodeID string) string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.nodeExecPolicy = resolver
	policy := m.policy
	policy.NodeExecPolicy = resolver
	m.policy = policy
	m.mu.Unlock()
	m.ReplaceRules(permissionRulesForPolicy(policy)...)
}

// SetNodeExecWorkspace installs the callback that resolves ONE node's default
// working directory, used as node_exec's containment baseline.
//
// Separate from SetNodeExecPolicy because it answers a different question, and
// because both arrive after the policy is built (the registry exists only once
// the server starts). nil is accepted and means "unknown", which fails the escape
// check closed: the command is not remembered.
func (m *PermissionManager) SetNodeExecWorkspace(resolver func(nodeID string) string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.nodeExecWorkspace = resolver
	policy := m.policy
	policy.NodeExecWorkspace = resolver
	m.policy = policy
	m.mu.Unlock()
}

// currentPolicy returns the last applied policy. It exists so helpers that do
// not already hold the lock (AllowPattern) can consult the per-node settings
// without racing an ApplyPolicy or a SetNodeExecPolicy.
func (m *PermissionManager) currentPolicy() PermissionPolicy {
	if m == nil {
		return PermissionPolicy{}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.policy
}

func (m *PermissionManager) setPendingTTL(seconds int) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if seconds <= 0 {
		m.pendingTTL = 5 * time.Minute
		return
	}
	m.pendingTTL = time.Duration(seconds) * time.Second
}

// AddRules appends ordered permission rules.
func (m *PermissionManager) AddRules(rules ...PermissionRule) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rule := range rules {
		if rule == nil {
			continue
		}
		m.rules = append(m.rules, rule)
	}
}

// ReplaceRules swaps the active ordered rule set.
func (m *PermissionManager) ReplaceRules(rules ...PermissionRule) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rules = nil
	for _, rule := range rules {
		if rule == nil {
			continue
		}
		m.rules = append(m.rules, rule)
	}
}

// Evaluate resolves session overrides first, then static rules, and creates
// pending approval requests when a rule requires user approval.
func (m *PermissionManager) Evaluate(req PermissionRequest) PermissionResult {
	if m == nil {
		return PermissionResult{Decision: PermissionAbstain}
	}
	key := permissionDecisionKey(req)

	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneExpiredLocked()

	patternKey := permissionPatternKeyForPolicy(m.policy, req)
	patternApplies := patternGrantApplies(m.policy, req)
	for _, candidate := range permissionDecisionKeys(m.policy, req) {
		if !patternApplies && patternKey != "" && candidate == patternKey {
			// A remembered prefix grant must not speak for this call. The
			// high-risk floor, a tightened profile, a node whose policy is not
			// `approve`, a request with no node id, and a session with
			// interactive approval switched off all invalidate the pattern HERE
			// rather than only at write time, so an existing grant can never
			// outlive the conditions it was granted under.
			continue
		}
		if result, ok := m.consumeOverrideLocked(candidate); ok {
			return result
		}
	}
	// Shell grants are matched structurally, not by string equality: a grant is
	// (operation, directory) and covers every descendant directory, and ONE
	// command may need several of them. Only when every segment of the command
	// is covered is the call admitted.
	if patternApplies {
		if result, ok := m.consumeShellPatternGrantLocked(req); ok {
			return result
		}
	}
	if pendingID, ok := m.pendingKey[key]; ok {
		pending := m.pending[pendingID]
		return PermissionResult{
			Decision:  PermissionPending,
			Reason:    pending.Reason,
			Scope:     "approval",
			RequestID: pending.ID,
		}
	}

	for _, rule := range m.rules {
		result, handled := rule.Evaluate(req)
		if !handled {
			continue
		}
		if result.Decision == "" {
			result.Decision = PermissionAbstain
		}
		if result.Decision == PermissionPending && strings.TrimSpace(result.Scope) != "review" {
			pending := m.ensurePendingLocked(req, result)
			result.RequestID = pending.ID
			if strings.TrimSpace(result.Reason) == "" {
				result.Reason = pending.Reason
			}
		}
		return result
	}
	return PermissionResult{Decision: PermissionAbstain}
}

// AllowSession records a session-scoped allow decision for the exact request fingerprint.
//
// It is attributed to `policy`: no person clicked and no reviewer judged, it is
// a programmatic grant recorded by a rule.
func (m *PermissionManager) AllowSession(req PermissionRequest) {
	if m == nil {
		return
	}
	m.setSessionDecision(req, PermissionResult{Decision: PermissionAllow, GrantedBy: PermissionGrantedByPolicy, Scope: string(PermissionGrantSession)}, PermissionGrantSession)
}

// AllowOnce records a one-time allow decision for the exact request fingerprint.
//
// Attributed to `policy` for the same reason as AllowSession.
func (m *PermissionManager) AllowOnce(req PermissionRequest) {
	m.allowOnceBy(req, PermissionGrantedByPolicy)
}

// allowOnceBy records a single-use allow and names who supplied it.
//
// The source is a parameter because one call site has a different answer: when
// the REVIEWER approved but the request cannot be remembered as a prefix, the
// reviewer is still the one who said yes, so the record must not claim `policy`.
func (m *PermissionManager) allowOnceBy(req PermissionRequest, source PermissionGrantSource) {
	if m == nil {
		return
	}
	m.setSessionDecision(req, PermissionResult{Decision: PermissionAllow, GrantedBy: source, Scope: string(PermissionGrantOnce)}, PermissionGrantOnce)
}

// AllowPattern records a pattern-scoped allow decision so that any future
// request that resolves to the same command/path pattern within the
// same session is admitted without re-running the permission rules.
// This is the cached fast path used by the review-mode interceptor when
// the configured reviewer returns ALLOW, so that repeated invocations of
// the same command do not have to call the reviewer subagent every
// time. It is a no-op (well, a one-time fallback) when the request does
// not produce a stable pattern (for example bash commands that
// ClassifyShellCommandRisk cannot fingerprint, or tool calls with no
// paths), and for node_exec requests whose pattern the per-node policy does
// not allow to be remembered (see patternGrantApplies).
func (m *PermissionManager) AllowPattern(req PermissionRequest, reason string) {
	if m == nil {
		return
	}
	policy := m.currentPolicy()
	if isShellPatternTool(req.ToolName) {
		resolution := resolveShellCommandPattern(policy, req)
		if resolution.Note != "" {
			if resolution.Fatal {
				// The command's own value is unknown ($(...), a glob, an unset
				// variable, an untrackable cd). Recording ANYTHING - even a
				// single-use grant - would let the very next identically-written
				// command slip past approval, which is exactly the bypass this card
				// removes. Refuse, so it asks again.
				return
			}
			// Resolvable but not scoped (node_exec without a node id): keep the
			// older single-use fallback so the reviewed call itself still runs.
			m.allowOnceBy(req, PermissionGrantedByReviewer)
			return
		}
	}
	if !patternGrantApplies(policy, req) {
		// A pattern exists, but this request's policy refuses to remember it
		// (high-risk command, escaping path, tightened profile, interactive
		// approval off). Recording nothing - not even a one-shot - is
		// deliberate: the command must re-enter approval next time, and a once
		// grant here would silently satisfy that next call.
		//
		// ShellPatternRefusal reports the same refusal to a human, so this stays
		// explainable instead of silently dropping the grant.
		return
	}
	if permissionPatternKeyForPolicy(policy, req) == "" {
		// No stable pattern for this request (a tool with no paths, for example)
		// - fall back to one-time so the call still goes through and we do not
		// accidentally widen the grant beyond a single fingerprint.
		m.allowOnceBy(req, PermissionGrantedByReviewer)
		return
	}
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" {
		trimmed = "auto-approved by permission review"
	}
	m.setSessionDecision(req, PermissionResult{Decision: PermissionAllow, Reason: trimmed, GrantedBy: PermissionGrantedByReviewer, Scope: string(PermissionGrantPattern)}, PermissionGrantPattern)
}

// DenySession records a session-scoped deny decision for the exact request fingerprint.
func (m *PermissionManager) DenySession(req PermissionRequest, reason string) {
	if m == nil {
		return
	}
	m.setSessionDecision(req, PermissionResult{
		Decision: PermissionDeny,
		Reason:   strings.TrimSpace(reason),
		Scope:    string(PermissionGrantSession),
	}, PermissionGrantSession)
}

// ListPending returns pending permission requests for one session.
func (m *PermissionManager) ListPending(sessionID string) []PendingPermission {
	if m == nil {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneExpiredLocked()

	items := make([]PendingPermission, 0, len(m.pending))
	for _, item := range m.pending {
		if sessionID != "" && item.Request.SessionID != sessionID {
			continue
		}
		items = append(items, clonePendingPermission(item))
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].CreatedAt.Before(items[j].CreatedAt)
	})
	return items
}

// ExportSession returns the persisted permission state for one session.
func (m *PermissionManager) ExportSession(sessionID string) PermissionSessionState {
	if m == nil {
		return PermissionSessionState{}
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return PermissionSessionState{}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneExpiredLocked()

	state := PermissionSessionState{}
	for _, override := range m.decisions {
		if strings.TrimSpace(override.request.SessionID) != sessionID {
			continue
		}
		state.Overrides = append(state.Overrides, PermissionOverrideState{
			Request:   clonePermissionRequest(override.request),
			Result:    override.result,
			GrantedBy: override.result.GrantedBy,
			Remaining: override.remaining,
			ExpiresAt: override.expiresAt,
		})
	}
	sort.Slice(state.Overrides, func(i, j int) bool {
		return permissionDecisionKey(state.Overrides[i].Request) < permissionDecisionKey(state.Overrides[j].Request)
	})

	for _, pending := range m.pending {
		if strings.TrimSpace(pending.Request.SessionID) != sessionID {
			continue
		}
		state.Pending = append(state.Pending, clonePendingPermission(pending))
	}
	sort.Slice(state.Pending, func(i, j int) bool {
		if state.Pending[i].CreatedAt.Equal(state.Pending[j].CreatedAt) {
			return state.Pending[i].ID < state.Pending[j].ID
		}
		return state.Pending[i].CreatedAt.Before(state.Pending[j].CreatedAt)
	})
	return state
}

// RestoreSession replaces the persisted permission state for one session.
func (m *PermissionManager) RestoreSession(sessionID string, state PermissionSessionState) {
	if m == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}

	m.ResetSession(sessionID)

	m.mu.Lock()
	defer m.mu.Unlock()

	for _, item := range state.Overrides {
		req := clonePermissionRequest(item.Request)
		if strings.TrimSpace(req.SessionID) == "" {
			req.SessionID = sessionID
		}
		if strings.TrimSpace(req.SessionID) != sessionID {
			continue
		}
		scope := storedPermissionGrantScope(item)
		if requiresPerCallApproval(req) {
			// A wider grant persisted by an older build must not resurrect a
			// bypass for a per-call tool. A `pattern` grant IS restorable — it is
			// (node, operation, directory), which is exactly what this build
			// remembers — but only while patternGrantApplies still holds; anything
			// above `pattern` is dropped.
			if scope != PermissionGrantOnce && !(scope == PermissionGrantPattern && patternGrantApplies(m.policy, req)) {
				continue
			}
		}
		// Re-derive the storage keys from the persisted request rather than trusting
		// a key written by an older build: a P5 grant keyed by "first two tokens"
		// must not survive as-is, it is re-keyed under the parsed semantics (and an
		// unresolvable command simply matches its own exact fingerprint again).
		for _, target := range m.permissionOverrideTargets(req, scope) {
			m.decisions[target.key] = permissionOverride{
				request:   req,
				result:    item.Result,
				remaining: item.Remaining,
				expiresAt: item.ExpiresAt,
				shellOp:   target.op,
			}
		}
	}

	for _, item := range state.Pending {
		pending := clonePendingPermission(item)
		if strings.TrimSpace(pending.Request.SessionID) == "" {
			pending.Request.SessionID = sessionID
		}
		if strings.TrimSpace(pending.Request.SessionID) != sessionID {
			continue
		}
		if pending.ID == "" {
			pending.ID = pendingPermissionID(permissionDecisionKey(pending.Request))
		}
		if pending.CreatedAt.IsZero() {
			pending.CreatedAt = m.nowUTCLocked()
		}
		if pending.ExpiresAt.IsZero() {
			pending.ExpiresAt = pending.CreatedAt.Add(m.pendingTTL)
		}
		if pending.Status == "" {
			pending.Status = PermissionStatusPending
		}
		m.pending[pending.ID] = pending
		m.pendingKey[permissionDecisionKey(pending.Request)] = pending.ID
	}
}

// ApprovePending resolves a pending request and records either a one-time or
// session-scoped allow decision.
func (m *PermissionManager) ApprovePending(sessionID, requestID string, scope PermissionGrantScope) (PermissionResolution, error) {
	if m == nil {
		return PermissionResolution{}, fmt.Errorf("permission manager unavailable")
	}
	if scope == "" {
		scope = PermissionGrantSession
	}
	parsed, err := parsePermissionGrantScope(scope)
	if err != nil {
		return PermissionResolution{}, err
	}
	if parsed.kind == "" {
		parsed.kind = PermissionGrantSession
	}
	if parsed.kind != PermissionGrantOnce && parsed.kind != PermissionGrantTask && parsed.kind != PermissionGrantSession && parsed.kind != PermissionGrantPattern && parsed.kind != "count" && parsed.kind != "timebox" {
		return PermissionResolution{}, fmt.Errorf("unsupported permission grant scope %q", scope)
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	pending, ok := m.pending[requestID]
	if !ok || !sameSession(pending.Request.SessionID, sessionID) {
		return PermissionResolution{}, fmt.Errorf("permission request not found")
	}
	if requiresPerCallApproval(pending.Request) {
		// Report and record the scope actually granted: a client asking for a
		// session grant on a per-call tool must not be told (or given) one.
		// A per-call tool can still remember its node + command prefix, so
		// `session` becomes `pattern` rather than `once` — but never anything
		// wider than that.
		widened := widenPerCallGrant(parsed, m.policy, pending.Request)
		if widened.kind != parsed.kind {
			scope = widened.kind
		}
		parsed = widened
	}
	if isShellPatternTool(pending.Request.ToolName) && (parsed.kind == PermissionGrantSession || parsed.kind == PermissionGrantPattern) {
		// See setSessionDecisionLocked: the shell tools remember parsed
		// (operation, directory) grants, so a session ask is reported as pattern.
		if patternGrantApplies(m.policy, pending.Request) {
			parsed = parsedPermissionGrant{kind: PermissionGrantPattern}
			scope = PermissionGrantPattern
		} else {
			parsed = parsedPermissionGrant{kind: PermissionGrantOnce}
			scope = PermissionGrantOnce
		}
	}
	// An unresolvable shell command is stored as a single-use grant. Report the
	// same thing here, so a client is never told it got a durable grant it does
	// not have (and so the refusal is observable instead of looking like a
	// normal remember).
	if downgraded := m.downgradeUnresolvableShellGrant(parsed, pending.Request); downgraded.kind != parsed.kind {
		parsed = downgraded
		scope = parsed.kind
	}
	scope = parsedScopeString(parsed, scope)
	if m.pendingExpiredLocked(pending) {
		delete(m.pending, requestID)
		delete(m.pendingKey, permissionDecisionKey(pending.Request))
		return PermissionResolution{}, fmt.Errorf("permission request expired")
	}
	delete(m.pending, requestID)
	delete(m.pendingKey, permissionDecisionKey(pending.Request))
	m.setSessionDecisionLocked(pending.Request, PermissionResult{
		Decision:  PermissionAllow,
		GrantedBy: PermissionGrantedByHuman,
		Scope:     string(scope),
	}, scope)
	return PermissionResolution{
		RequestID:  requestID,
		Decision:   PermissionAllow,
		Status:     PermissionStatusApproved,
		Scope:      scope,
		Request:    clonePermissionRequest(pending.Request),
		ResolvedAt: time.Now().UTC(),
	}, nil
}

// DenyPending resolves a pending request and records a session-scoped deny decision.
func (m *PermissionManager) DenyPending(sessionID, requestID, reason string) (PermissionResolution, error) {
	if m == nil {
		return PermissionResolution{}, fmt.Errorf("permission manager unavailable")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	pending, ok := m.pending[requestID]
	if !ok || !sameSession(pending.Request.SessionID, sessionID) {
		return PermissionResolution{}, fmt.Errorf("permission request not found")
	}
	delete(m.pending, requestID)
	delete(m.pendingKey, permissionDecisionKey(pending.Request))
	trimmedReason := strings.TrimSpace(reason)
	if trimmedReason == "" {
		trimmedReason = "permission request denied"
	}
	m.setSessionDecisionLocked(pending.Request, PermissionResult{
		Decision:  PermissionDeny,
		Reason:    trimmedReason,
		GrantedBy: PermissionGrantedByHuman,
		Scope:     string(PermissionGrantSession),
	}, PermissionGrantSession)
	return PermissionResolution{
		RequestID:  requestID,
		Decision:   PermissionDeny,
		Status:     PermissionStatusDenied,
		Scope:      PermissionGrantSession,
		Reason:     trimmedReason,
		Request:    clonePermissionRequest(pending.Request),
		ResolvedAt: time.Now().UTC(),
	}, nil
}

// CancelPending removes a pending request without recording an allow or deny
// decision. It is intended for work that was canceled before a user decision.
func (m *PermissionManager) CancelPending(sessionID, requestID string) bool {
	if m == nil {
		return false
	}
	sessionID = strings.TrimSpace(sessionID)
	requestID = strings.TrimSpace(requestID)
	if sessionID == "" || requestID == "" {
		return false
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	pending, ok := m.pending[requestID]
	if !ok || !sameSession(pending.Request.SessionID, sessionID) {
		return false
	}
	delete(m.pending, requestID)
	delete(m.pendingKey, permissionDecisionKey(pending.Request))
	return true
}

// ResetSession clears all session-scoped decisions and pending requests for one session.
func (m *PermissionManager) ResetSession(sessionID string) {
	if m == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix := sessionID + "|"
	for key := range m.decisions {
		if strings.HasPrefix(key, prefix) {
			delete(m.decisions, key)
		}
	}
	for id, pending := range m.pending {
		if pending.Request.SessionID != sessionID {
			continue
		}
		delete(m.pendingKey, permissionDecisionKey(pending.Request))
		delete(m.pending, id)
	}
}

func (m *PermissionManager) setSessionDecision(req PermissionRequest, result PermissionResult, scope PermissionGrantScope) {
	req.SessionID = strings.TrimSpace(req.SessionID)
	if req.SessionID == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSessionDecisionLocked(req, result, scope)
}

func (m *PermissionManager) setSessionDecisionLocked(req PermissionRequest, result PermissionResult, scope PermissionGrantScope) {
	if req.SessionID == "" {
		return
	}
	parsed, err := parsePermissionGrantScope(scope)
	if err != nil {
		parsed = parsedPermissionGrant{kind: PermissionGrantSession}
	}
	if requiresPerCallApproval(req) {
		if result.Decision == PermissionAllow {
			// A `session` (or `pattern`) grant on a per-call tool means "remember
			// the node + command prefix", which is the narrowest thing node_exec
			// can remember. task / session / count / timebox still collapse to a
			// single use; deny keeps its old one-call lifetime.
			widened := widenPerCallGrant(parsed, m.policy, req)
			if widened.kind != parsed.kind {
				scope = widened.kind
			}
			parsed = widened
		} else {
			parsed = parsedPermissionGrant{kind: PermissionGrantOnce}
			scope = PermissionGrantOnce
		}
		// Report what was actually stored, so a caller that asked for
		// "session" is never told (or persisted) a scope it did not get.
		result.Scope = string(parsed.kind)
	}
	if result.Decision == PermissionAllow {
		// Shell tools remember ONE thing: the parsed (operation, directory)
		// grants. A `session` or `pattern` ask therefore becomes `pattern` for
		// bash / background as well as node_exec, so both share one semantic —
		// which is what makes "every segment must be covered" meaningful across
		// tools. `task` / `count` / `timebox` keep their rep-driving meaning, and
		// `once` stays a single exact call.
		if isShellPatternTool(req.ToolName) && (parsed.kind == PermissionGrantSession || parsed.kind == PermissionGrantPattern) {
			if patternGrantApplies(m.policy, req) {
				parsed = parsedPermissionGrant{kind: PermissionGrantPattern}
				// The scope string is the persisted form, so it has to follow the
				// kind. count / timebox carry their parameter in the string and are
				// left alone here, which is why this assignment is guarded rather
				// than unconditional.
				scope = PermissionGrantPattern
			} else {
				parsed = parsedPermissionGrant{kind: PermissionGrantOnce}
				scope = PermissionGrantOnce
			}
		}
		downgraded := m.downgradeUnresolvableShellGrant(parsed, req)
		if downgraded.kind != parsed.kind {
			parsed = downgraded
			scope = parsed.kind
		}
	}
	scope = parsedScopeString(parsed, scope)
	// Report what was actually stored, so a caller that asked for "session" is
	// never told (or persisted) a scope it did not get.
	result.Scope = string(parsed.kind)
	override := permissionOverride{request: clonePermissionRequest(req), result: result, remaining: -1}
	switch parsed.kind {
	case PermissionGrantOnce:
		override.remaining = 1
	case "count":
		override.remaining = parsed.count
	case "timebox":
		override.expiresAt = m.nowUTCLocked().Add(parsed.duration)
	}
	for _, target := range m.permissionOverrideTargets(req, scope) {
		stored := override
		stored.shellOp = target.op
		m.decisions[target.key] = stored
	}
	exactKey := permissionDecisionKey(req)
	if pendingID, ok := m.pendingKey[exactKey]; ok {
		delete(m.pendingKey, exactKey)
		delete(m.pending, pendingID)
	}
}

// parsedScopeString keeps the persisted scope string in step with the parsed
// grant.
//
// `count:2` and `timebox:10m` carry their parameter in the string itself, so
// rewriting them to the bare kind would turn a bounded grant into an unbounded
// one the next time it is parsed. Only the plain kinds are rewritten.
func parsedScopeString(parsed parsedPermissionGrant, current PermissionGrantScope) PermissionGrantScope {
	switch parsed.kind {
	case "count", "timebox":
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(string(current))), string(parsed.kind)+":") {
			return current
		}
		return PermissionGrantScope(parsed.kind)
	default:
		return PermissionGrantScope(parsed.kind)
	}
}

// downgradeUnresolvableShellGrant collapses any grant wider than one call down to
// a single use when the shell command cannot be resolved statically.
//
// Without this, approving `rm -rf $(cat targets)` under a session or pattern scope
// would leave an exact-fingerprint allow behind, and the second identical call
// would be admitted without asking. The user's decision was "unresolvable means
// no caching", so the grant must cover the approved call and nothing else.
func (m *PermissionManager) downgradeUnresolvableShellGrant(parsed parsedPermissionGrant, req PermissionRequest) parsedPermissionGrant {
	if parsed.kind == PermissionGrantOnce || parsed.kind == "count" || parsed.kind == "timebox" {
		return parsed
	}
	if !isShellPatternTool(req.ToolName) {
		return parsed
	}
	if !resolveShellCommandPattern(m.policy, req).Fatal {
		return parsed
	}
	return parsedPermissionGrant{kind: PermissionGrantOnce}
}

// permissionOverrideTargets maps a grant onto the decision-map entries it creates.
//
// A pattern grant on a shell tool expands to one entry per parsed operation, so a
// command with N segments can be covered by N independent (operation, directory)
// grants and re-matched later in any combination. Everything else — and a shell
// tool whose command cannot be resolved statically — keeps the previous single
// exact-key entry, so this widening never invents a key that P5 would have
// refused.
func (m *PermissionManager) permissionOverrideTargets(req PermissionRequest, scope PermissionGrantScope) []permissionOverrideTarget {
	if parsed, err := parsePermissionGrantScope(scope); err == nil && parsed.kind == PermissionGrantPattern && isShellPatternTool(req.ToolName) {
		if resolution := resolveShellCommandPattern(m.policy, req); resolution.Note == "" {
			targets := make([]permissionOverrideTarget, 0, len(resolution.Pattern.Ops))
			for i := range resolution.Pattern.Ops {
				op := resolution.Pattern.Ops[i]
				// Each (operation, directory) pair is stored once. Re-approving
				// the same pair must overwrite, never accumulate duplicates.
				targets = append(targets, permissionOverrideTarget{
					key: shellOperationGrantKey(resolution.Pattern, op),
					op:  &op,
				})
			}
			return dedupePermissionOverrideTargets(targets)
		}
	}
	return []permissionOverrideTarget{{key: permissionOverrideKey(m.policy, req, scope)}}
}

func dedupePermissionOverrideTargets(targets []permissionOverrideTarget) []permissionOverrideTarget {
	seen := make(map[string]struct{}, len(targets))
	out := make([]permissionOverrideTarget, 0, len(targets))
	for _, target := range targets {
		if _, ok := seen[target.key]; ok {
			continue
		}
		seen[target.key] = struct{}{}
		out = append(out, target)
	}
	return out
}

func (m *PermissionManager) consumeOverrideLocked(key string) (PermissionResult, bool) {
	override, ok := m.decisions[key]
	if !ok {
		return PermissionResult{}, false
	}
	if !override.expiresAt.IsZero() && !m.nowUTCLocked().Before(override.expiresAt) {
		delete(m.decisions, key)
		return PermissionResult{}, false
	}
	if override.remaining == 1 {
		delete(m.decisions, key)
	} else if override.remaining > 1 {
		override.remaining--
		m.decisions[key] = override
	}
	return override.result, true
}

// consumeShellPatternGrantLocked admits a shell command from remembered
// (operation, directory) grants.
//
// The rule is "all segments must hit": grants for the same family are collected
// first, and the command is admitted only when EVERY one of its operations is
// covered by some grant. One uncovered segment re-opens approval for the whole
// line, because the shell runs the line as a unit — there is no way to allow part
// of it. Whether a grant is still usable at all is decided earlier by
// patternGrantApplies, which Evaluate checks before calling this.
//
// A consumed `once` grant is removed; a repeating grant is left in place, so a
// remembered pattern keeps working while a single-use grant does not.
func (m *PermissionManager) consumeShellPatternGrantLocked(req PermissionRequest) (PermissionResult, bool) {
	if !isShellPatternTool(req.ToolName) {
		return PermissionResult{}, false
	}
	resolution := resolveShellCommandPattern(m.policy, req)
	if resolution.Note != "" || len(resolution.Pattern.Ops) == 0 {
		return PermissionResult{}, false
	}

	prefix := shellGrantFamilyPrefix(resolution.Pattern)
	matchedKeys := make(map[string]struct{}, len(resolution.Pattern.Ops))
	matched := make([]shellOperation, 0, len(resolution.Pattern.Ops))
	for _, key := range sortedDecisionKeys(m.decisions) {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		entry := m.decisions[key]
		if entry.shellOp == nil {
			continue
		}
		if !entry.expiresAt.IsZero() && !m.nowUTCLocked().Before(entry.expiresAt) {
			continue
		}
		if entry.result.Decision != PermissionAllow {
			continue
		}
		matched = append(matched, *entry.shellOp)
		matchedKeys[key] = struct{}{}
	}
	if !shellPatternFullyCovered(resolution.Pattern, matched) {
		return PermissionResult{}, false
	}

	// Consume the single-use grants this command used up. A repeating grant
	// (remaining != 1) stays, which is what "remember this directory" means.
	result := PermissionResult{Decision: PermissionAllow, Scope: string(PermissionGrantPattern)}
	for _, key := range sortedDecisionKeys(m.decisions) {
		if _, ok := matchedKeys[key]; !ok {
			continue
		}
		entry := m.decisions[key]
		result = entry.result
		if entry.remaining == 1 {
			delete(m.decisions, key)
		}
	}
	return result, true
}

func (m *PermissionManager) ensurePendingLocked(req PermissionRequest, result PermissionResult) PendingPermission {
	key := permissionDecisionKey(req)
	if pendingID, ok := m.pendingKey[key]; ok {
		return m.pending[pendingID]
	}
	reason := strings.TrimSpace(result.Reason)
	if reason == "" {
		reason = "approval required before running this tool"
	}
	pending := PendingPermission{
		ID:        pendingPermissionID(key),
		Status:    PermissionStatusPending,
		Request:   clonePermissionRequest(req),
		Reason:    reason,
		CreatedAt: m.nowUTCLocked(),
	}
	pending.ExpiresAt = pending.CreatedAt.Add(m.pendingTTL)
	m.pending[pending.ID] = pending
	m.pendingKey[key] = pending.ID
	return pending
}

func (m *PermissionManager) nowUTCLocked() time.Time {
	if m == nil || m.now == nil {
		return time.Now().UTC()
	}
	return m.now().UTC()
}

func (m *PermissionManager) pendingExpiredLocked(pending PendingPermission) bool {
	if pending.ExpiresAt.IsZero() {
		return false
	}
	return !m.nowUTCLocked().Before(pending.ExpiresAt)
}

func (m *PermissionManager) pruneExpiredLocked() {
	if m == nil {
		return
	}
	now := m.nowUTCLocked()
	for key, override := range m.decisions {
		if !override.expiresAt.IsZero() && !now.Before(override.expiresAt) {
			delete(m.decisions, key)
		}
	}
	for id, pending := range m.pending {
		if pending.ExpiresAt.IsZero() || now.Before(pending.ExpiresAt) {
			continue
		}
		delete(m.pending, id)
		delete(m.pendingKey, permissionDecisionKey(pending.Request))
	}
}

// RequestApproval creates or reuses a pending approval request for one tool call.
func (m *PermissionManager) RequestApproval(req PermissionRequest, reason string) PermissionResult {
	if m == nil {
		return PermissionResult{Decision: PermissionPending, Reason: strings.TrimSpace(reason), Scope: "approval"}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pending := m.ensurePendingLocked(req, PermissionResult{
		Decision: PermissionPending,
		Reason:   strings.TrimSpace(reason),
		Scope:    "approval",
	})
	return PermissionResult{
		Decision:  PermissionPending,
		Reason:    pending.Reason,
		Scope:     "approval",
		RequestID: pending.ID,
	}
}

// NewPermissionInterceptor applies permission checks before tool execution.
func NewPermissionInterceptor(manager *PermissionManager) BeforeInterceptor {
	return NewPermissionInterceptorWithReview(manager, nil)
}

// NewPermissionInterceptorWithReview applies permission checks and optionally
// runs an automatic review pass before falling back to manual approval.
func NewPermissionInterceptorWithReview(manager *PermissionManager, reviewer PermissionReviewer) BeforeInterceptor {
	return func(ctx context.Context, call *ToolCall) (*ToolResult, error) {
		_ = ctx
		req := PermissionRequestFromCall(*call)
		result := manager.Evaluate(req)
		switch result.Decision {
		case PermissionDeny:
			reason := strings.TrimSpace(result.Reason)
			if reason == "" {
				reason = "tool call denied by permission policy"
			}
			return nil, ErrPermissionDenied{
				Tool:   req.ToolName,
				Action: req.Action,
				Reason: reason,
			}
		case PermissionPending:
			if strings.TrimSpace(result.Scope) == "review" {
				result = resolveReviewedPermission(ctx, manager, reviewer, req, result)
				switch result.Decision {
				case PermissionAllow:
					// Cache the reviewer's allow decision so subsequent
					// invocations of the same command pattern do not have
					// to spin up the reviewer subagent again. We prefer
					// pattern-scoped grants so high-frequency commands
					// (e.g. repeated `git status` calls) only pay the
					// LLM cost once per session.
					manager.AllowPattern(req, result.Reason)
					markApprovedShellCommand(call, req)
					return nil, nil
				case PermissionDeny:
					reason := strings.TrimSpace(result.Reason)
					if reason == "" {
						reason = "tool call denied by automatic review"
					}
					return nil, ErrPermissionDenied{
						Tool:   req.ToolName,
						Action: req.Action,
						Reason: reason,
					}
				}
			}
			reason := strings.TrimSpace(result.Reason)
			if reason == "" {
				reason = "tool call requires approval"
			}
			return nil, ErrPermissionPending{
				Tool:      req.ToolName,
				Action:    req.Action,
				RequestID: result.RequestID,
				Reason:    reason,
			}
		case PermissionAllow:
			markApprovedShellCommand(call, req)
			return nil, nil
		default:
			return nil, nil
		}
	}
}

func resolveReviewedPermission(ctx context.Context, manager *PermissionManager, reviewer PermissionReviewer, req PermissionRequest, initial PermissionResult) PermissionResult {
	fallback := func(reason string) PermissionResult {
		reason = strings.TrimSpace(reason)
		if reason == "" {
			reason = initial.Reason
		}
		if strings.TrimSpace(reason) == "" {
			reason = "automatic review requested manual approval"
		}
		return manager.RequestApproval(req, reason)
	}
	if reviewer == nil {
		return fallback("automatic review is unavailable; manual approval required")
	}
	reviewed, err := reviewer(ctx, req)
	if err != nil {
		return fallback(fmt.Sprintf("automatic review failed: %v", err))
	}
	switch reviewed.Decision {
	case PermissionAllow, PermissionDeny:
		return reviewed
	case PermissionPending:
		if strings.TrimSpace(reviewed.RequestID) != "" {
			return reviewed
		}
		return fallback(reviewed.Reason)
	default:
		return fallback(reviewed.Reason)
	}
}

func markApprovedShellCommand(call *ToolCall, req PermissionRequest) {
	toolName := strings.ToLower(strings.TrimSpace(req.ToolName))
	if call == nil || (toolName != "bash" && toolName != "background") {
		return
	}
	command := strings.TrimSpace(req.Command)
	if command == "" {
		return
	}
	names, err := tooling.DisallowedShellCommands(command)
	if err != nil || len(names) == 0 {
		return
	}
	if call.NormalizedInput == nil {
		call.NormalizedInput = map[string]interface{}{}
	}
	call.NormalizedInput["_allow_unlisted_commands"] = true
}

// PermissionRequestFromCall converts a runtime tool call into a permission request.
func PermissionRequestFromCall(call ToolCall) PermissionRequest {
	req := PermissionRequest{
		SessionID: strings.TrimSpace(call.SessionContext.SessionID),
		TurnID:    strings.TrimSpace(call.SessionContext.Metadata["turn_id"]),
		Source:    strings.TrimSpace(call.SessionContext.Source),
		Sender:    strings.TrimSpace(call.SessionContext.Sender),
		ToolName:  strings.TrimSpace(call.Name),
		Action:    inferPermissionAction(strings.TrimSpace(call.Name), call.NormalizedInput),
		Paths:     extractPermissionPaths(call.NormalizedInput),
		Command:   strings.TrimSpace(asString(call.NormalizedInput["command"])),
		Mutation:  inferPermissionMutation(strings.TrimSpace(call.Name), call.NormalizedInput),
		Input:     cloneStringAnyMap(call.NormalizedInput),
	}
	return req
}

// NewAutomationMutationRule blocks capability mutations during active automation runs.
func NewAutomationMutationRule() PermissionRule {
	return newAutomationMutationRule(true)
}

func newAutomationMutationRule(enabled bool) PermissionRule {
	return PermissionRuleFunc(func(req PermissionRequest) (PermissionResult, bool) {
		if !enabled {
			return PermissionResult{}, false
		}
		switch req.Source {
		case string(message.SourceCron), string(message.SourceHeartbeat):
		default:
			return PermissionResult{}, false
		}

		switch req.ToolName {
		case "cron":
			switch req.Action {
			case "create", "update", "toggle", "delete":
				return PermissionResult{
					Decision: PermissionDeny,
					Reason:   "cron schedule mutations are disabled during active automation runs; execute the scheduled work instead",
					Scope:    "policy",
				}, true
			}
		case "heartbeat":
			switch req.Action {
			case "set", "toggle":
				return PermissionResult{
					Decision: PermissionDeny,
					Reason:   "heartbeat configuration changes are disabled during active automation runs; execute the scheduled work instead",
					Scope:    "policy",
				}, true
			}
		case "tool_exchange":
			if req.Mutation {
				return PermissionResult{
					Decision: PermissionDeny,
					Reason:   "tool bundle mutations are disabled during active automation runs; execute the scheduled work instead",
					Scope:    "policy",
				}, true
			}
		case "manage_session":
			if req.Mutation {
				return PermissionResult{
					Decision: PermissionDeny,
					Reason:   "session-management mutations are disabled during active automation runs; execute the scheduled work instead",
					Scope:    "policy",
				}, true
			}
		}
		return PermissionResult{}, false
	})
}

// newNodeExecApprovalRule builds the node_exec gate.
//
// This rule exists SEPARATELY from newInteractiveApprovalRule because node_exec
// must not inherit any of that rule's global escapes:
//
//   - it does not read InteractiveApproval.Enabled, so `interactive_approval_enabled:
//     false` (which makes the general rule return nil) cannot silence it;
//   - it does not read InteractiveApproval.Sources, so a cron / heartbeat turn
//     that no whitelist mentions is still gated;
//   - it does not read InteractiveApproval.Mode, so yolo cannot auto-approve a
//     remote command and review mode cannot speak for an `approve` node. The
//     per-node setting is the only thing that decides, which is the whole point
//     of moving this policy out of the global switch.
//
// The failure mode is always the same: when the answer is not an explicit
// `trusted`, the call goes to a human. A nil resolver, an unknown node id, an
// empty id, and an unrecognised value are all "approve".
func newNodeExecApprovalRule(policy PermissionPolicy) PermissionRule {
	return PermissionRuleFunc(func(req PermissionRequest) (PermissionResult, bool) {
		if strings.ToLower(strings.TrimSpace(req.ToolName)) != "node_exec" {
			return PermissionResult{}, false
		}
		nodeID := strings.TrimSpace(asString(req.Input["id"]))
		execApproval := resolveNodeExecApproval(policy, nodeID)
		if execApproval == NodeExecApprovalTrusted && !policy.NodeExecTrustedDisabled {
			return PermissionResult{
				Decision:  PermissionAllow,
				Reason:    "remote execution is trusted for node " + nodeID,
				Scope:     "policy",
				GrantedBy: PermissionGrantedByPolicy,
			}, true
		}
		if execApproval == NodeExecApprovalReview && !policy.NodeExecTrustedDisabled {
			// Tag the pending as "review" so the interceptor runs the reviewer
			// subagent first; resolveReviewedPermission falls back to manual
			// approval when no reviewer is wired. Tightened profiles skip this
			// too — review is an escalation path, and declining to run an
			// automatic reviewer where no automatic allow is permitted keeps
			// those profiles uniform (everything is a human decision).
			return PermissionResult{
				Decision: PermissionPending,
				Reason:   approvalReason(req),
				Scope:    "review",
			}, true
		}
		return PermissionResult{
			Decision: PermissionPending,
			Reason:   approvalReason(req),
			Scope:    "approval",
		}, true
	})
}

// resolveNodeExecApproval turns (callback, node id) into one of the three
// policies, defaulting to approve for every incomplete or unrecognised answer.
//
// Only an id the callback positively resolves can ever be trusted: an empty id
// is refused before the callback is consulted, so a malformed call cannot be
// matched against whatever an empty-key lookup might return.
func resolveNodeExecApproval(policy PermissionPolicy, nodeID string) string {
	if nodeID == "" || policy.NodeExecPolicy == nil {
		return NodeExecApprovalApprove
	}
	switch strings.ToLower(strings.TrimSpace(policy.NodeExecPolicy(nodeID))) {
	case NodeExecApprovalTrusted:
		return NodeExecApprovalTrusted
	case NodeExecApprovalReview:
		return NodeExecApprovalReview
	default:
		return NodeExecApprovalApprove
	}
}

// NewInteractiveApprovalRule marks high-risk remote tool actions as pending,
// review-gated, or auto-approved depending on configured mode.
func NewInteractiveApprovalRule() PermissionRule {
	return newInteractiveApprovalRule(DefaultPermissionPolicy().InteractiveApproval)
}

func newInteractiveApprovalRule(policy InteractiveApprovalPolicy) PermissionRule {
	policy = normalizeInteractiveApprovalPolicy(policy)
	if !policy.Enabled {
		return nil
	}
	allowedSources := make(map[string]struct{}, len(policy.Sources))
	for _, source := range policy.Sources {
		source = strings.ToLower(strings.TrimSpace(source))
		if source == "" {
			continue
		}
		allowedSources[source] = struct{}{}
	}
	allowedTools := make(map[string]struct{}, len(policy.Tools))
	for _, tool := range policy.Tools {
		tool = strings.ToLower(strings.TrimSpace(tool))
		if tool == "" {
			continue
		}
		allowedTools[tool] = struct{}{}
	}
	return PermissionRuleFunc(func(req PermissionRequest) (PermissionResult, bool) {
		if _, ok := allowedSources[strings.ToLower(strings.TrimSpace(req.Source))]; !ok {
			return PermissionResult{}, false
		}
		if _, ok := allowedTools[strings.ToLower(strings.TrimSpace(req.ToolName))]; !ok && !requiresPerCallApproval(req) {
			return PermissionResult{}, false
		}
		if !requiresInteractiveApproval(req) {
			return PermissionResult{}, false
		}
		if matchesTrustedInteractiveApproval(req, policy) {
			return PermissionResult{
				Decision:  PermissionAllow,
				Reason:    "request matched a trusted interactive approval bypass",
				Scope:     "policy",
				GrantedBy: PermissionGrantedByPolicy,
			}, true
		}
		if policy.Mode == InteractiveApprovalModeReview {
			return PermissionResult{
				Decision: PermissionPending,
				Reason:   approvalReason(req),
				Scope:    "review",
			}, true
		}
		if policy.Mode == InteractiveApprovalModeYOLO {
			return PermissionResult{
				Decision:  PermissionAllow,
				Reason:    "request auto-approved by yolo mode",
				Scope:     "policy",
				GrantedBy: PermissionGrantedByPolicy,
			}, true
		}
		return PermissionResult{
			Decision: PermissionPending,
			Reason:   approvalReason(req),
			Scope:    "approval",
		}, true
	})
}

func NewUnlistedShellCommandApprovalRule() PermissionRule {
	return newUnlistedShellCommandApprovalRule(SecurityProfileGuardedLocal, InteractiveApprovalModeManual)
}

func newUnlistedShellCommandApprovalRule(profile, approvalMode string) PermissionRule {
	profile = normalizeSecurityProfile(profile)
	approvalMode = normalizeInteractiveApprovalMode(approvalMode)
	scope := pendingScopeForApprovalMode(approvalMode)
	return PermissionRuleFunc(func(req PermissionRequest) (PermissionResult, bool) {
		toolName := strings.ToLower(strings.TrimSpace(req.ToolName))
		if toolName != "bash" && toolName != "background" {
			return PermissionResult{}, false
		}
		command := strings.TrimSpace(req.Command)
		if command == "" {
			return PermissionResult{}, false
		}
		names, err := tooling.DisallowedShellCommandsWithOptions(command, tooling.ShellCommandOptions{AllowedCommands: repairDiagnosticCommands(profile)})
		if err != nil || len(names) == 0 {
			return PermissionResult{}, false
		}
		reason := fmt.Sprintf("shell command uses command(s) outside the allowlist: %s", strings.Join(names, ", "))
		if approvalMode == InteractiveApprovalModeYOLO {
			return PermissionResult{Decision: PermissionAllow, Reason: "request auto-approved by yolo mode: " + reason, Scope: "policy", GrantedBy: PermissionGrantedByPolicy}, true
		}
		return PermissionResult{
			Decision: PermissionPending,
			Reason:   reason,
			Scope:    scope,
		}, true
	})
}

// pendingScopeForApprovalMode picks the PermissionResult scope a rule should
// emit when it needs approval. In review mode we tag the result as
// "review" so the NewPermissionInterceptorWithReview layer routes the
// request through the configured reviewer before falling back to manual
// approval. In manual mode (or any other mode) we keep the legacy
// "approval" scope so existing manual-only behavior is preserved.
func pendingScopeForApprovalMode(approvalMode string) string {
	if normalizeInteractiveApprovalMode(approvalMode) == InteractiveApprovalModeReview {
		return "review"
	}
	return "approval"
}

func NewSecurityProfileRule(profile string) PermissionRule {
	return NewSecurityProfileRuleWithApprovalMode(profile, InteractiveApprovalModeManual)
}

// NewSecurityProfileRuleWithApprovalMode builds the security-profile rule
// while honoring the configured interactive approval mode. When mode is
// "review", pending results are tagged with scope "review" so the
// NewPermissionInterceptorWithReview layer invokes the configured
// reviewer subagent before escalating to manual approval. Strict profile
// denials and dev/repair approvals retain their original scope semantics.
func NewSecurityProfileRuleWithApprovalMode(profile, approvalMode string) PermissionRule {
	profile = normalizeSecurityProfile(profile)
	approvalMode = normalizeInteractiveApprovalMode(approvalMode)
	scope := pendingScopeForApprovalMode(approvalMode)
	return PermissionRuleFunc(func(req PermissionRequest) (PermissionResult, bool) {
		toolName := strings.ToLower(strings.TrimSpace(req.ToolName))
		source := strings.ToLower(strings.TrimSpace(req.Source))
		if profile == SecurityProfileStrict && (toolName == "bash" || toolName == "background" || toolName == "desktop") {
			if source == string(message.SourceWeb) || source == string(message.SourceGateway) || source == string(message.SourceFeishu) || source == string(message.SourceWeixin) || source == string(message.SourceCron) || source == string(message.SourceHeartbeat) {
				return PermissionResult{
					Decision: PermissionDeny,
					Reason:   "strict security profile denies host execution tools for remote or automated sources",
					Scope:    "policy",
				}, true
			}
		}
		if toolName == "bash" || toolName == "background" {
			if risk := tooling.ClassifyShellCommandRisk(req.Command); risk.Level == tooling.ShellRiskHigh {
				if profile == SecurityProfileStrict {
					return PermissionResult{Decision: PermissionDeny, Reason: "strict security profile denies high-risk shell command: " + risk.Reason, Scope: "policy"}, true
				}
				if profile == SecurityProfileDevRepair {
					return PermissionResult{Decision: PermissionPending, Reason: "dev/repair profile requires approval for high-risk repair shell command: " + risk.Reason, Scope: scope}, true
				}
				if approvalMode == InteractiveApprovalModeYOLO {
					return PermissionResult{Decision: PermissionAllow, Reason: "high-risk shell command auto-approved by yolo mode: " + risk.Reason, Scope: "policy", GrantedBy: PermissionGrantedByPolicy}, true
				}
				return PermissionResult{Decision: PermissionPending, Reason: "high-risk shell command requires approval: " + risk.Reason, Scope: scope}, true
			}
		}
		return PermissionResult{}, false
	})
}

func permissionRulesForPolicy(policy PermissionPolicy) []PermissionRule {
	policy = normalizePermissionPolicy(policy)
	rules := make([]PermissionRule, 0, 5)
	// node_exec goes FIRST and unconditionally: it is governed by the per-node
	// exec policy alone, so no global switch (enabled / mode / sources) may
	// decide, short-circuit, or skip it. See newNodeExecApprovalRule.
	rules = append(rules, newNodeExecApprovalRule(policy))
	if policy.BlockAutomationMutations {
		rules = append(rules, newAutomationMutationRule(true))
	}
	rules = append(rules, NewSecurityProfileRuleWithApprovalMode(policy.SecurityProfile, policy.InteractiveApproval.Mode))
	if policy.InteractiveApproval.Enabled {
		rules = append(rules, newUnlistedShellCommandApprovalRule(policy.SecurityProfile, policy.InteractiveApproval.Mode))
	}
	if rule := newInteractiveApprovalRule(policy.InteractiveApproval); rule != nil {
		rules = append(rules, rule)
	}
	return rules
}

func normalizePermissionPolicy(policy PermissionPolicy) PermissionPolicy {
	policy.InteractiveApproval = normalizeInteractiveApprovalPolicy(policy.InteractiveApproval)
	policy.SecurityProfile = normalizeSecurityProfile(policy.SecurityProfile)
	return policy
}

func normalizeSecurityProfile(profile string) string {
	switch strings.ToLower(strings.TrimSpace(profile)) {
	case "", SecurityProfileGuardedLocal:
		return SecurityProfileGuardedLocal
	case SecurityProfileTrustedLocal, SecurityProfileSandboxed, SecurityProfileStrict, SecurityProfileHostPrivileged, SecurityProfileDevRepair:
		return strings.ToLower(strings.TrimSpace(profile))
	case "dev-repair", "dev_repair", "repair":
		return SecurityProfileDevRepair
	default:
		return SecurityProfileGuardedLocal
	}
}

func repairDiagnosticCommands(profile string) []string {
	if normalizeSecurityProfile(profile) != SecurityProfileDevRepair {
		return nil
	}
	return []string{"which", "command", "pgrep", "lsof", "ps", "stat"}
}

func normalizeInteractiveApprovalPolicy(policy InteractiveApprovalPolicy) InteractiveApprovalPolicy {
	policy.Mode = normalizeInteractiveApprovalMode(policy.Mode)
	if policy.PendingTTLSeconds <= 0 {
		policy.PendingTTLSeconds = 300
	}
	policy.Sources = normalizeStringList(policy.Sources)
	policy.Tools = normalizeStringList(policy.Tools)
	policy.TrustedPathPrefixes = normalizePathPrefixes(policy.TrustedPathPrefixes)
	policy.TrustedCommandPrefixes = normalizeCommandPrefixes(policy.TrustedCommandPrefixes)
	return policy
}

func normalizeInteractiveApprovalMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", InteractiveApprovalModeManual:
		return InteractiveApprovalModeManual
	case InteractiveApprovalModeReview:
		return InteractiveApprovalModeReview
	case InteractiveApprovalModeYOLO:
		return InteractiveApprovalModeYOLO
	default:
		return InteractiveApprovalModeManual
	}
}

func permissionDecisionKey(req PermissionRequest) string {
	parts := []string{
		strings.TrimSpace(req.SessionID),
		strings.TrimSpace(req.ToolName),
		strings.TrimSpace(req.Action),
	}
	// A whole-turn ACP request has no live waiter after its turn ends. Keep
	// exact approvals bound to that turn; explicit session grants use a
	// separate session-tool key.
	if strings.HasPrefix(strings.TrimSpace(req.ToolName), "acp:") {
		parts = append(parts, strings.TrimSpace(req.TurnID))
	}
	for _, path := range req.Paths {
		parts = append(parts, strings.TrimSpace(path))
	}
	parts = append(parts, strings.TrimSpace(req.Command))
	if strings.ToLower(strings.TrimSpace(req.ToolName)) == "node_exec" {
		// Bind even a single-use grant to the node: without the id an `once`
		// approval collected for node A would admit one identical command on
		// node B, which is a cross-node bypass however short-lived.
		if nodeID := strings.TrimSpace(asString(req.Input["id"])); nodeID != "" {
			parts = append(parts, nodeID)
		}
	}
	return strings.Join(parts, "|")
}

func permissionDecisionKeys(policy PermissionPolicy, req PermissionRequest) []string {
	keys := []string{permissionDecisionKey(req)}
	if task := permissionTaskKey(req); task != "" && task != keys[0] {
		keys = append(keys, task)
	}
	if broad := permissionSessionToolKey(req); broad != "" && broad != keys[0] {
		keys = append(keys, broad)
	}
	if pattern := permissionPatternKeyForPolicy(policy, req); pattern != "" && pattern != keys[0] {
		keys = append(keys, pattern)
	}
	return keys
}

func permissionOverrideKey(policy PermissionPolicy, req PermissionRequest, scope PermissionGrantScope) string {
	parsed, err := parsePermissionGrantScope(scope)
	if err == nil && parsed.kind == PermissionGrantPattern {
		if pattern := permissionPatternKeyForPolicy(policy, req); pattern != "" {
			return pattern
		}
	}
	if err == nil && parsed.kind == PermissionGrantTask {
		if task := permissionTaskKey(req); task != "" {
			return task
		}
	}
	if scope == PermissionGrantSession {
		if broad := permissionSessionToolKey(req); broad != "" {
			return broad
		}
	}
	return permissionDecisionKey(req)
}

func permissionTaskKey(req PermissionRequest) string {
	turnID := strings.TrimSpace(req.TurnID)
	if turnID == "" {
		return ""
	}
	return strings.TrimSpace(req.SessionID) + "|task:" + turnID + "|" + permissionDecisionKey(req)
}

func permissionSessionToolKey(req PermissionRequest) string {
	sessionID := strings.TrimSpace(req.SessionID)
	toolName := strings.TrimSpace(req.ToolName)
	if sessionID == "" || toolName == "" {
		return ""
	}
	switch toolName {
	case "browser":
		action := strings.TrimSpace(req.Action)
		if action == "" {
			action = "*"
		}
		return strings.Join([]string{sessionID, toolName, action}, "|")
	case "desktop":
		action := strings.TrimSpace(req.Action)
		if action == "" {
			action = "*"
		}
		return strings.Join([]string{sessionID, toolName, action}, "|")
	default:
		return ""
	}
}

// patternGrantApplies reports whether a pattern-scoped (remembered) allow may
// be recorded for, and later matched against, this request.
//
// For the file tools it is simply "is there a stable pattern key". The shell
// tools (bash / background / node_exec) add the conditions this card imposes on
// remembering a command: the command must parse into static operations, and for
// node_exec the per-node policy must still permit remembering. The same predicate
// gates recording (AllowPattern / the three downgrade points) and matching
// (Evaluate), so a grant can never be used in a regime it would not have been
// issued in.
func patternGrantApplies(policy PermissionPolicy, req PermissionRequest) bool {
	if isShellPatternTool(req.ToolName) {
		return shellPatternApplies(policy, req)
	}
	return permissionPatternKeyForPolicy(policy, req) != ""
}

// shellPatternApplies is patternGrantApplies for the shell tools.
func shellPatternApplies(policy PermissionPolicy, req PermissionRequest) bool {
	resolution := resolveShellCommandPattern(policy, req)
	if resolution.Note != "" {
		// Either the command itself cannot be resolved statically ($(...), a glob,
		// an unknown variable) or it cannot be scoped (no node id). Both mean: do
		// not remember it.
		return false
	}
	// The escape dimension (path relationship, not command name). A command that
	// leaves the base directory - or one whose base directory is unknown, so it
	// cannot be shown to stay inside - is never remembered. It re-enters approval
	// every time instead, which is the same treatment a high-risk command gets.
	//
	// This is deliberately separate from ClassifyShellCommandRisk, which stays
	// untouched: "rm -rf build" and "rm -rf /" are not distinguished by the command
	// name, only by where they point.
	if resolution.Pattern.EscapesBase {
		return false
	}
	// The high-risk floor, unchanged from P5: placed here for node_exec only,
	// which is where it applied before this card. A bash command the classifier
	// refuses to vouch for keeps the review-mode cache behaviour it already had;
	// widening the floor to bash would quietly change the review path this card
	// does not own.
	if strings.ToLower(strings.TrimSpace(req.ToolName)) != "node_exec" {
		return true
	}
	// A command the classifier refuses to vouch for is never remembered and never
	// matched, so approving `git push origin main` cannot admit
	// `git push <(curl ...)` later.
	if tooling.ClassifyShellCommandRisk(req.Command).Level == tooling.ShellRiskHigh {
		return false
	}
	// Only a node that reaches approval can have its approval remembered: `approve`
	// asks a human every call, `review` asks the reviewer subagent. Both now
	// remember the prefix after ONE successful decision, which is the semantic
	// change this card makes deliberately (a review node used to re-run the
	// reviewer on every identical call). `trusted` never reaches approval at all
	// — it is allowed before this point — so it has nothing to remember, and a
	// stale grant on a node switched to `trusted` stays unusable because
	// Evaluate consults this same predicate.
	if approval := resolveNodeExecApproval(policy, strings.TrimSpace(asString(req.Input["id"]))); approval != NodeExecApprovalApprove && approval != NodeExecApprovalReview {
		return false
	}
	// A tightened profile collapses the whole node policy into manual approval;
	// remembering a prefix would hand back the automation it just removed.
	if policy.NodeExecTrustedDisabled {
		return false
	}
	// With interactive approval switched off the node_exec gate still stands.
	// A remembered prefix must not make that gate look like it is working.
	if !policy.InteractiveApproval.Enabled {
		return false
	}
	return true
}

// widenPerCallGrant maps the scope a client asked for on a per-call tool onto
// the widest scope actually allowed by the request: `once`, or `pattern`
// (node + command prefix) when patternGrantApplies permits remembering.
// task / session / count / timebox are always collapsed to `once`; they are the
// wider grants whose removal is the point of the per-call predicate, and a
// `session` grant on a per-call tool is expressed as "remember the narrowest
// thing this tool can remember", not as a session-wide unlock.
func widenPerCallGrant(parsed parsedPermissionGrant, policy PermissionPolicy, req PermissionRequest) parsedPermissionGrant {
	if !patternGrantApplies(policy, req) {
		return parsedPermissionGrant{kind: PermissionGrantOnce}
	}
	if parsed.kind == PermissionGrantSession || parsed.kind == PermissionGrantPattern {
		return parsedPermissionGrant{kind: PermissionGrantPattern}
	}
	return parsedPermissionGrant{kind: PermissionGrantOnce}
}

// permissionPatternKey is the pattern key of a request under a policy that knows
// no workspace directory. Callers inside the manager use
// permissionPatternKeyForPolicy so that relative paths can be resolved; this
// wrapper exists for the tests and for tools whose key does not depend on it.
func permissionPatternKey(req PermissionRequest) string {
	return permissionPatternKeyForPolicy(PermissionPolicy{}, req)
}

// permissionPatternKeyForPolicy is the exact-match pattern key of a request.
//
// For the shell tools the key is built from the parsed operations (directory +
// instruction), not from the first two tokens, so `rm -rf /tmp/scratch` and
// `rm -rf /` are different keys. An unresolvable command yields no key at all.
func permissionPatternKeyForPolicy(policy PermissionPolicy, req PermissionRequest) string {
	sessionID := strings.TrimSpace(req.SessionID)
	toolName := strings.TrimSpace(req.ToolName)
	if sessionID == "" || toolName == "" {
		return ""
	}
	if isShellPatternTool(toolName) {
		resolution := resolveShellCommandPattern(policy, req)
		if resolution.Note != "" {
			return ""
		}
		return resolution.Pattern.Key
	}
	switch toolName {
	case "write_file", "edit_file", "attach_file", "skill", "install_package", "remove_package":
		pattern := pathApprovalPattern(req.Paths)
		if pattern == "" {
			return ""
		}
		return strings.Join([]string{sessionID, toolName, "pattern", strings.TrimSpace(req.Action), pattern}, "|")
	default:
		return ""
	}
}

func pathApprovalPattern(paths []string) string {
	for _, path := range paths {
		path = normalizePermissionPath(path)
		if path == "" {
			continue
		}
		dir := filepath.Dir(path)
		if dir == "." || dir == "" {
			return path
		}
		return dir
	}
	return ""
}

func storedPermissionGrantScope(state PermissionOverrideState) PermissionGrantScope {
	scope := PermissionGrantScope(strings.TrimSpace(state.Result.Scope))
	if parsed, err := parsePermissionGrantScope(scope); err == nil {
		switch parsed.kind {
		case PermissionGrantOnce, PermissionGrantTask, PermissionGrantSession, PermissionGrantPattern, "count", "timebox":
			return scope
		}
	}
	if state.Remaining == 1 {
		return PermissionGrantOnce
	}
	return PermissionGrantSession
}

func parsePermissionGrantScope(scope PermissionGrantScope) (parsedPermissionGrant, error) {
	raw := strings.ToLower(strings.TrimSpace(string(scope)))
	switch raw {
	case "", string(PermissionGrantOnce):
		return parsedPermissionGrant{kind: PermissionGrantOnce}, nil
	case string(PermissionGrantTask):
		return parsedPermissionGrant{kind: PermissionGrantTask}, nil
	case string(PermissionGrantSession):
		return parsedPermissionGrant{kind: PermissionGrantSession}, nil
	case string(PermissionGrantPattern):
		return parsedPermissionGrant{kind: PermissionGrantPattern}, nil
	}
	if strings.HasPrefix(raw, "count:") {
		countText := strings.TrimSpace(strings.TrimPrefix(raw, "count:"))
		count, err := parsePositiveInt(countText)
		if err != nil {
			return parsedPermissionGrant{}, fmt.Errorf("unsupported permission grant scope %q", scope)
		}
		return parsedPermissionGrant{kind: "count", count: count}, nil
	}
	if strings.HasPrefix(raw, "timebox:") {
		durationText := strings.TrimSpace(strings.TrimPrefix(raw, "timebox:"))
		duration, err := time.ParseDuration(durationText)
		if err != nil || duration <= 0 {
			return parsedPermissionGrant{}, fmt.Errorf("unsupported permission grant scope %q", scope)
		}
		return parsedPermissionGrant{kind: "timebox", duration: duration}, nil
	}
	return parsedPermissionGrant{}, fmt.Errorf("unsupported permission grant scope %q", scope)
}

func parsePositiveInt(text string) (int, error) {
	if text == "" {
		return 0, fmt.Errorf("missing count")
	}
	value := 0
	for _, ch := range text {
		if ch < '0' || ch > '9' {
			return 0, fmt.Errorf("invalid count")
		}
		value = value*10 + int(ch-'0')
	}
	if value <= 0 {
		return 0, fmt.Errorf("invalid count")
	}
	return value, nil
}

func pendingPermissionID(key string) string {
	sum := sha1.Sum([]byte(key))
	return hex.EncodeToString(sum[:8])
}

func inferPermissionAction(toolName string, input map[string]interface{}) string {
	if action := strings.ToLower(strings.TrimSpace(asString(input["action"]))); action != "" {
		return action
	}
	switch toolName {
	case "tool_exchange":
		if len(asStringSlice(input["enable_bundles"])) > 0 || len(asStringSlice(input["disable_bundles"])) > 0 {
			return "mutate"
		}
		return "inspect"
	case "install_package":
		return "install"
	case "remove_package":
		return "remove"
	case "write_file":
		return "write"
	case "edit_file":
		return "edit"
	case "attach_file":
		return "attach"
	case "read_file":
		return "read"
	case "bash":
		return "exec"
	case "node_exec":
		return "exec"
	case "manage_session":
		return strings.ToLower(strings.TrimSpace(asString(input["action"])))
	default:
		return ""
	}
}

func inferPermissionMutation(toolName string, input map[string]interface{}) bool {
	switch toolName {
	case "bash", "background", "write_file", "edit_file", "attach_file", "tool_exchange", "skill", "memory", "task", "subagent",
		"node_exec",
		"install_package", "remove_package",
		"send_message", "broadcast", "shutdown_request", "plan_approval", "todo_write":
		if toolName == "tool_exchange" {
			return len(asStringSlice(input["enable_bundles"])) > 0 || len(asStringSlice(input["disable_bundles"])) > 0
		}
		return true
	case "manage_session":
		switch strings.ToLower(strings.TrimSpace(asString(input["action"]))) {
		case "clear_messages", "approve_permission", "deny_permission", "auth_login", "auth_logout":
			return true
		}
	case "browser":
		// The tool surface is run/handoff/resume/status/list_pages/close. Driving
		// the browser (run) and handing a session over both mutate the user's
		// browser state; status/list_pages are read-only; close drops a page.
		switch strings.ToLower(strings.TrimSpace(asString(input["action"]))) {
		case "run", "handoff", "resume", "close":
			return true
		}
	case "desktop":
		switch strings.ToLower(strings.TrimSpace(asString(input["action"]))) {
		case "screenshot", "click", "drag", "click_element", "click_text", "type_text", "key",
			"scroll", "activate_window", "clipboard_set":
			// click_text/activate_window/scroll were missing here before: they
			// touch the user's session exactly as much as a plain click, so they
			// belong behind the same approval gate.
			return true
		}
	case "cron":
		switch strings.ToLower(strings.TrimSpace(asString(input["action"]))) {
		case "create", "update", "toggle", "delete":
			return true
		}
	case "heartbeat":
		switch strings.ToLower(strings.TrimSpace(asString(input["action"]))) {
		case "set", "toggle":
			return true
		}
	}
	return false
}

func extractPermissionPaths(input map[string]interface{}) []string {
	keys := []string{
		"path",
		"root",
		"file",
		"source",
		"output_path",
		"download_path",
		"screenshot_path",
	}
	paths := make([]string, 0, len(keys))
	seen := make(map[string]struct{})
	for _, key := range keys {
		value := strings.TrimSpace(asString(input[key]))
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		paths = append(paths, value)
	}
	for _, key := range []string{"paths"} {
		for _, value := range asStringSlice(input[key]) {
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			if _, ok := seen[value]; ok {
				continue
			}
			seen[value] = struct{}{}
			paths = append(paths, value)
		}
	}
	return paths
}

func approvalReason(req PermissionRequest) string {
	switch req.ToolName {
	case "bash", "background":
		return "shell execution requires approval in remote sessions"
	case "node_exec":
		return "running a shell command on a remote node requires approval on every call"
	case "attach_file":
		return "sending local files requires approval in remote sessions"
	case "write_file", "edit_file":
		return "workspace file mutations require approval in remote sessions"
	case "browser":
		return "interactive browser actions require approval in remote sessions"
	case "desktop":
		return "local desktop control requires approval in remote sessions"
	case "tool_exchange":
		return "tool bundle mutations require approval in remote sessions"
	case "cron", "heartbeat":
		return "automation configuration changes require approval in remote sessions"
	case "skill":
		return "skill installation requires approval in remote sessions"
	case "install_package", "remove_package":
		return "package changes require approval in remote sessions"
	default:
		return "approval required before running this tool"
	}
}

func PermissionIntentSummary(pending PendingPermission) string {
	req := pending.Request
	switch req.ToolName {
	case "bash", "background":
		if command := strings.TrimSpace(req.Command); command != "" {
			return "Agent wants to run shell command: " + command
		}
		return "Agent wants to run a shell command"
	case "node_exec":
		node := strings.TrimSpace(asString(req.Input["id"]))
		command := strings.TrimSpace(req.Command)
		switch {
		case node != "" && command != "":
			return "Agent wants to run a command on remote node " + node + ": " + command
		case node != "":
			return "Agent wants to run a command on remote node " + node
		case command != "":
			return "Agent wants to run a remote command: " + command
		default:
			return "Agent wants to run a command on a remote node"
		}
	case "write_file":
		if len(req.Paths) > 0 {
			return "Agent wants to write file: " + strings.TrimSpace(req.Paths[0])
		}
		return "Agent wants to write a workspace file"
	case "edit_file":
		if len(req.Paths) > 0 {
			return "Agent wants to edit file: " + strings.TrimSpace(req.Paths[0])
		}
		return "Agent wants to edit a workspace file"
	case "attach_file":
		if len(req.Paths) > 0 {
			return "Agent wants to attach local file: " + strings.TrimSpace(req.Paths[0])
		}
		return "Agent wants to attach a local file"
	case "browser":
		action := strings.TrimSpace(req.Action)
		if action == "" {
			action = "control browser"
		}
		return "Agent wants to " + action + " in the browser"
	case "desktop":
		action := strings.TrimSpace(req.Action)
		if action == "" {
			action = "control desktop"
		}
		return "Agent wants to " + action + " on the desktop"
	case "skill", "install_package", "remove_package":
		return "Agent wants to change installed capabilities with " + req.ToolName
	case "tool_exchange":
		return "Agent wants to change active tool bundles"
	case "cron", "heartbeat":
		return "Agent wants to change automation settings"
	default:
		if action := strings.TrimSpace(req.Action); action != "" {
			return "Agent wants to run " + req.ToolName + " " + action
		}
		if req.ToolName != "" {
			return "Agent wants to run " + req.ToolName
		}
		return "Agent wants to run a protected action"
	}
}

func PermissionRiskSummary(req PermissionRequest) string {
	switch req.ToolName {
	case "desktop":
		return "high risk: desktop control can interact with local apps and clipboard"
	case "browser":
		return "medium risk: browser control may navigate, click, type, or access web accounts"
	case "bash", "background":
		if strings.Contains(strings.ToLower(req.Command), "rm -rf") {
			return "high risk: recursive deletion command"
		}
		if risk := tooling.ClassifyShellCommandRisk(req.Command); risk.Level == tooling.ShellRiskHigh {
			return "high risk: " + risk.Reason
		}
		return "medium risk: shell execution can read, write, or run local programs"
	case "node_exec":
		// Remote execution on someone else's machine: it is never a workspace
		// read, and it bypasses every workspace sandbox this session has.
		return "high risk: shell execution on a remote node, outside this workspace"
	case "write_file", "edit_file":
		return "medium risk: workspace file mutation"
	case "attach_file":
		return "high risk: local file content may leave the machine"
	case "skill", "install_package", "remove_package", "tool_exchange":
		return "high risk: capability set changes can affect future tool behavior"
	case "cron", "heartbeat":
		return "medium risk: automation settings can run future work"
	default:
		if req.Mutation {
			return "medium risk: protected mutation"
		}
		return "low risk: protected read or inspection"
	}
}

func PermissionExpirySummary(pending PendingPermission, now time.Time) string {
	if pending.ExpiresAt.IsZero() {
		return ""
	}
	remaining := pending.ExpiresAt.Sub(now)
	if remaining <= 0 {
		return "expired"
	}
	if remaining >= time.Hour {
		return fmt.Sprintf("expires in %dh", int(remaining/time.Hour))
	}
	if remaining >= time.Minute {
		return fmt.Sprintf("expires in %dm", int(remaining/time.Minute))
	}
	return fmt.Sprintf("expires in %ds", int(remaining/time.Second))
}

// requiresPerCallApproval marks tools whose approval must be re-earned on every
// single call. Recording a task/session/pattern/count/timebox grant for these
// would let one approval silently cover later invocations with the same
// fingerprint, which is exactly the bypass this predicate exists to prevent.
func requiresPerCallApproval(req PermissionRequest) bool {
	switch strings.ToLower(strings.TrimSpace(req.ToolName)) {
	case "node_exec":
		return true
	default:
		return false
	}
}

func requiresInteractiveApproval(req PermissionRequest) bool {
	switch req.ToolName {
	case "bash", "background", "write_file", "edit_file", "attach_file", "skill", "install_package", "remove_package":
		return true
	case "node_exec":
		// Always gated, and always per call: see requiresPerCallApproval.
		return true
	case "tool_exchange", "cron", "heartbeat":
		return req.Mutation
	case "browser":
		return req.Mutation
	case "desktop":
		return req.Mutation
	default:
		return false
	}
}

func matchesTrustedInteractiveApproval(req PermissionRequest, policy InteractiveApprovalPolicy) bool {
	switch req.ToolName {
	case "write_file", "edit_file", "attach_file", "skill", "install_package", "remove_package":
		return len(req.Paths) > 0 && allPathsTrusted(req.Paths, policy.TrustedPathPrefixes)
	case "bash", "background":
		if !commandMatchesTrustedPrefix(req.Command, policy.TrustedCommandPrefixes) {
			return false
		}
		return len(req.Paths) == 0 || allPathsTrusted(req.Paths, policy.TrustedPathPrefixes)
	default:
		return false
	}
}

func allPathsTrusted(paths []string, prefixes []string) bool {
	if len(paths) == 0 || len(prefixes) == 0 {
		return false
	}
	for _, path := range paths {
		if !pathMatchesTrustedPrefix(path, prefixes) {
			return false
		}
	}
	return true
}

func pathMatchesTrustedPrefix(path string, prefixes []string) bool {
	path = normalizePermissionPath(path)
	if path == "" {
		return false
	}
	for _, prefix := range prefixes {
		if permissionPathHasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func permissionPathHasPrefix(path, prefix string) bool {
	if path == prefix {
		return true
	}
	if prefix == "." {
		return !strings.HasPrefix(path, "/")
	}
	if prefix == "/" {
		return strings.HasPrefix(path, "/")
	}
	if strings.HasSuffix(prefix, "/") {
		return strings.HasPrefix(path, prefix)
	}
	return strings.HasPrefix(path, prefix+"/")
}

func commandMatchesTrustedPrefix(command string, prefixes []string) bool {
	command = strings.TrimSpace(command)
	if command == "" || len(prefixes) == 0 {
		return false
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(command, prefix) {
			return true
		}
	}
	return false
}

func normalizeStringList(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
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

func normalizePathPrefixes(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = normalizePermissionPath(value)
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

func normalizeCommandPrefixes(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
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

func normalizePermissionPath(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(value))
}

func clonePendingPermission(input PendingPermission) PendingPermission {
	return PendingPermission{
		ID:        input.ID,
		Status:    input.Status,
		Request:   clonePermissionRequest(input.Request),
		Reason:    input.Reason,
		CreatedAt: input.CreatedAt,
		ExpiresAt: input.ExpiresAt,
	}
}

func clonePermissionRequest(input PermissionRequest) PermissionRequest {
	return PermissionRequest{
		SessionID: input.SessionID,
		TurnID:    input.TurnID,
		Source:    input.Source,
		Sender:    input.Sender,
		ToolName:  input.ToolName,
		Action:    input.Action,
		Paths:     append([]string{}, input.Paths...),
		Command:   input.Command,
		Mutation:  input.Mutation,
		Input:     cloneStringAnyMap(input.Input),
	}
}

func sameSession(requestSessionID, sessionID string) bool {
	return strings.TrimSpace(requestSessionID) == strings.TrimSpace(sessionID)
}

func asString(value interface{}) string {
	switch typed := value.(type) {
	case string:
		return typed
	default:
		return ""
	}
}

func asStringSlice(value interface{}) []string {
	switch typed := value.(type) {
	case []string:
		return append([]string{}, typed...)
	case []interface{}:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}
