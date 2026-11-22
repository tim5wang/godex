package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/workerruntime"
)

type localGoDexWorkerRuntime struct {
	agent *Agent
}

func (r localGoDexWorkerRuntime) Dispatch(ctx context.Context, req workerruntime.JobRequest) (workerruntime.JobHandle, error) {
	a := r.agent
	if a == nil || a.subagentJobs == nil {
		return workerruntime.JobHandle{}, fmt.Errorf("local worker runtime unavailable")
	}
	req = req.Clone()
	if req.Capabilities.InputOnly && ctx.Err() != nil {
		return workerruntime.JobHandle{}, ctx.Err()
	}
	if err := validateLocalWorkerID(req.WorkerID); err != nil {
		return workerruntime.JobHandle{}, err
	}
	start := subagentStartOptionsFromWorkerRequest(req, a.subagentMaxConcurrentJobs())
	if err := a.validateWorkerCapabilities(&start); err != nil {
		return workerruntime.JobHandle{}, err
	}
	start.WorkerID = localGoDexWorkerID
	job, created, err := a.subagentJobs.StartOrGetWithOptions(start)
	if err != nil {
		return workerruntime.JobHandle{}, err
	}
	target := subagentEventTargetFromContext(ctx)
	a.subagentJobs.RegisterTarget(job.ID, target)
	target.emitIdentity(job)
	if !created {
		if job.InputOnly {
			return workerHandleFromSubagentJob(job), nil
		}
		switch job.Status {
		case subagentStatusInterrupted, subagentStatusCanceled:
			job, err = a.subagentJobs.ResumeWithLimit(job.ID, a.subagentMaxConcurrentJobs())
			if err != nil {
				current, getErr := a.subagentJobs.Get(job.ID)
				if getErr == nil && (current.Status == subagentStatusRunning || current.Status == subagentStatusPending) {
					return workerHandleFromSubagentJob(current), nil
				}
				return workerruntime.JobHandle{}, err
			}
			a.subagentJobs.RegisterTarget(job.ID, target)
			if job.Status == subagentStatusPending {
				target.emit(job, "pending", "Subagent job queued for resume.", "", "", "", "")
				return workerHandleFromSubagentJob(job), nil
			}
			target.emit(job, "resumed", "Subagent job resumed.", "", "", "", "")
			if err := a.ensureSubagentWorkspace(job); err != nil {
				finished, _ := a.subagentJobs.Finish(job.ID, subagentStatusError, "", err.Error())
				target.emit(finished, string(subagentStatusError), "Subagent isolated workspace is unavailable.", "", "", err.Error(), "")
				a.startPendingSubagents(target.sink)
				return workerruntime.JobHandle{}, err
			}
			a.runSubagentJobAsync(job.ID, target)
			return workerHandleFromSubagentJob(job), nil
		default:
			return workerHandleFromSubagentJob(job), nil
		}
	}
	if job.Status == subagentStatusPending {
		target.emit(job, "pending", "Subagent job queued.", "", "", "", "")
		return workerHandleFromSubagentJob(job), nil
	}
	target.emit(job, "started", "Subagent job started.", "", "", "", "")
	jobID := job.ID
	job, err = a.prepareSubagentWorkspace(job)
	if err != nil {
		finished, _ := a.subagentJobs.Finish(jobID, subagentStatusError, "", err.Error())
		target.emit(finished, string(subagentStatusError), "Subagent workspace preparation failed.", "", "", err.Error(), "")
		a.startPendingSubagents(target.sink)
		return workerruntime.JobHandle{}, err
	}
	target.emit(job, "worktree_prepared", "Subagent isolated workspace prepared.", "", "", "", "")
	a.runSubagentJobAsync(job.ID, target)
	return workerHandleFromSubagentJob(job), nil
}

func (a *Agent) validateWorkerCapabilities(start *subagentStartOptions) error {
	if start.InputOnly {
		if start.SessionID == "" || start.ParentTurnID == "" || start.IdempotencyKey == "" ||
			len(start.ToolNames)+len(start.RequiredTools)+len(start.RequiredBundles)+len(start.WriteScope)+
				len(start.ToolPolicy)+len(start.DefaultBundles)+len(start.BundleOverrides)+len(start.PreviewJobIDs) != 0 || start.SandboxID != "" {
			return fmt.Errorf("input-only worker requires a session turn, idempotency key, and no tool or workspace grants")
		}
		start.MaxTurns = 1
		if start.JobTimeoutMS <= 0 || start.JobTimeoutMS > 30000 {
			start.JobTimeoutMS = 30000
		}
		return nil
	}
	if err := a.validateSubagentRequiredCapabilities(start.RequiredBundles, start.RequiredTools, start.WriteScope); err != nil {
		return err
	}
	start.ToolNames = appendRequiredSubagentTools(start.ToolNames, start.RequiredBundles, start.RequiredTools, start.WriteScope)
	start.ToolNames = narrowSubagentWriteTools(start.ToolNames, start.WriteScope)
	return a.validateSubagentToolInheritance(start.ToolNames)
}

