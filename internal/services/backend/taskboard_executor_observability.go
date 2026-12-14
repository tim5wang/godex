package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/services/taskboardtelemetry"
)

// ---------------------------------------------------------------------------
// Execution observability + recovery (the "PJM can see why a run is stuck and
// nudge it back" half). These methods inspect live execution sessions through
// the backend Service, write the findings back into the ledger (so the board
// reflects reality without opening any conversation), finalize executions whose
// session has already failed, and let a human/PJM append a message to a running
// or stalled execution session to recover it.
// ---------------------------------------------------------------------------

// taskboardRecoveryActor is the actor recorded on recovery messages submitted
// into an execution session.
const taskboardRecoveryActor = "taskboard"

// Observe inspects the running execution for a card and returns where the run
// currently is (stage), how it last failed (error type / message), and what it
// last did (tool). The bool reports whether the run is still live (running a
// turn in-process or resumed from a persisted active turn).
func (e *TaskboardExecutor) Observe(ctx context.Context, cardID, executionID string) (taskboard.ExecutionObservation, bool, error) {
	card, err := e.ledger.GetCard(cardID)
	if err != nil {
		return taskboard.ExecutionObservation{}, false, err
	}
	ex, ok := findExecution(card, executionID)
	if !ok {
		return taskboard.ExecutionObservation{}, false, fmt.Errorf("taskboard: execution %s not found on card %s", executionID, cardID)
	}
	sessionID := executionSessionID(ex)
	if sessionID == "" {
		// No session recorded yet; nothing to observe.
		return taskboard.ExecutionObservation{}, false, nil
	}

	snapshot, _, err := e.executionSnapshot(ctx, card, sessionID, ex, false)
	if err != nil {
		// Session unavailable on disk / not loadable: the run cannot be live,
		// so report it as not running without fabricating a stage.
		return taskboard.ExecutionObservation{}, false, nil
	}

	obs, live := observeFromSnapshot(snapshot)
	// Write the observation back so the ledger always reflects the latest.
	_, _ = e.ledger.UpdateExecutionObservation(cardID, executionID, obs)
	return obs, live, nil
}

// reconcileStallThreshold is how long a run may stay idle with no progress
// before Reconcile marks it stalled. P0 uses a fixed default (30m); a future
// phase can make it configurable.
const reconcileStallThreshold = 30 * time.Minute

