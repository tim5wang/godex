package workcontext

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// Architecture is the declarative structure of the project a stream works on.
//
// It exists because the first blueprint DERIVED its skeleton from the paths the delegated
// cards reported touching. That is not an architecture: a module nobody has worked on yet
// simply does not appear, business meaning (which box is the entry layer, which is storage)
// is lost, and the picture changes shape whenever the backlog moves. This type is the
// authored answer instead — a small tree a human or an agent DECLARES once, which the
// blueprint then draws as a stable frame and folds work onto.
//
// One document per stream, replaced as a whole (like the checkpoint): an architecture is
// read as a unit, and per-node patching would make it possible to save a tree with a
// dangling parent.
type Architecture struct {
	Nodes []ArchitectureNode `json:"nodes"`
	// Edges are the flows between boxes (calls, data, hand-offs). Containment is ParentID;
	// an edge is what makes the picture a flowchart rather than an outline.
	Edges     []ArchitectureEdge `json:"edges,omitempty"`
	Revision  int                `json:"revision"`
	UpdatedAt string             `json:"updated_at"`
	// Progress is the work-state overlay (see architecture_progress.go). Read-only here:
	// it is stored beside the document and never travels through a structural save.
	Progress *ArchitectureProgress `json:"progress,omitempty"`
}

// ArchitectureEdge is one directed flow between two declared nodes.
type ArchitectureEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label,omitempty"`
}

// ArchitectureNode is one box on the map.
//
// Paths is what ties architecture to work: a node claims the path prefixes it owns, and the
// blueprint puts a task under the deepest node whose prefix matches. That is the whole
// mechanism — no per-task assignment to maintain, and a task that touches no declared prefix
// lands in the explicit "unclassified" bucket instead of vanishing.
type ArchitectureNode struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	ParentID string   `json:"parent_id"`
	Paths    []string `json:"paths"`
	Note     string   `json:"note"`
}

// Limits, so a declared architecture stays a MAP. These are enforced on save rather than
// discovered by a reader staring at a hairball.
const (
	maxArchitectureNodes = 60
	maxArchitectureDepth = 4
	maxArchitectureName  = 40
	maxArchitecturePaths = 12
	maxArchitectureEdges = 120
	maxArchitectureLabel = 24
)

// ValidArchitectureKinds keeps `kind` to a vocabulary the UI can colour: a free-text kind
// would render every box the same and make the legend meaningless.
var ValidArchitectureKinds = []string{"layer", "module", "service", "store", "external"}

// GetArchitecture returns the declared architecture, or a zero value when none is saved.
//
// A missing architecture is NOT an error: every stream starts without one, and the blueprint
// has to be able to say "nothing declared yet" rather than fail.
func (s *Store) GetArchitecture(ctx context.Context, scope Scope, contextID string) (Architecture, error) {
	tenantID, ownerID := scopeArgs(scope)
	contextID = strings.TrimSpace(contextID)
	if contextID == "" {
		return Architecture{}, fmt.Errorf("%w: id is required", ErrInvalid)
	}
	if _, err := s.getContext(ctx, tenantID, ownerID, contextID); err != nil {
		return Architecture{}, err
	}
	return readArchitecture(ctx, s.db, tenantID, ownerID, contextID)
}

type architectureReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readArchitecture(ctx context.Context, reader architectureReader, tenantID, ownerID, contextID string) (Architecture, error) {
	var payload, progress string
	var revision int
	var updatedAt string
	err := reader.QueryRowContext(ctx, `
		SELECT payload_json, revision, updated_at, progress_json FROM wc_architectures
		WHERE tenant_id=? AND context_id=? AND owner_id=?`, tenantID, contextID, ownerID).
		Scan(&payload, &revision, &updatedAt, &progress)
	if err == sql.ErrNoRows {
		return Architecture{}, nil
	}
	if err != nil {
		return Architecture{}, err
	}
	var arch Architecture
	if err := json.Unmarshal([]byte(payload), &arch); err != nil {
		return Architecture{}, err
	}
	arch.Revision = revision
	arch.UpdatedAt = updatedAt
	arch.Progress = decodeArchitectureProgress(progress, arch)
	return arch, nil
}

