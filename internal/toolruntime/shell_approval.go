package toolruntime

import (
	"sort"
	"strings"

	"github.com/tim5wang/godex/internal/platform/tooling"
)

// This file is where a shell command becomes something that can be REMEMBERED
// as an approval. The rule it implements replaces "the first two tokens of the
// command" with "the operation, and the directory it acts on".
//
// The reason is the gap the old rule left open: `rm -rf /tmp/scratch` and
// `rm -rf /` share their first two tokens, so approving the cleanup of one
// scratch directory approved `rm -rf /` on the same node. Parsing the command
// separates them, because the directory actually operated on becomes part of the
// grant.
//
// Three properties are load-bearing and must not be relaxed:
//
//   - An unresolvable command is never remembered. `$(...)`, backticks, globs and
//     anything whose value is not statically known record nothing at all, so the
//     next call goes back through approval (fail closed).
//   - A grant only covers descendants. Approving /a/b permits /a/b and /a/b/**,
//     never /a and never /a/bc.
//   - Every segment must be covered. A command of N operations is admitted by
//     remembered grants only when all N are; one miss re-opens approval for the
//     whole line.

// shellOperation is one (operation, directories) pair — the unit an approval is
// remembered as: "this node may run `rm -rf` inside /tmp/scratch".
type shellOperation struct {
	// Op is the operation instruction: the command name plus its flag-like
	// arguments, e.g. "rm -rf".
	Op string
	// Dirs are the resolved paths it acts on, or its working directory when it
	// touches no path.
	Dirs []string
}

// shellCommandPattern is one command's fingerprint: the ordered operations it
// runs, plus the family (session / tool / action / node) the grant belongs to.
type shellCommandPattern struct {
	// Key is the deterministic, ordered serialization of the whole command.
	Key string
	// Node is the node id for node_exec, empty for the local tools.
	Node string
	// SessionID / ToolName / Action identify which grant family the key is in.
	SessionID string
	ToolName  string
	Action    string
	// Ops is the parsed operation list, in command order.
	Ops []shellOperation
	// EscapesBase reports whether any operation touches a path outside the base
	// directory it was parsed against.
	//
	// This is a path relationship, not a command-name rule: an escaping command is
	// never remembered and therefore re-enters approval every time. `rm -rf build`
	// inside the workspace does not escape; `rm -rf /`, `rm -rf ../../` and
	// `rm -rf $HOME` do.
	EscapesBase bool
	// EscapeReason explains EscapesBase to a user.
	EscapeReason string
}

// shellPatternResolution is the outcome of turning a command into a pattern.
type shellPatternResolution struct {
	Pattern shellCommandPattern
	// Note explains why the command leaves no remembered grant; empty when it can
	// be remembered.
	Note string
	// Fatal marks a refusal caused by the command's own values ($(...), globs, an
	// unknown variable). Such a command must record NOTHING — not even a
	// single-use grant — so the next identical call asks again.
	//
	// Fatal == false with a non-empty Note means the command is perfectly
	// resolvable but cannot be scoped (node_exec without a node id); that keeps
	// the older single-use fallback.
	Fatal bool
}

// isShellPatternTool reports whether a tool's command can be fingerprinted as a
// list of shell operations.
func isShellPatternTool(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "bash", "background", "node_exec":
		return true
	default:
		return false
	}
}