// Reconcile walks every running execution across the ledger, observes its
// session, and:
//   - finalizes a run after a terminal error or when the saved session shows
//     the reserved turn was never accepted;
//   - marks as stalled a run that is idle with no progress past the threshold
//     (G3: distinguishes a genuinely stuck/looping run from a slow-but-alive
//     task where an active turn is still making progress);
//   - otherwise writes the observation snapshot back so the board shows where
//     the run is (thinking / tool call / waiting approval);
//   - repairs missing links to persisted deliveries from reserved dispatch turns;
//   - additionally flags card-level ledger inconsistencies that are not running
//     zombies but leave the board ambiguous (G4, e.g. in_progress with holder
//     residue but no running execution).
//
// Stagnation is reported for a PJM or human to investigate.
func (e *TaskboardExecutor) Reconcile(ctx context.Context) (taskboard.ReconcileReport, error) {
	started := e.service.now()
	report := taskboard.ReconcileReport{StartedAt: started}
	for _, card := range e.ledger.ListCards(taskboard.CardFilter{}) {
		// ---- Pass 1: running executions and missing delivery links ----
		for _, ex := range card.Executions {
			running := ex.Status == taskboard.ExecutionRunning
			needsDelivery := ex.Host != nil && ex.Host.TurnID != "" && ex.Host.EmployeeRunID == "" && ex.DeliveryID == "" &&
				(running || ex.Status == taskboard.ExecutionCompleted)
			if !running && !needsDelivery {
				continue
			}
			if running {
				report.Scanned++
			}
			sessionID := executionSessionID(ex)
			if sessionID == "" {
				continue
			}
			snapshot, unaccepted, err := e.executionSnapshot(ctx, card, sessionID, ex, running)
			if err != nil {
				// Not loadable = the persisted session is gone; leave it to a
				// repair/cleanup step rather than auto-finalizing on a guess.
				continue
			}
			if needsDelivery {
				if err := e.reconcileWorkerDelivery(ctx, card, ex, snapshot.Turns); err != nil {
					return report, err
				}
			}
			if !running {
				continue
			}
			obs, live := observeFromSnapshot(snapshot)
			if unaccepted {
				obs.Stage = taskboard.StageInterrupted
				obs.ErrorType = taskboard.ErrTypeDispatch
				obs.LastError = "Worker turn was not accepted. Preview the card again to start a new execution."
			}
			result := taskboard.ReconcileResult{
				CardID:      card.ID,
				CardTitle:   card.Title,
				ExecutionID: ex.ID,
				Stage:       obs.Stage,
				ErrorType:   obs.ErrorType,
				LastTool:    obs.LastTool,
				LastError:   obs.LastError,
			}
			managed := ex.Host != nil && ex.Host.EmployeeRunID != ""
			if !live && obs.ErrorType != "" && !(managed && obs.ErrorType == taskboard.ErrTypeInterrupted) {
				status := taskboard.ExecutionFailed
				if obs.ErrorType == taskboard.ErrTypeCancelled {
					status = taskboard.ExecutionCancelled
				}
				summary := obs.LastError
				if summary == "" {
					summary = "run errored (no detail)"
				}
				if _, err := e.ledger.FinishExecutionWithObs(card.ID, ex.ID, status, summary, obs); err == nil {
					report.Finalized++
					result.Action = taskboard.ActionFinalized
				}
			} else if !live && obs.Stage != taskboard.StageWaitingApproval && e.isStalled(&ex, snapshot) {
				result.Stall = true
				result.StallReason = "idle_no_progress"
				result.Action = taskboard.ActionStalled
				report.Stalled++
			} else {
				result.Action = taskboard.ActionNone
			}
			if result.Action != taskboard.ActionFinalized && !unaccepted {
				if _, err := e.ledger.UpdateExecutionObservation(card.ID, ex.ID, obs); err == nil {
					report.Observed++
				}
			}
			report.Results = append(report.Results, result)
		}

		// ---- Pass 2: card-level consistency (G4), independent of running exes ----
		if card.Status == taskboard.StatusInProgress && !card.HasRunningExecution() && card.Holder != "" {
			report.Signals = append(report.Signals, taskboard.CardConsistency{
				CardID:    card.ID,
				CardTitle: card.Title,
				Field:     "holder/execution",
				Problem:   "in_progress but no running execution with holder residue",
				Suggested: "recover to finalize, or human accept",
			})
		}
		if card.Status == taskboard.StatusInReview {
			done, total := card.ChecklistProgress()
			if !card.HasRunningExecution() && done < total {
				report.Signals = append(report.Signals, taskboard.CardConsistency{
					CardID:    card.ID,
					CardTitle: card.Title,
					Field:     "dod",
					Problem:   "in_review but checklist not fully done (no running execution)",
					Suggested: "complete remaining DoD items or reject the card",
				})
			}
		}
	}
	report.Duration = e.service.now().Sub(started)
	return report, nil
}

func (e *TaskboardExecutor) reconcileWorkerDelivery(ctx context.Context, card taskboard.Card, execution taskboard.Execution, turns []TurnRecord) error {
	if len(turns) != 1 || turns[0].Status != "completed" || turns[0].Delivery == nil {
		return nil
	}
	worker := &taskboardWorkerTurn{e, card, execution}
	err := worker.linkDelivery(ctx, turns[0].Delivery.ID)
	if errors.Is(err, workcontext.ErrNotFound) || errors.Is(err, taskboard.ErrInvalidTransition) || errors.Is(err, taskboard.ErrCardNotFound) {
		return nil
	}
	return err
}

// isStalled reports whether a non-live running execution has made no progress
// past the stall threshold. It is conservative: an active turn, a retryable
// turn (waiting for a recover/retry nudge), or any recent turn activity means
// the run is NOT stalled — so a slow-but-alive task is never mis-flagged. A
// run that never produced a turn is measured from its start (ex.StartedAt).
func (e *TaskboardExecutor) isStalled(ex *taskboard.Execution, snapshot Snapshot) bool {
	return taskboardtelemetry.Stalled(ex.StartedAt, e.service.now(), reconcileStallThreshold, telemetrySnapshot(snapshot))
}

// executionSessionID resolves the observe-able session for an execution (the
// isolated execution session, falling back to the host session).
func executionSessionID(ex taskboard.Execution) string {
	if ex.SessionID != "" {
		return ex.SessionID
	}
	if ex.Host != nil {
		return ex.Host.SessionID
	}
	return ""
}

