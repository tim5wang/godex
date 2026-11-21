package workcontext

import (
	"context"
	"errors"
	"testing"
)

// The architecture is an AUTHORED document, so these tests are mostly about refusing bad
// input: a tree with a duplicate id, a missing parent or a cycle draws either nothing or a
// lie, and the author only finds out after saving. Validation keeps that out of the store.

func TestArchitectureRoundTripsAndBumpsRevision(t *testing.T) {
	s := newTestStore(t)
	ctx, scope := context.Background(), testScope()
	c := mustCreate(t, s, scope, "architecture")

	// A stream starts with NO architecture. That must be a normal state, not an error: the
	// blueprint has to be able to say "nothing declared yet".
	empty, err := s.GetArchitecture(ctx, scope, c.ID)
	if err != nil {
		t.Fatalf("GetArchitecture on a fresh stream: %v", err)
	}
	if len(empty.Nodes) != 0 || empty.Revision != 0 {
		t.Fatalf("fresh stream should have no architecture, got %+v", empty)
	}

	saved, err := s.SaveArchitecture(ctx, scope, c.ID, Architecture{Nodes: []ArchitectureNode{
		{ID: "ui", Name: "前端", Kind: "layer", Paths: []string{"ui/web"}},
		{ID: "core", Name: "内核", Kind: "layer", Paths: []string{"internal/core"}},
		{ID: "store-node", Name: "存储", Kind: "store", ParentID: "core", Paths: []string{" internal/core/workcontext "}},
	}})
	if err != nil {
		t.Fatalf("SaveArchitecture: %v", err)
	}
	if saved.Revision != 1 {
		t.Fatalf("first save revision = %d, want 1", saved.Revision)
	}
	// Paths are trimmed on the way in, so prefix matching later is not defeated by stray
	// whitespace the author pasted in.
	if saved.Nodes[2].Paths[0] != "internal/core/workcontext" {
		t.Fatalf("path not trimmed: %q", saved.Nodes[2].Paths[0])
	}

	read, err := s.GetArchitecture(ctx, scope, c.ID)
	if err != nil {
		t.Fatalf("GetArchitecture: %v", err)
	}
	// Order is the author's reading order and must survive a round trip: it is also what
	// keeps the generated Mermaid ids stable between saves.
	if len(read.Nodes) != 3 || read.Nodes[0].ID != "ui" || read.Nodes[2].ID != "store-node" {
		t.Fatalf("node order not preserved: %+v", read.Nodes)
	}
	if read.Revision != 1 {
		t.Fatalf("revision = %d, want 1", read.Revision)
	}

	// The document ships with Detail, so the overview's first card does not have to
	// round-trip before it can paint.
	detail, err := s.Get(ctx, scope, c.ID)
	if err != nil {
		t.Fatalf("Get detail: %v", err)
	}
	if len(detail.Architecture.Nodes) != 3 {
		t.Fatalf("detail did not carry the architecture: %+v", detail.Architecture)
	}

	// Re-declaring replaces the whole tree and advances the revision, and the change is
	// visible in the timeline rather than being a silent settings edit.
	second, err := s.SaveArchitecture(ctx, scope, c.ID, Architecture{Nodes: []ArchitectureNode{
		{ID: "ui", Name: "前端", Kind: "layer"},
	}})
	if err != nil {
		t.Fatalf("second SaveArchitecture: %v", err)
	}
	if second.Revision != 2 {
		t.Fatalf("second save revision = %d, want 2", second.Revision)
	}
	detail, err = s.Get(ctx, scope, c.ID)
	if err != nil {
		t.Fatalf("Get detail after replace: %v", err)
	}
	if len(detail.Architecture.Nodes) != 1 {
		t.Fatalf("replace did not shrink the tree: %+v", detail.Architecture.Nodes)
	}
	found := false
	for _, event := range detail.Events {
		if event.Kind == "architecture_saved" {
			found = true
		}
	}
	if !found {
		t.Fatal("architecture save left no event")
	}
}