// resolveShellCommandPattern parses the request's command into a pattern.
func resolveShellCommandPattern(policy PermissionPolicy, req PermissionRequest) shellPatternResolution {
	toolName := strings.ToLower(strings.TrimSpace(req.ToolName))
	if !isShellPatternTool(toolName) {
		return shellPatternResolution{Note: "tool " + toolName + " has no shell pattern", Fatal: true}
	}
	command := strings.TrimSpace(req.Command)
	if command == "" {
		return shellPatternResolution{Note: "no command to fingerprint", Fatal: true}
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		return shellPatternResolution{Note: "no session to bind the grant to"}
	}

	node := ""
	if toolName == "node_exec" {
		node = strings.TrimSpace(asString(req.Input["id"]))
		if node == "" {
			// Without the node id the key would admit the same command on every
			// node in the session, which is a cross-node bypass.
			return shellPatternResolution{Note: "node_exec without a node id cannot be remembered"}
		}
	}

	operations, err := tooling.ParseShellOperations(command, shellApprovalBaseDir(policy, req))
	if err != nil {
		return shellPatternResolution{Note: "shell command cannot be split: " + err.Error(), Fatal: true}
	}
	if len(operations) == 0 {
		return shellPatternResolution{Note: "shell command has no operation to fingerprint", Fatal: true}
	}

	parsed := make([]shellOperation, 0, len(operations))
	escapesBase := false
	escapeReason := ""
	for _, operation := range operations {
		if !operation.Resolvable {
			reason := strings.TrimSpace(operation.Reason)
			if reason == "" {
				reason = "shell operation cannot be resolved statically"
			}
			return shellPatternResolution{Note: reason, Fatal: true}
		}
		dirs, reason := shellOperationDirs(operation)
		if reason != "" {
			return shellPatternResolution{Note: reason, Fatal: true}
		}
		if operation.EscapesBase && !escapesBase {
			escapesBase = true
			escapeReason = operation.EscapeReason
		}
		parsed = append(parsed, shellOperation{Op: operation.Op, Dirs: dirs})
	}

	pattern := shellCommandPattern{
		Node:         node,
		SessionID:    sessionID,
		ToolName:     toolName,
		Action:       strings.TrimSpace(req.Action),
		Ops:          parsed,
		EscapesBase:  escapesBase,
		EscapeReason: escapeReason,
	}
	pattern.Key = shellCommandPatternKey(pattern)
	return shellPatternResolution{Pattern: pattern}
}

// shellOperationDirs resolves the directories an operation is scoped to.
//
// A relative directory can only be normalized when the working directory is
// known; with an unknown base there is nothing to pin the grant to, so it is
// refused rather than stored loosely.
func shellOperationDirs(operation tooling.ShellOperation) ([]string, string) {
	if len(operation.Targets) == 0 {
		// No path at all: the operation is scoped by where it runs. An unknown
		// working directory is represented as "" and only matches an equally
		// unknown one, so it can never widen a grant that named a directory.
		if operation.Dir == "" {
			return []string{""}, ""
		}
		return []string{operation.Dir}, ""
	}
	dirs := make([]string, 0, len(operation.Targets))
	for _, target := range operation.Targets {
		if target == "" {
			return nil, "shell operation has an empty path"
		}
		if !isAbsoluteShellPath(target) && operation.Dir == "" {
			return nil, "path " + target + " is relative and the working directory is unknown"
		}
		dirs = append(dirs, target)
	}
	return dirs, ""
}

// shellOperationGrantKey is the decision-map key of ONE remembered
// (operation, directory) authorization. Every operation of a parsed command gets
// its own entry, so a later command can be admitted by a combination of grants
// collected at different times — but only if all of its segments are covered.
func shellOperationGrantKey(pattern shellCommandPattern, op shellOperation) string {
	encoded := make([]string, 0, len(op.Dirs))
	for _, dir := range op.Dirs {
		encoded = append(encoded, escapeShellKeyPart(dir))
	}
	return shellGrantFamilyPrefix(pattern) +
		escapeShellKeyPart(op.Op) + "@" + strings.Join(encoded, "@")
}

// shellCommandPatternKey serializes the WHOLE command into one key. It is kept
// for the exact-match fast path and for observability: a single-operation command
// produces the same key as its one grant entry, a multi-operation command does
// not and therefore goes through the structural scan.
func shellCommandPatternKey(pattern shellCommandPattern) string {
	var out strings.Builder
	out.WriteString(shellGrantFamilyPrefix(pattern))
	for i, op := range pattern.Ops {
		if i > 0 {
			out.WriteString("&&")
		}
		encoded := make([]string, 0, len(op.Dirs))
		for _, dir := range op.Dirs {
			encoded = append(encoded, escapeShellKeyPart(dir))
		}
		out.WriteString(escapeShellKeyPart(op.Op))
		out.WriteString("@")
		out.WriteString(strings.Join(encoded, "@"))
	}
	return out.String()
}