// executionSnapshot projects the session onto the reserved dispatch turn.
// Recovery reads the durable snapshot without opening or resuming the session.
func (e *TaskboardExecutor) executionSnapshot(ctx context.Context, card taskboard.Card, sessionID string, ex taskboard.Execution, checkAdmission bool) (snapshot Snapshot, unaccepted bool, err error) {
	if ex.Host == nil || ex.Host.TurnID == "" {
		snapshot, err := e.service.Snapshot(ctx, sessionID)
		return snapshot, false, err
	}
	turnID := ex.Host.TurnID
	var turn TurnRecord
	var running bool
	session, err := e.service.requireSessionFor(ctx, sessionID)
	if err == nil {
		session.mu.RLock()
		running = session.running
		if session.active != nil && session.active.id == turnID {
			snapshot.ActiveTurnID = turnID
			snapshot.ActivePhase = session.active.phase
		}
		session.mu.RUnlock()
		turn, _ = session.turnRecordByID(turnID)
	}
	// A live completion can be visible just before its checkpoint is saved.
	// Only a persisted completion may repair a missing ledger reference.
	if err != nil || (turn.Status == "completed" && ex.DeliveryID == "") || (checkAdmission && !running && turn.ID == "") {
		e.service.configMu.RLock()
		stored, err := e.service.readSessionForOpen(sessionID)
		e.service.configMu.RUnlock()
		if err != nil {
			return Snapshot{}, false, err
		}
		if stored.Manifest == nil {
			return Snapshot{}, false, newSessionNotFoundError(sessionID)
		}
		if owner, ok := memory.OwnerFromContext(ctx); ok {
			if _, err := resolveSessionMemoryOwner(sessionID, stored.Manifest, []memory.Owner{owner}); err != nil {
				return Snapshot{}, false, err
			}
		}
		turn = TurnRecord{}
		if index := turnRecordIndex(stored.Turns, turnID); index >= 0 {
			turn = stored.Turns[index]
		}
		if checkAdmission && !running && turn.ID == "" {
			unaccepted = e.dispatchNotAccepted(ctx, card, ex, session, stored)
		}
	}
	if turn.ID != "" {
		snapshot.Turns = []TurnRecord{turn}
	}
	return snapshot, unaccepted, nil
}

func (e *TaskboardExecutor) dispatchNotAccepted(ctx context.Context, card taskboard.Card, ex taskboard.Execution, session *sessionState, stored *sessionOpenSnapshot) bool {
	// A newer checkpoint may have outlived the original turn. In that case, its
	// absence from bounded history cannot prove the reservation was never accepted.
	if ex.Host.SessionID != ex.SessionID || stored.Manifest.SessionID != ex.SessionID ||
		stored.Manifest.UpdatedAt.IsZero() || !stored.Manifest.UpdatedAt.Before(ex.StartedAt) {
		return false
	}
	for _, event := range stored.Timeline {
		if event.TurnID == ex.Host.TurnID {
			return false
		}
	}
	store, err := e.service.WorkContexts()
	if err != nil {
		return false
	}
	scope, desktopID, err := store.DelegationBinding(ctx, card.ID)
	if err != nil || card.CreatedBy != workActor(scope) {
		return false
	}
	if owner, ok := memory.OwnerFromContext(ctx); ok && (owner.TenantID != scope.TenantID || owner.UserID != scope.OwnerID) {
		return false
	}
	role, err := store.SessionRole(ctx, scope, desktopID, ex.SessionID)
	if err != nil || role != "worker" {
		return false
	}
	// The original submit holds the resident session gate across reservation and
	// acceptance. Exclude any worker that is active or appeared during the read.
	e.service.mu.Lock()
	defer e.service.mu.Unlock()
	if e.service.sessions[ex.SessionID] != session || e.service.loading[ex.SessionID] != nil || e.service.deleting[ex.SessionID] {
		return false
	}
	if session != nil {
		session.mu.RLock()
		defer session.mu.RUnlock()
		return !session.running
	}
	return true
}

