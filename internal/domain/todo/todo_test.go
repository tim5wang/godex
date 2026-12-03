package todo

import (
	"errors"
	"testing"
)

type testRepository struct {
	items   []Item
	saveErr error
}

func (r *testRepository) Load() ([]Item, error) {
	return cloneItems(r.items), nil
}

func (r *testRepository) Save(items []Item) error {
	if r.saveErr != nil {
		return r.saveErr
	}
	r.items = cloneItems(items)
	return nil
}

// TestManagerResetClearsInMemoryItems asserts Reset() empties the in-memory
// list and next-id counter so future Add() calls start from id 1 again.
func TestManagerResetClearsInMemoryItems(t *testing.T) {
	repository := &testRepository{}
	mgr := NewManager(repository)
	if _, err := mgr.Add("first", ""); err != nil {
		t.Fatalf("add first: %v", err)
	}
	if _, err := mgr.Add("second", ""); err != nil {
		t.Fatalf("add second: %v", err)
	}
	if got := len(mgr.List()); got != 2 {
		t.Fatalf("expected 2 items before reset, got %d", got)
	}

	mgr.Reset()

	if got := len(mgr.List()); got != 0 {
		t.Fatalf("expected 0 items after reset, got %d", got)
	}
	if got := mgr.Render(); got != "No todos." {
		t.Fatalf("expected render to be %q after reset, got %q", "No todos.", got)
	}
	// Adding after reset must reuse id 1 so the persisted representation is
	// stable across clear-and-rebuild cycles.
	item, err := mgr.Add("after-reset", "")
	if err != nil {
		t.Fatalf("add after reset: %v", err)
	}
	if item.ID != 1 {
		t.Fatalf("expected id=1 after reset, got %d", item.ID)
	}
}

// TestManagerResetPersistsEmptySnapshot asserts Reset stores an empty
// repository snapshot so a fresh manager loads zero items.
func TestManagerResetPersistsEmptySnapshot(t *testing.T) {
	repository := &testRepository{}
	mgr := NewManager(repository)
	if _, err := mgr.Add("alpha", ""); err != nil {
		t.Fatalf("add alpha: %v", err)
	}
	if _, err := mgr.Add("beta", ""); err != nil {
		t.Fatalf("add beta: %v", err)
	}

	mgr.Reset()

	if len(repository.items) != 0 {
		t.Fatalf("expected empty repository snapshot, got %d items", len(repository.items))
	}
	other := NewManager(repository)
	if got := len(other.List()); got != 0 {
		t.Fatalf("expected re-opened manager to load 0 items, got %d", got)
	}
}

// TestManagerResetReturnsRepositoryError asserts that Reset() surfaces
// persistence errors instead of silently swallowing them,
// so the caller (the /todos clear command) can warn the user that
// stale todos may still haunt the next session.
func TestManagerResetReturnsRepositoryError(t *testing.T) {
	repository := &testRepository{}
	mgr := NewManager(repository)
	if _, err := mgr.Add("alpha", ""); err != nil {
		t.Fatalf("add alpha: %v", err)
	}
	repository.saveErr = errors.New("save failed")

	err := mgr.Reset()
	if err == nil {
		t.Fatalf("expected Reset to surface persistence error, got nil")
	}
}

func TestNewManagerLoadsRepositoryItems(t *testing.T) {
	repository := &testRepository{items: []Item{{ID: 7, Content: "persisted", Status: StatusPending}}}
	mgr := NewManager(repository)
	items := mgr.List()
	if len(items) != 1 || items[0].ID != 7 {
		t.Fatalf("expected repository item to be loaded, got %#v", items)
	}
}

// --- ApplyOps (incremental mutations) ---------------------------------------

func strPtr(s string) *string { return &s }

func statusPtr(s Status) *Status { return &s }

