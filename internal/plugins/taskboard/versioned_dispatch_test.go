package taskboard

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestPreviewedDispatchChecksRevisionAndReplaysAfterRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "taskboard.json")
	ledger, err := OpenLedger(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	card, err := ledger.CreateCard(CreateCardInput{Title: "Previewed work", StartStatus: StatusTodo, CreatedBy: "human"})
	if err != nil {
		t.Fatal(err)
	}
	title := "Changed since preview"
	updated, err := ledger.UpdateCard(card.ID, card.Version, "human", UpdateCardInput{Title: &title})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.StartExecutionAtVersion(card.ID, "old-preview", "worker", "taskboard", nil, card.Version); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale dispatch error = %v", err)
	}
	execution, replay, err := ledger.StartExecutionAtVersion(card.ID, "new-preview", "worker", "taskboard", nil, updated.Version)
	if err != nil || replay || execution.Status != ExecutionRunning {
		t.Fatalf("new dispatch = %+v, replay=%v, %v", execution, replay, err)
	}
	reopened, err := OpenLedger(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	repeated, replay, err := reopened.StartExecutionAtVersion(card.ID, "new-preview", "worker", "taskboard", nil, updated.Version)
	if err != nil || !replay || repeated.ID != execution.ID || repeated.SessionID != "worker" {
		t.Fatalf("dispatch replay = %+v, replay=%v, %v", repeated, replay, err)
	}
	stored, err := reopened.GetCard(card.ID)
	if err != nil || len(stored.Executions) != 1 {
		t.Fatalf("dispatch duplicated execution: %+v, %v", stored, err)
	}
	if _, err := reopened.MoveCard(card.ID, stored.Version, StatusDone, "agent"); !errors.Is(err, ErrDoneIsHumanOnly) {
		t.Fatalf("dispatch changed human acceptance gate: %v", err)
	}
}