func (r localGoDexWorkerRuntime) Resume(ctx context.Context, ref workerruntime.JobRef) (workerruntime.JobHandle, error) {
	a := r.agent
	if a == nil || a.subagentJobs == nil {
		return workerruntime.JobHandle{}, fmt.Errorf("local worker runtime unavailable")
	}
	if err := validateLocalWorkerID(ref.WorkerID); err != nil {
		return workerruntime.JobHandle{}, err
	}
	job, err := a.subagentJobs.ResumeWithLimit(ref.JobID, a.subagentMaxConcurrentJobs())
	if err != nil {
		return workerruntime.JobHandle{}, err
	}
	target := subagentEventTargetFromContext(ctx)
	a.subagentJobs.RegisterTarget(job.ID, target)
	if job.Status == subagentStatusPending {
		target.emit(job, "pending", "Subagent job queued for resume.", "", "", "", "")
		return workerHandleFromSubagentJob(job), nil
	}
	target.emit(job, "resumed", "Subagent job resumed.", "", "", "", "")
	if err := a.ensureSubagentWorkspace(job); err != nil {
		finished, _ := a.subagentJobs.Finish(job.ID, subagentStatusError, "", err.Error())
		target.emit(finished, string(subagentStatusError), "Subagent isolated workspace is unavailable.", "", "", err.Error(), "")
		a.startPendingSubagents(target.sink)
		return workerruntime.JobHandle{}, err
	}
	a.runSubagentJobAsync(job.ID, target)
	return workerHandleFromSubagentJob(job), nil
}

func (r localGoDexWorkerRuntime) Cancel(ctx context.Context, ref workerruntime.JobRef) (workerruntime.JobHandle, error) {
	a := r.agent
	if a == nil || a.subagentJobs == nil {
		return workerruntime.JobHandle{}, fmt.Errorf("local worker runtime unavailable")
	}
	if err := validateLocalWorkerID(ref.WorkerID); err != nil {
		return workerruntime.JobHandle{}, err
	}
	if ref.SessionID != "" {
		if _, err := a.getDurableSubagentForSession(ref.SessionID, ref.JobID); err != nil {
			return workerruntime.JobHandle{}, err
		}
	}
	job, err := a.subagentJobs.Cancel(ref.JobID)
	if err != nil {
		return workerruntime.JobHandle{}, err
	}
	subagentEventTargetFromContext(ctx).emit(job, "canceled", "Subagent job canceled.", "", "", job.Error, "")
	return workerHandleFromSubagentJob(job), nil
}

func (r localGoDexWorkerRuntime) Review(ctx context.Context, req workerruntime.ReviewRequest) (workerruntime.ReviewResult, error) {
	_ = ctx
	a := r.agent
	if a == nil || a.subagentJobs == nil {
		return workerruntime.ReviewResult{}, fmt.Errorf("local worker runtime unavailable")
	}
	if err := validateLocalWorkerID(req.WorkerID); err != nil {
		return workerruntime.ReviewResult{}, err
	}
	review, err := a.reviewDurableSubagentDirect(req.JobID)
	if err != nil {
		return workerruntime.ReviewResult{}, err
	}
	return workerReviewFromSubagentReview(review), nil
}

func (r localGoDexWorkerRuntime) Merge(ctx context.Context, req workerruntime.MergeRequest) (workerruntime.MergeResult, error) {
	a := r.agent
	if a == nil || a.subagentJobs == nil {
		return workerruntime.MergeResult{}, fmt.Errorf("local worker runtime unavailable")
	}
	if err := validateLocalWorkerID(req.WorkerID); err != nil {
		return workerruntime.MergeResult{}, err
	}
	result, err := a.mergeDurableSubagentDirect(ctx, req.JobID)
	if err != nil {
		return workerruntime.MergeResult{}, err
	}
	return workerMergeFromSubagentMerge(result), nil
}

func validateLocalWorkerID(workerID string) error {
	workerID = strings.TrimSpace(workerID)
	if workerID != "" && workerID != localGoDexWorkerID {
		return fmt.Errorf("unsupported worker %q", workerID)
	}
	return nil
}