// Recover appends a message into the card's execution session to nudge a
// running/stalled task (break a thinking loop, apply new params, give a fresh
// instruction). Returns the session id delivered to. If the session is busy the
// message is queued and injected on the next drain window (SubmitAsync follow-up
// semantics), so recovery never blocks.
func (e *TaskboardExecutor) Recover(ctx context.Context, cardID, executionID, text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", fmt.Errorf("taskboard: recovery message is required")
	}
	card, err := e.ledger.GetCard(cardID)
	if err != nil {
		return "", err
	}
	ex, ok := findExecution(card, executionID)
	if !ok {
		return "", fmt.Errorf("taskboard: execution %s not found on card %s", executionID, cardID)
	}
	if ex.Host != nil && ex.Host.TurnID != "" {
		return "", fmt.Errorf("taskboard: this attempt is bound to its dispatch turn, so a recovery message cannot rebind it; abandon it (action=cancel) or resume the bound turn, then dispatch again")
	}
	sessionID := executionSessionID(ex)
	if sessionID == "" {
		return "", fmt.Errorf("taskboard: execution %s has no session to recover", executionID)
	}
	// Ensure the execution session is open (loads it after a restart).
	if _, err := e.service.OpenSession(ctx, e.executionLocator(card, ex)); err != nil {
		return "", fmt.Errorf("taskboard: reopen execution session: %w", err)
	}
	envelope := message.NewRuntimeEnvelope(message.SourceBackground, sessionID, taskboardRecoveryActor, text, e.service.now(), map[string]string{
		taskboardCardIDMetadataKey: card.ID,
		"taskboard_recovery":       "1",
		"taskboard_execution":      executionID,
	})
	if _, err := e.service.SubmitAsync(ctx, sessionID, envelope, SubmitOptions{QueueMode: QueueModeFollowUp}); err != nil {
		return "", fmt.Errorf("taskboard: submit recovery message to %s: %w", sessionID, err)
	}
	return sessionID, nil
}

// Retry replays the last retryable (errored/cancelled/interrupted) turn of the
// card's execution session. Returns the new turn id. Used when a model-level
// failure (e.g. empty provider response) is retryable after adjusting the
// threshold or prompt.
func (e *TaskboardExecutor) Retry(ctx context.Context, cardID, executionID string) (string, error) {
	card, err := e.ledger.GetCard(cardID)
	if err != nil {
		return "", err
	}
	ex, ok := findExecution(card, executionID)
	if !ok {
		return "", fmt.Errorf("taskboard: execution %s not found on card %s", executionID, cardID)
	}
	if ex.Host != nil && ex.Host.TurnID != "" {
		return "", fmt.Errorf("taskboard: this attempt is bound to its dispatch turn, so it cannot be retried in place; abandon it (action=cancel) and dispatch card %s again for a fresh attempt", cardID)
	}
	sessionID := executionSessionID(ex)
	if sessionID == "" {
		return "", fmt.Errorf("taskboard: execution %s has no session to retry", executionID)
	}
	if _, err := e.service.OpenSession(ctx, e.executionLocator(card, ex)); err != nil {
		return "", fmt.Errorf("taskboard: reopen execution session: %w", err)
	}
	snapshot, err := e.service.Snapshot(ctx, sessionID)
	if err != nil {
		return "", fmt.Errorf("taskboard: read execution session: %w", err)
	}
	lastTurnID := taskboardtelemetry.RetryableTurnID(turnsForTelemetry(snapshot.Turns))
	if lastTurnID == "" {
		return "", fmt.Errorf("taskboard: execution %s has no retryable turn", executionID)
	}
	result, err := e.service.RetryTurnAsync(ctx, sessionID, lastTurnID)
	if err != nil {
		return "", fmt.Errorf("taskboard: retry turn %s: %w", lastTurnID, err)
	}
	return result.TurnID, nil
}

// Abandon closes ONE execution that can no longer make progress and releases the
// card, so a card whose provider/runtime died does not have to be replaced by a
// hand-made continuation card. It is the exit the board was missing: previously
// recover/retry refused any bound attempt, the executor's cancel path was only
// reachable over HTTP, and move() had no in_progress -> todo transition, so the
// only remaining action was `update blocked=true`.
//
// The safety fence is the whole point: abandoning is allowed only after this
// executor CONFIRMS the attempt is not live, i.e. its session has no running turn
// and no resumed active turn. An attempt waiting on an approval is resumable, not
// dead, so it is refused too (approve/deny it in the session instead). A live or
// unknown attempt is never recycled from under itself.
func (e *TaskboardExecutor) Abandon(ctx context.Context, cardID, executionID, reason string) (taskboard.Card, error) {
	card, err := e.ledger.GetCard(cardID)
	if err != nil {
		return taskboard.Card{}, err
	}
	ex, ok := findExecution(card, executionID)
	if !ok {
		return taskboard.Card{}, fmt.Errorf("taskboard: execution %s not found on card %s", executionID, cardID)
	}
	live, obs, err := e.executionLiveness(ctx, card, ex)
	if err != nil {
		return taskboard.Card{}, fmt.Errorf("taskboard: cannot confirm execution %s is inactive, so it is not abandoned: %w", executionID, err)
	}
	if live {
		return taskboard.Card{}, fmt.Errorf("taskboard: execution %s is still running; stop the live turn first (board cancel button) or use recover/retry", executionID)
	}
	if obs.Stage == taskboard.StageWaitingApproval {
		return taskboard.Card{}, fmt.Errorf("taskboard: execution %s is waiting for an approval and can still be resumed; approve or deny it in the execution session instead of abandoning it", executionID)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "Execution abandoned: it can no longer make progress."
		if obs.LastError != "" {
			reason += " Last error: " + obs.LastError
		}
	}
	return e.ledger.AbandonExecution(cardID, executionID, reason)
}

