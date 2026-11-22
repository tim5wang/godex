package workcontext

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/identity"
)

func TestArchitectureOperationsPersistReceiptsAndCompensate(t *testing.T) {
	ctx, scope, now := t.Context(), testScope(), time.Now()
	path := filepath.Join(t.TempDir(), "work-contexts.sqlite")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	desktop := mustCreate(t, store, scope, "architecture")
	actor, resource := architectureTestActor(scope, desktop.ID)
	initial, err := store.SaveArchitecture(ctx, scope, desktop.ID, architectureTestDocument("old"))
	if err != nil {
		t.Fatal(err)
	}
	preview, decision, err := store.RunArchitecture(ctx, actor, resource, architectureTestPreview(initial.Revision, "new"), now)
	if err != nil || !decision.Allowed || preview.PreviewID == "" || preview.BaseRevision != 1 {
		t.Fatalf("preview = %+v, %+v, %v", preview, decision, err)
	}
	if current, err := store.GetArchitecture(ctx, scope, desktop.ID); err != nil || current.Revision != 1 || current.Nodes[0].Name != "old" {
		t.Fatalf("preview modified the live document: %+v, %v", current, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := store.ReadArchitecturePreview(ctx, actor.Principal, resource, preview.PreviewID, now.Add(time.Hour))
	if err != nil || saved.PreviewID != preview.PreviewID || saved.BaseRevision != preview.BaseRevision ||
		saved.ExpiresAt != preview.ExpiresAt || len(saved.Architecture.Nodes) != 1 || saved.Architecture.Nodes[0].Name != "new" {
		t.Fatalf("saved proposal after restart and expiry = %+v, %v", saved, err)
	}
	cards, err := store.ArchitectureDeliveries(ctx, actor.Principal, resource, now)
	if err != nil || len(cards) != 1 || preview.Delivery == nil || cards[0] != *preview.Delivery {
		t.Fatalf("reopened delivery cards = %+v, %v", cards, err)
	}
	foreign := identity.NewPrincipal(scope.TenantID, "foreign-owner", "", identity.KindUser)
	if _, err := store.ReadArchitecturePreview(ctx, foreign, resource, preview.PreviewID, now); err == nil {
		t.Fatal("foreign owner read the evidence")
	}
	if _, err := store.ArchitectureDeliveries(ctx, foreign, resource, now); err == nil {
		t.Fatal("foreign owner listed the evidence")
	}
	run := func(command ArchitectureCommand) (ArchitectureResult, error) {
		t.Helper()
		result, _, err := store.RunArchitecture(ctx, actor, resource, command, now)
		return result, err
	}
	schema, stale := 2, 0
	commit := ArchitectureCommand{Action: identity.ArchitectureCommit, PreviewID: preview.PreviewID, IdempotencyKey: "publish",
		DeliverySchema: &schema, IfRevision: &stale}
	if _, err := run(commit); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown schema = %v", err)
	}
	schema = 1
	if _, err := run(commit); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale form = %v", err)
	}
	commit.IfRevision = &initial.Revision
	published, err := run(commit)
	if err != nil || published.Architecture.Revision != 2 || published.Architecture.Nodes[0].Name != "new" {
		t.Fatalf("publish = %+v, %v", published, err)
	}
	if replay, err := run(commit); err != nil || !replay.Replayed || replay.Architecture.Revision != 2 {
		t.Fatalf("publish replay = %+v, %v", replay, err)
	}
	other, err := run(architectureTestPreview(2, "other preview"))
	if err != nil {
		t.Fatal(err)
	}
	otherCommit := commit
	otherCommit.PreviewID, otherCommit.IfRevision = other.PreviewID, &other.BaseRevision
	if _, err := run(otherCommit); !errors.Is(err, ErrConflict) {
		t.Fatalf("reused key on another preview: %v", err)
	}

	withdraw := ArchitectureCommand{Action: identity.ArchitectureWithdraw, PreviewID: preview.PreviewID, IdempotencyKey: "restore"}
	compensated, err := run(withdraw)
	if err != nil || compensated.Architecture.Revision != 3 || compensated.Architecture.Nodes[0].Name != "old" {
		t.Fatalf("compensation = %+v, %v", compensated, err)
	}
	if replay, err := run(withdraw); err != nil || !replay.Replayed || replay.Architecture.Revision != 3 {
		t.Fatalf("compensation replay = %+v, %v", replay, err)
	}
	detail, err := store.Get(ctx, scope, desktop.ID)
	if err != nil {
		t.Fatal(err)
	}
	total, audited, replayed := 0, 0, 0
	for _, event := range detail.Events {
		if event.Kind == "architecture_delivery" && event.Source == "architecture-preview://"+preview.PreviewID {
			item, err := store.EventDetail(ctx, scope, desktop.ID, event.ID)
			if err != nil || item.Delivery == nil || *item.Delivery != *preview.Delivery {
				t.Fatalf("replayed delivery event = %+v, %v", item, err)
			}
			replayed++
		}
		if event.Kind == "architecture_saved" {
			total++
			eventDetail, err := store.EventDetail(ctx, scope, desktop.ID, event.ID)
			if err != nil {
				t.Fatal(err)
			}
			if evidence := eventDetail.Architecture; evidence != nil {
				if evidence.ActorID != scope.OwnerID || evidence.NodeID != resource.NodeID || evidence.PreviewID != preview.PreviewID ||
					(evidence.Action != identity.ArchitectureCommit && evidence.Action != identity.ArchitectureWithdraw) {
					t.Fatalf("invalid durable architecture audit: %+v", evidence)
				}
				audited++
			}
		}
	}
	if replayed != 1 {
		t.Fatalf("preview event count = %d", replayed)
	}
	if total != 3 || audited != 2 {
		t.Fatalf("official architecture events = %d, with audit = %d, want 3 and 2", total, audited)
	}
}