// shellGrantFamilyPrefix is the part of a key that names the grant family
// (session, tool, "pattern", action, and the node for node_exec).
//
// The subtree scan uses it to walk only this family's grants, never the path
// grants of write_file and friends and never another node's grants.
func shellGrantFamilyPrefix(pattern shellCommandPattern) string {
	parts := []string{
		escapeShellKeyPart(pattern.SessionID),
		escapeShellKeyPart(pattern.ToolName),
		"pattern",
		escapeShellKeyPart(pattern.Action),
	}
	if pattern.Node != "" {
		parts = append(parts, escapeShellKeyPart(pattern.Node))
	}
	return strings.Join(parts, "|") + "|"
}

// escapeShellKeyPart keeps the key injective: a value containing a separator
// (`|` between fields, `@` between an operation and its directories, `&&` between
// operations) is escaped instead of shifting the fields around it. Without this a
// quoted argument such as `echo "a && b"` could serialize to the same string as a
// two-operation command and be admitted by the wrong grant.
func escapeShellKeyPart(value string) string {
	if !strings.ContainsAny(value, "|@&\\") {
		return value
	}
	var out strings.Builder
	out.Grow(len(value) + 4)
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '\\', '|', '@', '&':
			out.WriteByte('\\')
			out.WriteByte(value[i])
		default:
			out.WriteByte(value[i])
		}
	}
	return out.String()
}

// shellApprovalBaseDir is the directory a command is understood to start in, and
// the containment baseline the escape check is measured against.
//
// bash and background run in the workspace directory (`cmd.Dir` in the executor),
// which the policy carries. node_exec prefers the directory the call named and
// otherwise asks the registry for that node's default one; when neither answers,
// the baseline is unknown and the escape check fails closed.
func shellApprovalBaseDir(policy PermissionPolicy, req PermissionRequest) string {
	if strings.ToLower(strings.TrimSpace(req.ToolName)) != "node_exec" {
		return strings.TrimSpace(policy.WorkspaceDir)
	}
	if dir := strings.TrimSpace(asString(req.Input["workspace_dir"])); dir != "" {
		return dir
	}
	if policy.NodeExecWorkspace == nil {
		return ""
	}
	nodeID := strings.TrimSpace(asString(req.Input["id"]))
	if nodeID == "" {
		return ""
	}
	return strings.TrimSpace(policy.NodeExecWorkspace(nodeID))
}

// shellOperationCovered reports whether some remembered grant covers one
// requested operation.
func shellOperationCovered(requested shellOperation, grants []shellOperation) bool {
	for _, granted := range grants {
		if granted.Op != requested.Op {
			continue
		}
		if shellDirsCover(granted.Dirs, requested.Dirs) {
			return true
		}
	}
	return false
}

// shellPatternFullyCovered is the "all segments must hit" rule: a command of N
// operations is admitted only when every one of them is covered.
func shellPatternFullyCovered(pattern shellCommandPattern, grants []shellOperation) bool {
	if len(pattern.Ops) == 0 {
		return false
	}
	for _, requested := range pattern.Ops {
		if !shellOperationCovered(requested, grants) {
			return false
		}
	}
	return true
}

func shellDirsCover(granted, requested []string) bool {
	if len(granted) != len(requested) {
		return false
	}
	for i := range granted {
		if !shellDirCovers(granted[i], requested[i]) {
			return false
		}
	}
	return true
}

// shellDirCovers implements subtree inheritance: a grant on /a/b covers /a/b and
// everything below it, never /a and never /a/bc.
func shellDirCovers(granted, requested string) bool {
	if granted == requested {
		return true
	}
	if granted == "" || requested == "" {
		return false
	}
	if !isAbsoluteShellPath(granted) || !isAbsoluteShellPath(requested) {
		// A relative directory has no subtree relationship we can trust.
		return false
	}
	granted = trimTrailingShellSeparator(granted)
	if granted == "/" {
		return true
	}
	return strings.HasPrefix(requested, granted+"/")
}

func isAbsoluteShellPath(value string) bool {
	return strings.HasPrefix(value, "/") ||
		(len(value) > 2 && value[1] == ':' && (value[2] == '/' || value[2] == '\\'))
}

