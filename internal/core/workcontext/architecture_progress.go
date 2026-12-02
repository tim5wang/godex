package workcontext

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// ArchitectureProgress is the work-state overlay of a blueprint: which boxes and flows are
// planned, active, blocked or done. It is separate from the document on purpose. Structure
// changes rarely and goes through owner review; state changes every few turns, and an agent
// that had to ask for a confirmation to say "this part is finished" would stop saying it.
type ArchitectureProgress struct {
	Nodes map[string]ProgressMark `json:"nodes,omitempty"`
	// Edges are keyed "from->to".
	Edges map[string]ProgressMark `json:"edges,omitempty"`
}

type ProgressMark struct {
	Status    string `json:"status"`
	Note      string `json:"note,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

// ProgressUpdate targets a node (Node) or a flow (From+To). An empty Status clears the mark,
// which returns the box to the state derived from its delegated tasks.
type ProgressUpdate struct {
	Node   string `json:"node,omitempty"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
}

// Stored beside the document, so a status change bumps no revision and cannot invalidate a
// structural draft that is waiting for review.
func init() {
	migrations[23] = []string{`ALTER TABLE wc_architectures ADD COLUMN progress_json TEXT NOT NULL DEFAULT '{}'`}
}

var ValidProgressStatuses = []string{"planned", "active", "blocked", "done"}

const maxProgressNote = 120

func architectureEdgeKey(from, to string) string { return from + "->" + to }

// decodeArchitectureProgress drops marks whose target left the document, so a structural
// change can never leave state attached to a box that is no longer drawn.
func decodeArchitectureProgress(raw string, arch Architecture) *ArchitectureProgress {
	var stored ArchitectureProgress
	if json.Unmarshal([]byte(raw), &stored) != nil {
		return nil
	}
	out := ArchitectureProgress{Nodes: map[string]ProgressMark{}, Edges: map[string]ProgressMark{}}
	for _, node := range arch.Nodes {
		if mark, ok := stored.Nodes[node.ID]; ok {
			out.Nodes[node.ID] = mark
		}
	}
	for _, edge := range arch.Edges {
		key := architectureEdgeKey(edge.From, edge.To)
		if mark, ok := stored.Edges[key]; ok {
			out.Edges[key] = mark
		}
	}
	if len(out.Nodes)+len(out.Edges) == 0 {
		return nil
	}
	return &out
}

// UpdateArchitectureProgress merges state marks onto the published blueprint.
//
// It refuses unknown targets and names the valid ones: a mark on a box that does not exist
// would be silently invisible, and the caller (usually a model) can fix an id it can see.
func (s *Store) UpdateArchitectureProgress(ctx context.Context, scope Scope, contextID string, updates []ProgressUpdate) (Architecture, error) {
	tenantID, ownerID := scopeArgs(scope)
	contextID = strings.TrimSpace(contextID)
	if err := checkScopeWritable(scope); err != nil {
		return Architecture{}, err
	}
	if contextID == "" || len(updates) == 0 {
		return Architecture{}, fmt.Errorf("%w: desktop id and at least one progress update are required", ErrInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Architecture{}, err
	}
	defer tx.Rollback()
	if _, err := requireEditableContextTx(ctx, tx, tenantID, ownerID, contextID); err != nil {
		return Architecture{}, err
	}
	arch, err := readArchitecture(ctx, tx, tenantID, ownerID, contextID)
	if err != nil {
		return Architecture{}, err
	}
	if len(arch.Nodes) == 0 {
		return Architecture{}, fmt.Errorf("%w: this desktop has no published blueprint yet; draft one and have the owner publish it first", ErrInvalid)
	}
	progress := ArchitectureProgress{Nodes: map[string]ProgressMark{}, Edges: map[string]ProgressMark{}}
	if arch.Progress != nil {
		for key, mark := range arch.Progress.Nodes {
			progress.Nodes[key] = mark
		}
		for key, mark := range arch.Progress.Edges {
			progress.Edges[key] = mark
		}
	}
	names := make(map[string]string, len(arch.Nodes))
	for _, node := range arch.Nodes {
		names[node.ID] = node.Name
	}
	edges := make(map[string]struct{}, len(arch.Edges))
	for _, edge := range arch.Edges {
		edges[architectureEdgeKey(edge.From, edge.To)] = struct{}{}
	}
	now := nowRFC3339()
	var changed []string
	for _, update := range updates {
		status := strings.TrimSpace(update.Status)
		if status != "" && !containsString(ValidProgressStatuses, status) {
			return Architecture{}, fmt.Errorf("%w: unknown progress status %q (want one of %s, or empty to clear)",
				ErrInvalid, status, strings.Join(ValidProgressStatuses, ", "))
		}
		target, key, label := progress.Nodes, strings.TrimSpace(update.Node), ""
		if key != "" {
			if _, ok := names[key]; !ok {
				return Architecture{}, fmt.Errorf("%w: unknown blueprint node %q (nodes: %s)", ErrInvalid, key, sortedKeys(names))
			}
			label = names[key]
		} else {
			from, to := strings.TrimSpace(update.From), strings.TrimSpace(update.To)
			key = architectureEdgeKey(from, to)
			if _, ok := edges[key]; !ok {
				return Architecture{}, fmt.Errorf("%w: unknown blueprint edge %q; give node, or from and to of a declared edge", ErrInvalid, key)
			}
			target, label = progress.Edges, names[from]+" → "+names[to]
		}
		if status == "" {
			delete(target, key)
			continue
		}
		note := []rune(strings.TrimSpace(update.Note))
		if len(note) > maxProgressNote {
			note = note[:maxProgressNote]
		}
		target[key] = ProgressMark{Status: status, Note: string(note), UpdatedAt: now}
		changed = append(changed, label+" · "+status)
	}
	payload, err := json.Marshal(progress)
	if err != nil {
		return Architecture{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE wc_architectures SET progress_json=? WHERE tenant_id=? AND context_id=? AND owner_id=?`,
		string(payload), tenantID, contextID, ownerID); err != nil {
		return Architecture{}, err
	}
	if len(changed) > 0 {
		title := "蓝图进展：" + changed[0]
		if len(changed) > 1 {
			title += fmt.Sprintf(" 等 %d 项", len(changed))
		}
		if err := recordEventTx(ctx, tx, tenantID, contextID, "architecture_progress", title, "desktop", "architecture-progress:"+newID(), now); err != nil {
			return Architecture{}, err
		}
	}
	arch.Progress = decodeArchitectureProgress(string(payload), arch)
	return arch, tx.Commit()
}

func sortedKeys(values map[string]string) string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

// BlueprintDigest is the one-screen reading of the blueprint an agent gets in its snapshot:
// every box with its state, so it can tell what to update without a tool round.
func BlueprintDigest(arch Architecture) string {
	if len(arch.Nodes) == 0 {
		return "Blueprint: not drawn yet. When asked for one, read the real project structure and save an architecture draft (nodes + edges).\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Blueprint r%d (%d nodes, %d edges; update state with work_context blueprint_progress):", arch.Revision, len(arch.Nodes), len(arch.Edges))
	for i, node := range arch.Nodes {
		if i == 40 {
			b.WriteString(" …")
			break
		}
		status := "unmarked"
		if arch.Progress != nil {
			if mark, ok := arch.Progress.Nodes[node.ID]; ok {
				status = mark.Status
			}
		}
		fmt.Fprintf(&b, " %s=%s", node.ID, status)
	}
	b.WriteString("\n")
	return b.String()
}