func TestArchitectureOperationsRecheckRevisionAndBinding(t *testing.T) {
	store := newTestStore(t)
	ctx, scope, now := t.Context(), testScope(), time.Now()
	desktop := mustCreate(t, store, scope, "architecture")
	actor, resource := architectureTestActor(scope, desktop.ID)
	link, err := store.LinkSession(ctx, scope, desktop.ID, SessionLink{SessionID: "lead-session"})
	if err != nil || link.Role != "lead" {
		t.Fatalf("lead link = %+v, %v", link, err)
	}
	lead := actor
	lead.SessionID, lead.TurnID = link.SessionID, "turn"
	worker := lead
	worker.SessionID, worker.Role = "worker-session", "lead"
	if _, err := store.LinkSession(ctx, scope, desktop.ID, SessionLink{SessionID: worker.SessionID, Role: "worker"}); err != nil {
		t.Fatal(err)
	}
	if !store.ArchitectureActionAllowed(ctx, lead, resource, identity.ArchitecturePreview, now) ||
		!store.ArchitectureActionAllowed(ctx, worker, resource, identity.ArchitectureRead, now) ||
		store.ArchitectureActionAllowed(ctx, worker, resource, identity.ArchitecturePreview, now) {
		t.Fatal("discovery did not filter actions by persisted role")
	}
	if _, _, err := store.RunArchitecture(ctx, worker, resource, ArchitectureCommand{Action: identity.ArchitectureRead}, now); err != nil {
		t.Fatalf("worker could not read its desktop: %v", err)
	}
	if _, decision, err := store.RunArchitecture(ctx, worker, resource, architectureTestPreview(0, "worker write"), now); !errors.Is(err, ErrArchitectureDenied) || decision.Reason != identity.ReasonWrongRole {
		t.Fatalf("worker bypassed persisted role: %+v, %v", decision, err)
	}
	preview, _, err := store.RunArchitecture(ctx, lead, resource, architectureTestPreview(0, "draft"), now)
	if err != nil {
		t.Fatal(err)
	}
	commit := ArchitectureCommand{Action: identity.ArchitectureCommit, PreviewID: preview.PreviewID, IdempotencyKey: "publish"}
	if _, decision, err := store.RunArchitecture(ctx, lead, resource, commit, now); !errors.Is(err, ErrArchitectureDenied) || decision.Reason != identity.ReasonGrantRequired {
		t.Fatalf("ungranted operation = %+v, %v", decision, err)
	}
	if _, _, err := store.RunArchitecture(ctx, actor, resource, commit, now.Add(architecturePreviewTTL)); !errors.Is(err, ErrConflict) {
		t.Fatalf("expired preview was accepted: %v", err)
	}
	if _, err := store.SaveArchitecture(ctx, scope, desktop.ID, architectureTestDocument("intervening edit")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.RunArchitecture(ctx, actor, resource, commit, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale version was accepted: %v", err)
	}
	second, _, err := store.RunArchitecture(ctx, lead, resource, architectureTestPreview(1, "draft after edit"), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UnlinkSession(ctx, scope, desktop.ID, link.SessionID); err != nil {
		t.Fatal(err)
	}
	if store.ArchitectureActionAllowed(ctx, lead, resource, identity.ArchitectureRead, now) {
		t.Fatal("discovery retained access to a detached desktop")
	}
	commit.PreviewID = second.PreviewID
	if _, decision, err := store.RunArchitecture(ctx, actor, resource, commit, now); !errors.Is(err, ErrArchitectureDenied) || decision.Reason != identity.ReasonBindingChanged {
		t.Fatalf("detached preview = %+v, %v", decision, err)
	}
	current, err := store.GetArchitecture(ctx, scope, desktop.ID)
	if err != nil || current.Revision != 1 || current.Nodes[0].Name != "intervening edit" {
		t.Fatalf("rejected operations changed architecture: %+v, %v", current, err)
	}
	if _, err := store.LinkSession(ctx, scope, desktop.ID, SessionLink{SessionID: lead.SessionID}); err != nil {
		t.Fatal(err)
	}
	fresh, _, err := store.RunArchitecture(ctx, lead, resource, architectureTestPreview(1, "approved"), now)
	if err != nil {
		t.Fatal(err)
	}
	commit.PreviewID = fresh.PreviewID
	lead.Grant = &identity.OperationGrant{ID: "confirmation", SessionID: lead.SessionID, TurnID: lead.TurnID,
		PreviewID: fresh.PreviewID, Action: identity.ArchitectureCommit, Resource: resource, Revision: 1, ExpiresAt: now.Add(time.Minute)}
	if saved, decision, err := store.RunArchitecture(ctx, lead, resource, commit, now); err != nil || saved.Architecture.Revision != 2 || decision.DelegationID != lead.Grant.ID {
		t.Fatalf("precise host grant did not publish its draft: %+v, %+v, %v", saved, decision, err)
	}
	if _, decision, err := store.RunArchitecture(ctx, lead, resource, commit, now.Add(time.Minute)); !errors.Is(err, ErrArchitectureDenied) || decision.Reason != identity.ReasonGrantInactive {
		t.Fatalf("receipt retry did not recheck expired grant: %+v, %v", decision, err)
	}
}

func architectureTestActor(scope Scope, desktopID string) (identity.Actor, identity.Resource) {
	resource := identity.Resource{NodeID: "local", TenantID: scope.TenantID, OwnerID: scope.OwnerID, ID: desktopID}
	return identity.Actor{Principal: identity.NewPrincipal(scope.TenantID, scope.OwnerID, "", identity.KindUser), NodeID: resource.NodeID}, resource
}

func architectureTestDocument(name string) Architecture {
	return Architecture{Nodes: []ArchitectureNode{{ID: "root", Name: name, Kind: "service"}}}
}

func architectureTestPreview(revision int, name string) ArchitectureCommand {
	draft := architectureTestDocument(name)
	return ArchitectureCommand{Action: identity.ArchitecturePreview, Draft: &draft, IfRevision: &revision}
}