// TestApplyOpsPersistsIncrementalChange asserts the incremental path writes
// through the repository, so a re-opened manager sees the mutation.
func TestApplyOpsPersistsIncrementalChange(t *testing.T) {
	repository := &testRepository{}
	mgr := NewManager(repository)
	if _, err := mgr.Replace([]Item{
		{Content: "alpha", Status: StatusPending, ActiveForm: "alpha"},
		{Content: "beta", Status: StatusPending, ActiveForm: "beta"},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, err := mgr.ApplyOps([]Op{{Index: 1, Status: statusPtr(StatusCompleted)}}); err != nil {
		t.Fatalf("apply ops: %v", err)
	}

	other := NewManager(repository)
	items := other.List()
	if len(items) != 2 || items[0].Status != StatusCompleted || items[1].Status != StatusPending {
		t.Fatalf("expected persisted incremental change, got %+v", items)
	}
	if items[0].Content != "alpha" || items[1].Content != "beta" {
		t.Fatalf("expected content preserved, got %+v", items)
	}
}

// TestApplyOpsIsAtomicOnError asserts a failing op leaves both the in-memory
// list and the persisted snapshot untouched.
func TestApplyOpsIsAtomicOnError(t *testing.T) {
	repository := &testRepository{}
	mgr := NewManager(repository)
	if _, err := mgr.Replace([]Item{
		{Content: "alpha", Status: StatusPending, ActiveForm: "alpha"},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	_, err := mgr.ApplyOps([]Op{
		{Index: 1, Status: statusPtr(StatusCompleted)},
		{Index: 5, Status: statusPtr(StatusCompleted)},
	})
	if err == nil {
		t.Fatalf("expected out-of-range index to fail")
	}
	if items := mgr.List(); len(items) != 1 || items[0].Status != StatusPending {
		t.Fatalf("expected in-memory list untouched, got %+v", items)
	}
	if len(repository.items) != 1 || repository.items[0].Status != StatusPending {
		t.Fatalf("expected persisted snapshot untouched, got %+v", repository.items)
	}
}

// TestApplyOpsPersistErrorSurfaces asserts a repository failure is reported and
// the in-memory list keeps the old state.
func TestApplyOpsPersistErrorSurfaces(t *testing.T) {
	repository := &testRepository{}
	mgr := NewManager(repository)
	if _, err := mgr.Replace([]Item{{Content: "alpha", Status: StatusPending, ActiveForm: "alpha"}}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	repository.saveErr = errors.New("save failed")

	if _, err := mgr.ApplyOps([]Op{{Index: 1, Status: statusPtr(StatusCompleted)}}); err == nil {
		t.Fatalf("expected persistence error to surface")
	}
	if items := mgr.List(); items[0].Status != StatusPending {
		t.Fatalf("expected in-memory state unchanged after failed persist, got %+v", items)
	}
}

// TestApplyOpsKeepsAtMostOneInProgress asserts the existing constraint is
// enforced across the merge of old state and new ops, not just inside the ops.
func TestApplyOpsKeepsAtMostOneInProgress(t *testing.T) {
	mgr := NewManager(&testRepository{})
	if _, err := mgr.Replace([]Item{
		{Content: "alpha", Status: StatusInProgress, ActiveForm: "alpha"},
		{Content: "beta", Status: StatusPending, ActiveForm: "beta"},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Promoting beta while alpha is still in_progress must fail.
	if _, err := mgr.ApplyOps([]Op{{Index: 2, Status: statusPtr(StatusInProgress)}}); err == nil {
		t.Fatalf("expected two in_progress to be rejected")
	}
	// Completing alpha and promoting beta in one batch is the legal form.
	items, err := mgr.ApplyOps([]Op{
		{Index: 1, Status: statusPtr(StatusCompleted)},
		{Index: 2, Status: statusPtr(StatusInProgress)},
	})
	if err != nil {
		t.Fatalf("expected handover batch to succeed: %v", err)
	}
	if items[0].Status != StatusCompleted || items[1].Status != StatusInProgress {
		t.Fatalf("unexpected handover result: %+v", items)
	}
}

func TestApplyOpsDeletesAndRenumbers(t *testing.T) {
	mgr := NewManager(&testRepository{})
	if _, err := mgr.Replace([]Item{
		{Content: "a", Status: StatusPending, ActiveForm: "a"},
		{Content: "b", Status: StatusPending, ActiveForm: "b"},
		{Content: "c", Status: StatusPending, ActiveForm: "c"},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	items, err := mgr.ApplyOps([]Op{{Index: 2, Status: statusPtr(StatusDeleted)}})
	if err != nil {
		t.Fatalf("delete ops: %v", err)
	}
	if len(items) != 2 || items[0].Content != "a" || items[1].Content != "c" {
		t.Fatalf("expected tombstone dropped, got %+v", items)
	}
	if items[0].ID != 1 || items[1].ID != 2 {
		t.Fatalf("expected ids renumbered to match positions, got %+v", items)
	}
}

func TestApplyOpsRejectsEmptyBatch(t *testing.T) {
	mgr := NewManager(&testRepository{})
	if _, err := mgr.ApplyOps(nil); err == nil {
		t.Fatalf("expected empty op batch to be rejected")
	}
}

// TestApplyOpsMatchesReplaceNumbering pins the invariant that makes the
// incremental form safe to mix with the full form: both produce IDs equal to
// the 1-based position.
func TestApplyOpsMatchesReplaceNumbering(t *testing.T) {
	replaceMgr := NewManager(&testRepository{})
	opsMgr := NewManager(&testRepository{})
	seed := []Item{
		{Content: "a", Status: StatusPending, ActiveForm: "a"},
		{Content: "b", Status: StatusPending, ActiveForm: "b"},
	}
	if _, err := replaceMgr.Replace(seed); err != nil {
		t.Fatalf("replace seed: %v", err)
	}
	if _, err := opsMgr.Replace(seed); err != nil {
		t.Fatalf("ops seed: %v", err)
	}
	if _, err := opsMgr.ApplyOps([]Op{{Index: 2, Content: strPtr("b2")}}); err != nil {
		t.Fatalf("ops edit: %v", err)
	}

	replaced, err := replaceMgr.Replace([]Item{
		{Content: "a", Status: StatusPending, ActiveForm: "a"},
		{Content: "b2", Status: StatusPending, ActiveForm: "b"},
	})
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	applied := opsMgr.List()
	if len(replaced) != len(applied) {
		t.Fatalf("length mismatch: replace=%d ops=%d", len(replaced), len(applied))
	}
	for i := range replaced {
		if replaced[i].ID != applied[i].ID || replaced[i].Content != applied[i].Content || replaced[i].Status != applied[i].Status {
			t.Fatalf("item %d differs: replace=%+v ops=%+v", i, replaced[i], applied[i])
		}
	}
}