// executionLiveness reports whether an execution's attempt can still progress,
// plus its last observation. A session that cannot be read cannot be running a
// turn, so it is reported as not live (same convention as Observe).
func (e *TaskboardExecutor) executionLiveness(ctx context.Context, card taskboard.Card, ex taskboard.Execution) (bool, taskboard.ExecutionObservation, error) {
	sessionID := executionSessionID(ex)
	if sessionID == "" {
		return false, taskboard.ExecutionObservation{}, nil
	}
	snapshot, _, err := e.executionSnapshot(ctx, card, sessionID, ex, false)
	if err != nil {
		return false, taskboard.ExecutionObservation{}, err
	}
	obs, live := observeFromSnapshot(snapshot)
	return live, obs, nil
}

// observeFromSnapshot derives the observability snapshot (stage / error / last
// tool) and whether the run is still live from a session snapshot.
func observeFromSnapshot(snapshot Snapshot) (taskboard.ExecutionObservation, bool) {
	return taskboardtelemetry.Observe(telemetrySnapshot(snapshot))
}

// findExecution locates the execution record by id on a card.
func findExecution(card taskboard.Card, executionID string) (taskboard.Execution, bool) {
	for _, ex := range card.Executions {
		if ex.ID == executionID {
			return ex, true
		}
	}
	return taskboard.Execution{}, false
}

func telemetrySnapshot(snapshot Snapshot) taskboardtelemetry.Snapshot {
	blocked := snapshot.ActivePermissionBlocker
	pendingID := ""
	if blocked != nil {
		pendingID = blocked.RequestID
	}
	return taskboardtelemetry.Snapshot{
		Running:           snapshot.Running,
		ActiveTurnID:      snapshot.ActiveTurnID,
		ActivePhase:       snapshot.ActivePhase,
		PendingApprovalID: pendingID,
		PendingApprovals:  len(snapshot.PendingPermissions),
		Turns:             turnsForTelemetry(snapshot.Turns),
	}
}

func turnsForTelemetry(turns []TurnRecord) []taskboardtelemetry.TurnObservation {
	out := make([]taskboardtelemetry.TurnObservation, 0, len(turns))
	for _, turn := range turns {
		deliveryID := ""
		if turn.Delivery != nil {
			deliveryID = turn.Delivery.ID
		}
		out = append(out, taskboardtelemetry.TurnObservation{
			ID:             turn.ID,
			Status:         turn.Status,
			CanRetry:       turn.CanRetry,
			LastToolName:   turn.LastToolName,
			Error:          turn.Error,
			UpdatedAt:      turn.UpdatedAt,
			PendingRequest: turn.PendingRequestID,
			DeliveryID:     deliveryID,
		})
	}
	return out
}

// executionLocator reconstructs the session locator for a card's execution, so
// an execution session can be reopened (loads from disk) to observe/recover it
// after a restart.
func (e *TaskboardExecutor) executionLocator(card taskboard.Card, ex taskboard.Execution) SessionLocator {
	channel := taskboardSessionChannel
	key := "card-" + card.ID
	metadata := map[string]string{}
	if ex.Host != nil {
		if strings.TrimSpace(ex.Host.Channel) != "" {
			channel = ex.Host.Channel
		}
		if strings.TrimSpace(ex.Host.Key) != "" {
			key = ex.Host.Key
		}
		if strings.TrimSpace(ex.Host.ProjectDir) != "" {
			metadata[sessionProjectDirMetadataKey] = ex.Host.ProjectDir
		}
	}
	return SessionLocator{Channel: channel, Key: key, Metadata: metadata}
}
