package backend

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

// The reported dead end: after a provider failure the card sits in in_progress
// with an execution whose stage=error / live=false, and every official action
// used to refuse (recover/retry are bound, move has no in_progress -> todo, the
// executor cancel only existed as an HTTP route). This walks the whole exit:
// abandon the dead attempt, then dispatch the SAME card again — no hand-made
// continuation card.
func TestTaskboardAbandonReleasesStuckCardAndRedispatches(t *testing.T) {
	service, executor, card := newTestTaskboardExecutor(t)
	ctx := context.Background()

	executionID, sessionID, err := executor.Execute(ctx, card)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	waitForBackendSnapshot(t, service, sessionID, func(snapshot Snapshot) bool { return !snapshot.Running })

	// Reproduce the reported state: dead attempt, recorded provider error, card
	// still in_progress with the holder pinned to the execution session.
	if _, err := executor.ledger.UpdateExecutionObservation(card.ID, executionID, taskboard.ExecutionObservation{
		Stage: taskboard.StageError, ErrorType: taskboard.ErrTypeProvider,
		LastError: "POST /agent/openai/v1/responses: 502 Bad Gateway",
	}); err != nil {
		t.Fatalf("write observation: %v", err)
	}
	// Observe only to confirm the attempt is not live (a live one is refused below);
	// the written provider error is what the board shows until the next
	// observation pass overwrites it.
	if _, live, err := executor.Observe(ctx, card.ID, executionID); err != nil || live {
		t.Fatalf("precondition: execution still live=%v err=%v", live, err)
	}
	stuck, err := executor.ledger.GetCard(card.ID)
	if err != nil || stuck.Status != taskboard.StatusInProgress || !stuck.HasRunningExecution() ||
		stuck.Executions[0].ErrorType != taskboard.ErrTypeProvider {
		t.Fatalf("precondition: card not in_progress on a provider-failed execution: %+v, %v", stuck, err)
	}

	abandoned, err := executor.Abandon(ctx, card.ID, executionID, "provider outage")
	if err != nil {
		t.Fatalf("abandon: %v", err)
	}
	if abandoned.Status != taskboard.StatusTodo || abandoned.Holder != "" {
		t.Fatalf("abandon must release the card to todo, got %+v", abandoned)
	}
	ex := abandoned.Executions[0]
	if ex.Status != taskboard.ExecutionCancelled || ex.ErrorType != taskboard.ErrTypeAbandoned {
		t.Fatalf("unexpected abandoned execution: %+v", ex)
	}

	// The same card runs again: one card, two attempts, no continuation card.
	nextID, nextSession, err := executor.Execute(ctx, abandoned)
	if err != nil {
		t.Fatalf("redispatch the same card: %v", err)
	}
	waitForBackendSnapshot(t, service, nextSession, func(snapshot Snapshot) bool { return !snapshot.Running })
	card2, err := executor.ledger.GetCard(card.ID)
	if err != nil {
		t.Fatalf("get card: %v", err)
	}
	if len(card2.Executions) != 2 || card2.Executions[1].ID != nextID {
		t.Fatalf("expected a second attempt on the same card, got %+v", card2.Executions)
	}
	if cards := executor.ledger.ListCards(taskboard.CardFilter{}); len(cards) != 1 {
		t.Fatalf("recovery created a continuation card: %d cards", len(cards))
	}
}

// The protection the task demands: a card whose turn IS still running must never
// be recycled from under the live worker.
func TestTaskboardAbandonRefusesLiveTurn(t *testing.T) {
	cfg := newTestConfig(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	service := newTestService(cfg, &stubCaller{started: started, block: release, responses: []protocol.Response{
		{Content: []protocol.Block{protocol.TextBlock("ok")}},
	}})
	ledger, err := taskboard.OpenLedger(filepath.Join(cfg.StateDir, "taskboard", "ledger.json"), cfg.WorkspaceDir)
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	executor := NewTaskboardExecutor(service, ledger)
	projects := ledger.ListProjects()
	card, err := ledger.CreateCard(taskboard.CreateCardInput{ProjectID: projects[0].ID, Title: "live worker", StartStatus: taskboard.StatusTodo})
	if err != nil {
		t.Fatalf("create card: %v", err)
	}
	executionID, _, err := executor.Execute(context.Background(), card)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("worker never reached the provider")
	}

	if _, err := executor.Abandon(context.Background(), card.ID, executionID, "recycle it"); err == nil ||
		!strings.Contains(err.Error(), "still running") {
		t.Fatalf("a live turn must not be abandoned, got %v", err)
	}
	current, err := ledger.GetCard(card.ID)
	if err != nil || current.Status != taskboard.StatusInProgress || !current.HasRunningExecution() {
		t.Fatalf("a refused abandon must not touch the card: %+v, %v", current, err)
	}
	close(release)
	waitForBackendSnapshot(t, service, current.Executions[0].SessionID, func(snapshot Snapshot) bool { return !snapshot.Running })
}
