package agent

import (
	"context"
	"errors"

	"github.com/tim5wang/godex/internal/workerruntime"
)

func (a *Agent) WorkerRuntime() workerruntime.Runtime {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.workerRuntime == nil {
		a.workerRuntime = localGoDexWorkerRuntime{agent: a}
	}
	return a.workerRuntime
}

// WaitForWorker returns a saved outcome or an approval pause for a job in the
// specified session. The caller controls cancellation and its deadline.
func (a *Agent) WaitForWorker(ctx context.Context, ref workerruntime.JobRef) (workerruntime.JobHandle, error) {
	if a == nil || a.subagentJobs == nil || ref.SessionID == "" {
		return workerruntime.JobHandle{}, ErrDurableSubagentNotFound
	}
	job, err := a.waitForDurableWorker(ctx, ref)
	return workerHandleFromSubagentJob(job), err
}

func (a *Agent) waitForDurableWorker(ctx context.Context, ref workerruntime.JobRef) (*subagentJob, error) {
	updates, unsubscribe := a.subagentJobs.Watch()
	defer unsubscribe()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		job, err := a.subagentJobs.Get(ref.JobID)
		if err != nil {
			return nil, err
		}
		if ref.SessionID != "" && !subagentJobMatchesSession(job, ref.SessionID) {
			return nil, ErrDurableSubagentNotFound
		}
		if subagentStatusTerminal(job.Status) || job.Status == subagentStatusPendingApproval {
			return job, nil
		}
		select {
		case <-ctx.Done():
		case <-updates:
		}
	}
}

// CancelInputOnlyWorkers stops jobs admitted for one role and turn.
func (a *Agent) CancelInputOnlyWorkers(ctx context.Context, sessionID, turnID, roleID string) error {
	if a == nil || a.subagentJobs == nil || sessionID == "" || turnID == "" || roleID == "" {
		return nil
	}
	var result error
	for _, job := range a.subagentJobs.List() {
		if job.InputOnly && job.SessionID == sessionID && job.ParentTurnID == turnID && job.RoleID == roleID && !subagentStatusTerminal(job.Status) {
			_, err := a.WorkerRuntime().Cancel(ctx, workerruntime.JobRef{JobID: job.ID, SessionID: sessionID, WorkerID: job.WorkerID})
			result = errors.Join(result, err)
		}
	}
	return result
}