// SaveArchitecture replaces the whole document after validating it.
//
// Validation is strict on purpose. A malformed tree (two nodes with one id, a parent that
// does not exist, a cycle) produces a diagram that either fails to draw or lies about the
// structure, and the author sees that only after the fact. Rejecting on save keeps the
// broken state out of the store entirely.
func (s *Store) SaveArchitecture(ctx context.Context, scope Scope, contextID string, arch Architecture) (Architecture, error) {
	tenantID, ownerID := scopeArgs(scope)
	contextID = strings.TrimSpace(contextID)
	if err := checkScopeWritable(scope); err != nil {
		return Architecture{}, err
	}
	if contextID == "" {
		return Architecture{}, fmt.Errorf("%w: id is required", ErrInvalid)
	}
	normalized, err := normalizeArchitecture(arch)
	if err != nil {
		return Architecture{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Architecture{}, err
	}
	defer tx.Rollback()
	if _, err := requireEditableContextTx(ctx, tx, tenantID, ownerID, contextID); err != nil {
		return Architecture{}, err
	}
	current, err := readArchitecture(ctx, tx, tenantID, ownerID, contextID)
	if err != nil {
		return Architecture{}, err
	}
	saved, err := writeArchitectureTx(ctx, tx, tenantID, ownerID, contextID, current.Revision, normalized, nowRFC3339())
	if err != nil {
		return Architecture{}, err
	}
	return saved, tx.Commit()
}

func writeArchitectureTx(ctx context.Context, tx *sql.Tx, tenantID, ownerID, contextID string, previousRevision int, arch Architecture, now string) (Architecture, error) {
	arch.Revision = previousRevision + 1
	arch.UpdatedAt = now
	payload, err := json.Marshal(arch)
	if err != nil {
		return Architecture{}, err
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO wc_architectures(tenant_id, context_id, owner_id, payload_json, revision, updated_at)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(tenant_id, context_id) DO UPDATE SET
			payload_json=excluded.payload_json, revision=excluded.revision, updated_at=excluded.updated_at
		WHERE wc_architectures.revision=? AND wc_architectures.owner_id=excluded.owner_id`,
		tenantID, contextID, ownerID, string(payload), arch.Revision, now, previousRevision)
	if err != nil {
		return Architecture{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return Architecture{}, err
	}
	if changed != 1 {
		return Architecture{}, ErrConflict
	}
	// A formal change is visible in the same desktop timeline as legacy saves.
	if err := recordEventTx(ctx, tx, tenantID, contextID, "architecture_saved",
		fmt.Sprintf("架构更新：%d 个节点", len(arch.Nodes)), "desktop",
		fmt.Sprintf("architecture:%d", arch.Revision), now); err != nil {
		return Architecture{}, err
	}
	return arch, nil
}

// normalizeArchitecture trims, validates and canonicalizes a document.
//
// Node ORDER is preserved rather than sorted: the author's order is the reading order of the
// map, and a stable order also keeps Mermaid node ids (`${prefix}${index}`) stable between
// saves, so the picture does not jump for no reason.
func normalizeArchitecture(arch Architecture) (Architecture, error) {
	nodes := make([]ArchitectureNode, 0, len(arch.Nodes))
	if len(arch.Nodes) > maxArchitectureNodes {
		return Architecture{}, fmt.Errorf("%w: architecture has %d nodes, at most %d allowed",
			ErrInvalid, len(arch.Nodes), maxArchitectureNodes)
	}
	seen := make(map[string]struct{}, len(arch.Nodes))
	byParent := make(map[string][]string, len(arch.Nodes))
	for _, node := range arch.Nodes {
		id := strings.TrimSpace(node.ID)
		name := strings.TrimSpace(node.Name)
		if id == "" || name == "" {
			return Architecture{}, fmt.Errorf("%w: every architecture node needs an id and a name", ErrInvalid)
		}
		if len([]rune(name)) > maxArchitectureName {
			return Architecture{}, fmt.Errorf("%w: node %s name is longer than %d characters",
				ErrInvalid, id, maxArchitectureName)
		}
		if _, dup := seen[id]; dup {
			return Architecture{}, fmt.Errorf("%w: duplicate node id %q", ErrInvalid, id)
		}
		seen[id] = struct{}{}
		kind := strings.TrimSpace(node.Kind)
		if kind == "" {
			kind = "module"
		}
		if !containsString(ValidArchitectureKinds, kind) {
			return Architecture{}, fmt.Errorf("%w: node %s has unknown kind %q (want one of %s)",
				ErrInvalid, id, kind, strings.Join(ValidArchitectureKinds, ", "))
		}
		paths := make([]string, 0, len(node.Paths))
		for _, path := range node.Paths {
			trimmed := strings.TrimSpace(path)
			if trimmed == "" {
				continue
			}
			paths = append(paths, trimmed)
		}
		if len(paths) > maxArchitecturePaths {
			return Architecture{}, fmt.Errorf("%w: node %s claims %d paths, at most %d allowed",
				ErrInvalid, id, len(paths), maxArchitecturePaths)
		}
		parent := strings.TrimSpace(node.ParentID)
		byParent[parent] = append(byParent[parent], id)
		nodes = append(nodes, ArchitectureNode{
			ID: id, Name: name, Kind: kind, ParentID: parent, Paths: paths,
			Note: strings.TrimSpace(node.Note),
		})
	}
	// Parents must exist, and the tree must be acyclic with bounded depth. Both are checked
	// against the SAVED document, so a node can never be reparented into a cycle.
	for _, node := range nodes {
		if node.ParentID != "" {
			if _, ok := seen[node.ParentID]; !ok {
				return Architecture{}, fmt.Errorf("%w: node %s names missing parent %q",
					ErrInvalid, node.ID, node.ParentID)
			}
		}
		depth := 0
		cursor := node
		for cursor.ParentID != "" {
			parent, ok := findArchitectureNode(nodes, cursor.ParentID)
			if !ok {
				break
			}
			cursor = parent
			depth++
			if depth > maxArchitectureDepth {
				return Architecture{}, fmt.Errorf("%w: node %s is nested deeper than %d levels",
					ErrInvalid, node.ID, maxArchitectureDepth)
			}
			if cursor.ID == node.ID {
				return Architecture{}, fmt.Errorf("%w: node %s takes part in a cycle", ErrInvalid, node.ID)
			}
		}
	}
	edges, err := normalizeArchitectureEdges(arch.Edges, seen)
	if err != nil {
		return Architecture{}, err
	}
	return Architecture{Nodes: nodes, Edges: edges}, nil
}

// normalizeArchitectureEdges keeps only edges that can be drawn: both ends declared, no
// self-loop. A repeated pair is dropped rather than refused, since it changes nothing.
func normalizeArchitectureEdges(input []ArchitectureEdge, nodes map[string]struct{}) ([]ArchitectureEdge, error) {
	if len(input) > maxArchitectureEdges {
		return nil, fmt.Errorf("%w: architecture has %d edges, at most %d allowed", ErrInvalid, len(input), maxArchitectureEdges)
	}
	var edges []ArchitectureEdge
	seen := make(map[string]struct{}, len(input))
	for _, edge := range input {
		from, to, label := strings.TrimSpace(edge.From), strings.TrimSpace(edge.To), strings.TrimSpace(edge.Label)
		if _, ok := nodes[from]; !ok || from == to {
			return nil, fmt.Errorf("%w: edge %s->%s must join two different declared nodes", ErrInvalid, from, to)
		}
		if _, ok := nodes[to]; !ok {
			return nil, fmt.Errorf("%w: edge %s->%s names missing node %q", ErrInvalid, from, to, to)
		}
		if len([]rune(label)) > maxArchitectureLabel {
			return nil, fmt.Errorf("%w: edge %s->%s label is longer than %d characters", ErrInvalid, from, to, maxArchitectureLabel)
		}
		key := architectureEdgeKey(from, to)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		edges = append(edges, ArchitectureEdge{From: from, To: to, Label: label})
	}
	return edges, nil
}

func findArchitectureNode(nodes []ArchitectureNode, id string) (ArchitectureNode, bool) {
	for _, node := range nodes {
		if node.ID == id {
			return node, true
		}
	}
	return ArchitectureNode{}, false
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
