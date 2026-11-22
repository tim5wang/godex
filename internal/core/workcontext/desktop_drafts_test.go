package workcontext

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestDesktopDraftConfirmationIsAtomicAcrossConnections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desktop.sqlite")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	ctx, scope := t.Context(), testScope()
	input := DesktopDraftInput{ContextInput: ContextInput{Title: "Orders work"}, BindSession: true}
	draft, err := first.ProposeDesktop(ctx, scope, "node", "session", "turn", input)
	if err != nil || draft.Result != nil {
		t.Fatalf("draft = %+v, %v", draft, err)
	}
	if repeated, err := first.ProposeDesktop(ctx, scope, "node", "session", "turn", input); err != nil || repeated.ID != draft.ID {
		t.Fatalf("draft replay = %+v, %v", repeated, err)
	}
	if items, err := first.List(ctx, scope); err != nil || len(items) != 0 {
		t.Fatalf("proposal created a desktop: %+v, %v", items, err)
	}
	otherScope := Scope{TenantID: scope.TenantID, OwnerID: "peer"}
	if _, err := first.GetDesktopDraft(ctx, otherScope, "node", draft.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("peer read error = %v", err)
	}
	if _, err := first.CommitDesktopDraft(ctx, scope, "other-node", draft.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong-node confirmation error = %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	type outcome struct {
		receipt DesktopDraftReceipt
		err     error
	}
	confirmed := make(chan outcome, 2)
	for _, store := range []*Store{first, reopened} {
		go func() {
			receipt, err := store.CommitDesktopDraft(ctx, scope, "node", draft.ID)
			confirmed <- outcome{receipt, err}
		}()
	}
	a, b := <-confirmed, <-confirmed
	if a.err != nil || b.err != nil || a.receipt.Context.ID != b.receipt.Context.ID ||
		a.receipt.Link == nil || b.receipt.Link == nil || *a.receipt.Link != *b.receipt.Link || a.receipt.Link.Role != "lead" {
		t.Fatalf("confirmations diverged: %+v and %+v", a, b)
	}
	owner, desktopID, err := reopened.SessionBinding(ctx, "session")
	if err != nil || owner != scope || desktopID != a.receipt.Context.ID {
		t.Fatalf("desktop binding = %+v/%s, %v", owner, desktopID, err)
	}
	if items, err := reopened.List(ctx, scope); err != nil || len(items) != 1 {
		t.Fatalf("confirmations created %+v, %v", items, err)
	}
}

func TestDesktopDraftCannotOverrideAnExistingBinding(t *testing.T) {
	store := newTestStore(t)
	ctx, scope := t.Context(), testScope()
	draft, err := store.ProposeDesktop(ctx, scope, "node", "session", "turn", DesktopDraftInput{
		ContextInput: ContextInput{Title: "Proposed desktop"}, BindSession: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	desktop := mustCreate(t, store, scope, "Already connected")
	if _, err := store.LinkSession(ctx, scope, desktop.ID, SessionLink{SessionID: draft.SessionID}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitDesktopDraft(ctx, scope, "node", draft.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("overrode existing binding: %v", err)
	}
	saved, err := store.GetDesktopDraft(ctx, scope, "node", draft.ID)
	if err != nil || saved.Result != nil {
		t.Fatalf("failed confirmation changed the draft = %+v, %v", saved, err)
	}
	if items, err := store.List(ctx, scope); err != nil || len(items) != 1 || items[0].ID != desktop.ID {
		t.Fatalf("failed confirmation left a desktop behind = %+v, %v", items, err)
	}
}
