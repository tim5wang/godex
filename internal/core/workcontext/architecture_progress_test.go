package workcontext

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/identity"
)

func TestArchitectureProgressOverlay(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	scope := Scope{TenantID: "t1", OwnerID: "u1"}
	desk, err := store.Create(ctx, scope, ContextInput{Title: "blueprint"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := store.UpdateArchitectureProgress(ctx, scope, desk.ID, []ProgressUpdate{{Node: "api", Status: "done"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("progress without a blueprint = %v, want ErrInvalid", err)
	}
	doc := Architecture{
		Nodes: []ArchitectureNode{{ID: "api", Name: "API"}, {ID: "core", Name: "Core"}, {ID: "db", Name: "DB", Kind: "store"}},
		Edges: []ArchitectureEdge{{From: "api", To: "core", Label: "调用"}, {From: "core", To: "db"}, {From: "api", To: "core"}},
	}
	saved, err := store.SaveArchitecture(ctx, scope, desk.ID, doc)
	if err != nil {
		t.Fatalf("SaveArchitecture: %v", err)
	}
	if len(saved.Edges) != 2 {
		t.Fatalf("edges = %d, want the repeated pair dropped", len(saved.Edges))
	}
	if _, err := store.SaveArchitecture(ctx, scope, desk.ID, Architecture{Nodes: doc.Nodes, Edges: []ArchitectureEdge{{From: "api", To: "gone"}}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("dangling edge = %v, want ErrInvalid", err)
	}

	got, err := store.UpdateArchitectureProgress(ctx, scope, desk.ID, []ProgressUpdate{
		{Node: "api", Status: "done", Note: "路由已上线"},
		{From: "api", To: "core", Status: "active"},
	})
	if err != nil {
		t.Fatalf("UpdateArchitectureProgress: %v", err)
	}
	if got.Revision != saved.Revision {
		t.Fatalf("revision moved %d -> %d; a state mark must not invalidate structural drafts", saved.Revision, got.Revision)
	}
	if got.Progress.Nodes["api"].Note != "路由已上线" || got.Progress.Edges["api->core"].Status != "active" {
		t.Fatalf("progress = %+v", got.Progress)
	}
	if _, err := store.UpdateArchitectureProgress(ctx, scope, desk.ID, []ProgressUpdate{{Node: "nope", Status: "done"}}); err == nil || !strings.Contains(err.Error(), "api, core, db") {
		t.Fatalf("unknown node error = %v, want it to list the valid ids", err)
	}
	if _, err := store.UpdateArchitectureProgress(ctx, scope, desk.ID, []ProgressUpdate{{Node: "api", Status: "finished"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown status = %v, want ErrInvalid", err)
	}

	// Removing a node drops its mark and its edges' marks; the rest survives the new revision.
	if _, err := store.UpdateArchitectureProgress(ctx, scope, desk.ID, []ProgressUpdate{{Node: "db", Status: "blocked"}}); err != nil {
		t.Fatalf("mark db: %v", err)
	}
	if _, err := store.SaveArchitecture(ctx, scope, desk.ID, Architecture{Nodes: doc.Nodes[1:], Edges: doc.Edges[1:2]}); err != nil {
		t.Fatalf("restructure: %v", err)
	}
	after, err := store.GetArchitecture(ctx, scope, desk.ID)
	if err != nil {
		t.Fatalf("GetArchitecture: %v", err)
	}
	if after.Progress == nil || len(after.Progress.Nodes) != 1 || after.Progress.Nodes["db"].Status != "blocked" || len(after.Progress.Edges) != 0 {
		t.Fatalf("progress after restructure = %+v", after.Progress)
	}
	cleared, err := store.UpdateArchitectureProgress(ctx, scope, desk.ID, []ProgressUpdate{{Node: "db", Status: ""}})
	if err != nil || cleared.Progress != nil {
		t.Fatalf("clear = %+v, %v", cleared.Progress, err)
	}
	if digest := BlueprintDigest(after); !strings.Contains(digest, "db=blocked") || !strings.Contains(digest, "core=unmarked") {
		t.Fatalf("digest = %q", digest)
	}
}

func TestStaleArchitectureDraftIsReportedAndDiscardable(t *testing.T) {
	store := newTestStore(t)
	ctx, scope := context.Background(), testScope()
	desk := mustCreate(t, store, scope, "drafts")
	principal := identity.NewPrincipal(scope.TenantID, scope.OwnerID, "", identity.KindUser)
	resource := identity.Resource{NodeID: "n1", TenantID: scope.TenantID, OwnerID: scope.OwnerID, ID: desk.ID}
	actor := identity.Actor{Principal: principal, NodeID: "n1"}
	now := time.Now()
	zero := 0
	draft := Architecture{Nodes: []ArchitectureNode{{ID: "a", Name: "A"}}}
	preview := func() string {
		t.Helper()
		result, _, err := store.RunArchitecture(ctx, actor, resource, ArchitectureCommand{Action: identity.ArchitecturePreview, IfRevision: &zero, Draft: &draft}, now)
		if err != nil {
			t.Fatalf("preview: %v", err)
		}
		return result.PreviewID
	}
	stale, kept := preview(), preview()
	if _, _, err := store.RunArchitecture(ctx, actor, resource, ArchitectureCommand{Action: identity.ArchitectureCommit, PreviewID: kept, IdempotencyKey: "k"}, now); err != nil {
		t.Fatalf("commit: %v", err)
	}
	cards, err := store.ArchitectureDeliveries(ctx, principal, resource, now)
	if err != nil || len(cards) != 2 || cards[0].Status != "committed" || cards[1].Status != "stale" {
		t.Fatalf("cards = %+v, %v; want the published one and a stale draft", cards, err)
	}
	if read, err := store.ReadArchitecturePreview(ctx, principal, resource, stale, now); err != nil || read.PreviewStatus != "stale" {
		t.Fatalf("stale preview = %q, %v", read.PreviewStatus, err)
	}
	// A published draft holds the receipt a withdraw restores from, so it cannot be discarded.
	if err := store.DiscardArchitecturePreview(ctx, principal, resource, kept, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("discard published = %v, want ErrConflict", err)
	}
	if err := store.DiscardArchitecturePreview(ctx, principal, resource, stale, now); err != nil {
		t.Fatalf("discard stale: %v", err)
	}
	if cards, _ := store.ArchitectureDeliveries(ctx, principal, resource, now); len(cards) != 1 {
		t.Fatalf("after discard cards = %+v", cards)
	}
}

func TestObservedNotesAreUsedAndFiledByArea(t *testing.T) {
	store := newTestStore(t)
	ctx, scope := context.Background(), testScope()
	desk := mustCreate(t, store, scope, "notes")
	if _, err := store.SaveArchitecture(ctx, scope, desk.ID, Architecture{Nodes: []ArchitectureNode{
		{ID: "entry", Name: "入口层", Kind: "layer"},
		{ID: "browser", Name: "浏览器控制", ParentID: "entry", Paths: []string{"internal/browser"}},
		{ID: "store", Name: "存储", Paths: []string{"internal/core/workcontext"}},
	}}); err != nil {
		t.Fatal(err)
	}
	// A note needs only a title and content; the caller's defaults supply the rest.
	note := func(title, content, area string) Fact {
		t.Helper()
		f, _, err := store.CaptureObservation(ctx, scope, desk.ID, FactInput{Title: title, Content: content, Kind: "fact", Scope: ScopeForArea(desk.ID, area)})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	explicit := note("会话复用", "标签页按 session 复用，关闭由调用方负责", "browser")
	inferred := note("迁移编号", "迁移在 internal/core/workcontext/store.go 里按 schemaVersion 顺序执行", "")
	named := note("层次", "入口层只做鉴权和路由", "")
	loose := note("约定", "提交信息用英文", "")
	proposal, err := store.CreateFact(ctx, scope, desk.ID, FactInput{Title: "待审", Content: "标签页按 session 复用 的替代说法", Kind: "fact", Scope: `{"env":"test"}`})
	if err != nil {
		t.Fatal(err)
	}

	// Observed notes reach automatic recall without anyone confirming them; a candidate does not.
	hits, err := store.RecallCurrent(ctx, scope, desk.ID, "标签页 session 复用")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, f := range hits {
		found[f.ID] = true
	}
	if !found[explicit.ID] || found[proposal.ID] {
		t.Fatalf("recall = %v; want the observed note and not the candidate", found)
	}
	if explicit.Current(time.Now()) || !explicit.Usable(time.Now()) {
		t.Fatal("an observed note is usable without being a confirmed fact")
	}

	all, err := store.Recall(ctx, scope, desk.ID, "current", "")
	if err != nil {
		t.Fatal(err)
	}
	areas := map[string]string{}
	for _, f := range store.AnnotateAreas(ctx, scope, desk.ID, all) {
		areas[f.ID] = f.Area
	}
	if areas[explicit.ID] != "browser" || areas[inferred.ID] != "store" || areas[named.ID] != "entry" || areas[loose.ID] != "" {
		t.Fatalf("areas = %v", areas)
	}
	// Asking for a frame returns what is filed under the nodes inside it too.
	under := store.FilterArea(ctx, scope, desk.ID, "entry", all)
	if len(under) != 2 {
		t.Fatalf("entry area holds %d facts, want the layer's own and its child's", len(under))
	}
}
