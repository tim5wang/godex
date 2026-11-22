package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/packages"
	"github.com/tim5wang/godex/internal/platform/tooling"
	"github.com/tim5wang/godex/internal/toolruntime"
	"github.com/tim5wang/godex/internal/tools"
)

const (
	subagentCapabilityControl = "task_capabilities"
	subagentReadAction        = "read_file"
	subagentReadCallLimit     = 4
)

type subagentTaskScope struct {
	handler *toolruntime.ToolHandler
	scope   *toolruntime.TaskCapabilities
	store   *subagentJobStore
	job     *subagentJob
}

func (a *Agent) openSubagentTaskScope(job *subagentJob) (*subagentTaskScope, error) {
	deferred := slices.Contains(job.ToolPolicy, packages.DeferReadFileToolPolicy)
	if (!deferred && !job.taskActionRevoked(subagentReadAction)) || !subagentJobAllowsTool(job.ToolNames, subagentReadAction) {
		return nil, nil
	}
	if strings.TrimSpace(job.WorktreeDir) == "" {
		return nil, fmt.Errorf("deferred file reads require the job workspace")
	}
	task := &subagentTaskScope{handler: toolruntime.NewToolHandler(), store: a.subagentJobs, job: job}
	authorized := func(ctx context.Context) bool {
		return a.subagentParentToolActive(subagentReadAction) && task.authorized(ctx)
	}
	read := tools.NewTypedTool(tools.SpecFromDefinition(tooling.ReadFileDefinition(), nil),
		func(ctx context.Context, input map[string]any) (toolruntime.ToolResult, error) {
			if !authorized(ctx) {
				return toolruntime.ToolResult{}, fmt.Errorf("subagent job %s cannot start a file read", job.ID)
			}
			result, err := a.executeSubagentToolForJob(ctx, subagentReadAction, input, job)
			return toolruntime.ToolResult{Text: result.Output}, err
		})
	task.handler.Register(read)
	task.scope = task.handler.NewReadOnlyTaskCapabilities("job://"+job.ID, "job-workspace-read/v1", "job_tool_policy",
		subagentReadCallLimit, []string{subagentReadAction}, authorized)
	if previous := job.TaskCapabilities; previous != nil && !task.scope.Resume(*previous) {
		return nil, fmt.Errorf("cannot resume task capabilities for subagent job %s", job.ID)
	}
	task.scope.SetCheckpoint(task.checkpoint)
	if err := task.checkpoint(); err != nil {
		return nil, err
	}
	return task, nil
}

func (t *subagentTaskScope) authorized(ctx context.Context) bool {
	usage, _ := conversation.UsageContextFromContext(ctx)
	if ctx.Err() != nil || usage.JobID != t.job.ID || usage.SessionID != t.job.SessionID || usage.TurnID != "" {
		return false
	}
	t.store.mu.Lock()
	defer t.store.mu.Unlock()
	job := t.store.jobs[t.job.ID]
	return sameSubagentTaskAttempt(job, t.job) && job.Status == subagentStatusRunning &&
		!job.taskActionRevoked(subagentReadAction) &&
		job.WorktreeDir == t.job.WorktreeDir && slices.Contains(job.ToolPolicy, packages.DeferReadFileToolPolicy) &&
		subagentJobAllowsTool(job.ToolNames, subagentReadAction)
}

func (t *subagentTaskScope) handles(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	return name == subagentReadAction || name == subagentCapabilityControl
}

func (t *subagentTaskScope) schemas(ctx context.Context, active []protocol.ToolSchema) []protocol.ToolSchema {
	if t == nil {
		return active
	}
	active = slices.DeleteFunc(active, func(schema protocol.ToolSchema) bool {
		return t.handles(schema.Name)
	})
	return append(active, t.handler.TaskCapabilitySchemas(ctx)...)
}

func (t *subagentTaskScope) close(err error) error {
	var pending tools.ErrPermissionPending
	if errors.As(err, &pending) {
		t.scope.Pause(pending)
	} else {
		t.scope.Release()
	}
	return t.checkpoint()
}

func (t *subagentTaskScope) checkpoint() error {
	summary := t.scope.Snapshot()
	t.store.mu.Lock()
	defer t.store.mu.Unlock()
	job := t.store.jobs[t.job.ID]
	if !sameSubagentTaskAttempt(job, t.job) {
		return fmt.Errorf("subagent job %s changed attempt before its capability checkpoint", t.job.ID)
	}
	if job.Status != subagentStatusRunning {
		if job.Status == subagentStatusCanceled && summary.State != "open" {
			return nil
		}
		return fmt.Errorf("subagent job %s is %s", job.ID, job.Status)
	}
	previous := job.TaskCapabilities
	if previous != nil {
		for _, action := range previous.RevokedActions {
			summary.RevokeAction(action)
		}
	}
	job.TaskCapabilities = &summary
	if err := t.store.saveSummaryLocked(job); err != nil {
		job.TaskCapabilities = previous
		return fmt.Errorf("save subagent job %s capabilities: %w", job.ID, err)
	}
	return nil
}

func (job *subagentJob) taskActionRevoked(action string) bool {
	return job.TaskCapabilities != nil && slices.Contains(job.TaskCapabilities.RevokedActions, action)
}

// RevokeSubagentTaskAction removes one scoped action for this Job, including
// future attempts using the same durable ID.
func (a *Agent) RevokeSubagentTaskAction(sessionID, jobID, action string) (DurableSubagentJobView, error) {
	job, err := a.subagentJobs.revokeTaskAction(strings.TrimSpace(sessionID), strings.TrimSpace(jobID), strings.TrimSpace(action))
	if err != nil {
		return DurableSubagentJobView{}, err
	}
	return durableSubagentJobView(job), nil
}

func (s *subagentJobStore) revokeTaskAction(sessionID, jobID, action string) (*subagentJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.jobs[jobID]
	if sessionID == "" || !subagentJobMatchesSession(job, sessionID) {
		return nil, fmt.Errorf("%w: %s", ErrDurableSubagentNotFound, jobID)
	}
	previous := job.TaskCapabilities
	if previous == nil {
		return nil, fmt.Errorf("%w: action %q in job %s", ErrDurableSubagentNotFound, action, jobID)
	}
	summary := previous.Clone()
	if !summary.RevokeAction(action) {
		return nil, fmt.Errorf("%w: action %q in job %s", ErrDurableSubagentNotFound, action, jobID)
	}
	job.TaskCapabilities = &summary
	if err := s.saveSummaryLocked(job); err != nil {
		job.TaskCapabilities = previous
		return nil, fmt.Errorf("save subagent job %s capabilities: %w", jobID, err)
	}
	s.notifyWatchersLocked()
	return cloneSubagentJob(job), nil
}

func sameSubagentTaskAttempt(current, attempt *subagentJob) bool {
	return current != nil && current.SessionID == attempt.SessionID && current.StartedAt.Equal(attempt.StartedAt) &&
		current.LeaseToken == attempt.LeaseToken
}

func closeStoredSubagentTaskCapabilities(summary *toolruntime.TaskCapabilitySummary, state string) {
	if summary == nil || summary.State != "open" {
		return
	}
	summary.State = state
	summary.Active = nil
	for i := range summary.Receipts {
		if summary.Receipts[i].Status == "started" {
			summary.Receipts[i].Status = "unknown"
		}
	}
}