func TestArchitectureRejectsMalformedTrees(t *testing.T) {
	s := newTestStore(t)
	ctx, scope := context.Background(), testScope()
	c := mustCreate(t, s, scope, "bad-arch")

	cases := map[string]Architecture{
		"duplicate id": {Nodes: []ArchitectureNode{
			{ID: "a", Name: "A", Kind: "module"},
			{ID: "a", Name: "A again", Kind: "module"},
		}},
		"missing parent": {Nodes: []ArchitectureNode{
			{ID: "a", Name: "A", Kind: "module", ParentID: "ghost"},
		}},
		"cycle": {Nodes: []ArchitectureNode{
			{ID: "a", Name: "A", Kind: "module", ParentID: "b"},
			{ID: "b", Name: "B", Kind: "module", ParentID: "a"},
		}},
		"self parent": {Nodes: []ArchitectureNode{
			{ID: "a", Name: "A", Kind: "module", ParentID: "a"},
		}},
		"unknown kind": {Nodes: []ArchitectureNode{
			{ID: "a", Name: "A", Kind: "nonsense"},
		}},
		"no id": {Nodes: []ArchitectureNode{
			{ID: "  ", Name: "A", Kind: "module"},
		}},
		"no name": {Nodes: []ArchitectureNode{
			{ID: "a", Name: "  ", Kind: "module"},
		}},
	}
	for name, arch := range cases {
		if _, err := s.SaveArchitecture(ctx, scope, c.ID, arch); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
	// Nothing was written by any of the refusals.
	read, err := s.GetArchitecture(ctx, scope, c.ID)
	if err != nil {
		t.Fatalf("GetArchitecture: %v", err)
	}
	if len(read.Nodes) != 0 {
		t.Fatalf("a rejected save still wrote %d nodes", len(read.Nodes))
	}
}

func TestArchitectureRespectsOwnershipAndArchivedStreams(t *testing.T) {
	s := newTestStore(t)
	ctx, scope := context.Background(), testScope()
	c := mustCreate(t, s, scope, "owned")
	arch := Architecture{Nodes: []ArchitectureNode{{ID: "a", Name: "A", Kind: "module"}}}
	if _, err := s.SaveArchitecture(ctx, scope, c.ID, arch); err != nil {
		t.Fatalf("SaveArchitecture: %v", err)
	}

	// Another owner and another tenant must not see or overwrite it: the document is scoped
	// data like every other stream record, not a global setting.
	otherOwner := Scope{TenantID: scope.TenantID, OwnerID: "someone-else"}
	if got, err := s.GetArchitecture(ctx, otherOwner, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner read the architecture: %v %+v", err, got)
	}
	if _, err := s.SaveArchitecture(ctx, otherOwner, c.ID, arch); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner wrote the architecture: %v", err)
	}

	// An archived stream is read-only, so declaring its structure is refused like any other
	// edit — while READING it stays allowed, because the archive must remain inspectable.
	current, err := s.Get(ctx, scope, c.ID)
	if err != nil {
		t.Fatalf("re-read before archiving: %v", err)
	}
	// Patch is optimistic-concurrency, so it needs the version it is patching FROM; passing
	// 0 never matches a row and surfaces as a spurious conflict.
	if _, err := s.Patch(ctx, scope, c.ID, ContextPatch{Status: ptr("archived"), IfVersion: current.Context.Version}); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if _, err := s.SaveArchitecture(ctx, scope, c.ID, arch); !errors.Is(err, ErrArchived) {
		t.Fatalf("archived stream accepted a save: %v", err)
	}
	if got, err := s.GetArchitecture(ctx, scope, c.ID); err != nil || len(got.Nodes) != 1 {
		t.Fatalf("archived stream could not be read: %v %+v", err, got)
	}
}

func TestArchitectureCapsSizeAndDepth(t *testing.T) {
	s := newTestStore(t)
	ctx, scope := context.Background(), testScope()
	c := mustCreate(t, s, scope, "big")

	tooMany := make([]ArchitectureNode, 0, maxArchitectureNodes+1)
	for i := 0; i <= maxArchitectureNodes; i++ {
		tooMany = append(tooMany, ArchitectureNode{ID: "n" + itoa(i), Name: "n", Kind: "module"})
	}
	if _, err := s.SaveArchitecture(ctx, scope, c.ID, Architecture{Nodes: tooMany}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid for %d nodes, got %v", len(tooMany), err)
	}

	// Deeper than the cap: every level names the one above it.
	deep := make([]ArchitectureNode, 0, maxArchitectureDepth+2)
	for i := 0; i <= maxArchitectureDepth+1; i++ {
		node := ArchitectureNode{ID: "d" + itoa(i), Name: "d", Kind: "module"}
		if i > 0 {
			node.ParentID = "d" + itoa(i-1)
		}
		deep = append(deep, node)
	}
	if _, err := s.SaveArchitecture(ctx, scope, c.ID, Architecture{Nodes: deep}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid for depth %d, got %v", len(deep), err)
	}
}

// itoa avoids importing strconv into a file that is otherwise pure data plumbing.
func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := make([]byte, 0, 4)
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	return string(digits)
}