func trimTrailingShellSeparator(value string) string {
	for len(value) > 1 && strings.HasSuffix(value, "/") {
		value = value[:len(value)-1]
	}
	return value
}

// ShellPatternRefusal explains why this request will not be remembered as a
// (operation, directory) grant, or "" when it can be.
//
// It exists so the fail-closed path is observable rather than silent: a caller
// surface (GET /permissions) can tell the user "this command keeps asking because
// its value is not static" instead of leaving them to guess why an approval did
// not stick. It reads only the request and the policy, so calling it is free of
// side effects.
func (m *PermissionManager) ShellPatternRefusal(req PermissionRequest) string {
	if m == nil || !isShellPatternTool(req.ToolName) {
		return ""
	}
	policy := m.currentPolicy()
	resolution := resolveShellCommandPattern(policy, req)
	if resolution.Note != "" {
		return resolution.Note
	}
	if resolution.Pattern.EscapesBase {
		// The path relationship refuses it, not the command name. Say so, because
		// the user's reaction differs: the fix is to point the command somewhere
		// inside the workspace, not to avoid the tool.
		return "command reaches outside the base directory, so it is never remembered: " + resolution.Pattern.EscapeReason
	}
	if !patternGrantApplies(policy, req) {
		// The command parses, but a floor refuses to remember it. Say which one,
		// because "high-risk command" and "this node is not `approve`" call for
		// very different user reactions.
		if tooling.ClassifyShellCommandRisk(req.Command).Level == tooling.ShellRiskHigh {
			return "high-risk shell command is never remembered: " + tooling.ClassifyShellCommandRisk(req.Command).Reason
		}
		if !policy.InteractiveApproval.Enabled {
			return "interactive approval is disabled, so no command pattern is remembered"
		}
		if policy.NodeExecTrustedDisabled {
			return "the active security profile does not permit remembering commands"
		}
		return "this node's execution policy does not permit remembering commands"
	}
	return ""
}

// GrantRefusal explains why THIS request would not leave a remembered grant
// behind, or "" when it would. It is the one-stop form of ShellPatternRefusal for
// the approval surface: the shell tools report their own reason (unresolvable
// command, escaping path, a floor), and every other tool says whether it has a
// stable pattern at all.
//
// It answers a question about a REQUEST, not about a stored record: it is derived
// from the same predicate that gates recording, so it cannot disagree with what
// the manager would actually do.
func (m *PermissionManager) GrantRefusal(req PermissionRequest) string {
	if m == nil {
		return ""
	}
	policy := m.currentPolicy()
	if isShellPatternTool(req.ToolName) {
		return m.ShellPatternRefusal(req)
	}
	if permissionPatternKeyForPolicy(policy, req) == "" {
		return "tool " + strings.ToLower(strings.TrimSpace(req.ToolName)) + " has no stable pattern, so this approval is single-use"
	}
	return ""
}

// AuditSession is the read-only observability view of one session's remembered
// grants: who supplied each one, and why a still-pending approval would not
// become one.
//
// It is deliberately separate from ExportSession, which is the persistence form:
// the audit view annotates pending requests with a derived reason, and that
// reason must never be written to disk (it depends on the CURRENT policy, so a
// persisted copy would go stale).
func (m *PermissionManager) AuditSession(sessionID string) PermissionGrantAudit {
	if m == nil {
		return PermissionGrantAudit{}
	}
	state := m.ExportSession(sessionID)
	audit := PermissionGrantAudit{
		Overrides: state.Overrides,
		Pending:   make([]PendingPermissionAudit, 0, len(state.Pending)),
	}
	for _, pending := range state.Pending {
		audit.Pending = append(audit.Pending, PendingPermissionAudit{
			PendingPermission:   pending,
			NotRememberedReason: m.GrantRefusal(pending.Request),
		})
	}
	return audit
}

// sortedDecisionKeys returns the decision map's keys in a stable order so that a
// subtree scan is deterministic across runs.
func sortedDecisionKeys(decisions map[string]permissionOverride) []string {
	keys := make([]string, 0, len(decisions))
	for key := range decisions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
