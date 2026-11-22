package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/packages"
	"github.com/tim5wang/godex/internal/domain/automation"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/toolruntime"
	"github.com/tim5wang/godex/internal/tools"
	"github.com/tim5wang/godex/internal/workerruntime"
)

func TestSubagentTaskCapabilitiesDiscoverReadAndRelease(t *testing.T) {
	a := newTestAgent(t, 4096)
	a.RegisterTools()
	if err := os.WriteFile(filepath.Join(a.cfg.WorkspaceDir, "evidence.txt"), []byte("job workspace evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls int
	a.client = subagentTaskCaller(func(_ context.Context, req protocol.Request) (*protocol.Response, error) {
		calls++
		switch calls {
		case 1:
			checkSubagentTaskSchemas(t, req, "bash", subagentCapabilityControl)
			return subagentTaskCall("guessed", subagentReadAction, map[string]any{"path": "evidence.txt"}), nil
		case 2:
			checkSubagentTaskResult(t, req, "guessed", "needs selection")
			return subagentTaskCall("list", subagentCapabilityControl, map[string]any{"action": "list"}), nil
		case 3:
			checkSubagentTaskResult(t, req, "list", `"name":"read_file"`)
			return subagentTaskCall("choose", subagentCapabilityControl, map[string]any{"action": "select", "name": subagentReadAction}), nil
		case 4:
			checkSubagentTaskSchemas(t, req, "bash", subagentCapabilityControl, subagentReadAction)
			return subagentTaskCall("read", subagentReadAction, map[string]any{"path": "evidence.txt"}), nil
		case 5:
			checkSubagentTaskResult(t, req, "read", "job workspace evidence")
			return subagentTaskCall("outside", subagentReadAction, map[string]any{"path": filepath.Join(a.cfg.WorkspaceDir, "evidence.txt")}), nil
		case 6:
			checkSubagentTaskResult(t, req, "outside", "outside workspace")
			return subagentTaskCall("release", subagentCapabilityControl, map[string]any{"action": "release", "name": subagentReadAction}), nil
		case 7:
			checkSubagentTaskSchemas(t, req, "bash", subagentCapabilityControl)
			return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("reviewed evidence")}}, nil
		default:
			return nil, fmt.Errorf("unexpected request %d", calls)
		}
	})
	handle, err := a.WorkerRuntime().Dispatch(t.Context(), workerruntime.JobRequest{
		SessionID: "session-file-review", ParentTurnID: "turn-file-review",
		AgentType: "Explore", Prompt: "Summarize the evidence in this project.",
		Capabilities: workerruntime.CapabilitySet{
			ToolNames:  []string{"bash", subagentReadAction},
			ToolPolicy: []string{packages.DeferReadFileToolPolicy},
			WriteScope: []string{"notes"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	job := waitForSubagentStatus(t, a.subagentJobs, handle.JobID, subagentStatusCompleted)
	if job.WorktreeDir == a.cfg.WorkspaceDir {
		t.Fatal("fixture expected an isolated job workspace")
	}
	summary := durableSubagentJobView(job).TaskCapabilities
	if summary == nil || summary.Resource != "job://"+job.ID || summary.CallsStarted != 2 ||
		summary.State != "released" || len(summary.Active) != 0 ||
		!slices.Equal(summary.Receipts, []toolruntime.TaskCapabilityReceipt{
			{Action: subagentReadAction, Status: "completed", CallUnits: 1},
			{Action: subagentReadAction, Status: "failed", CallUnits: 1},
		}) {
		t.Fatalf("job capability summary = %+v", summary)
	}
}

func TestSubagentTaskCapabilitiesResumeCheckpointedBudget(t *testing.T) {
	a := newTestAgent(t, 4096)
	job := prepareSubagentTaskFixture(t, a)
	task, err := a.openSubagentTaskScope(job)
	if err != nil {
		t.Fatal(err)
	}
	// Persist the last admission as a started receipt, as if the process
	// stopped after writing the debit and before recording the result.
	ctx := subagentTaskTestContext(t.Context(), task, job.ID)
	if _, err := task.handler.Handle(ctx, subagentCapabilityControl, map[string]any{"action": "select", "name": subagentReadAction}); err != nil {
		t.Fatal(err)
	}
	task.handler.TaskCapabilitySchemas(ctx)
	task.scope.SetCheckpoint(func() error {
		if err := task.checkpoint(); err != nil {
			return err
		}
		if task.scope.Snapshot().CallsStarted == subagentReadCallLimit-1 {
			return fmt.Errorf("stop after admission checkpoint")
		}
		return nil
	})
	for i := 0; i < subagentReadCallLimit-1; i++ {
		_, err := task.handler.Handle(ctx, subagentReadAction, map[string]any{"path": "evidence.txt"})
		if (i == subagentReadCallLimit-2) != (err != nil) {
			t.Fatalf("read %d checkpoint: %v", i, err)
		}
	}
	reloaded := newSubagentJobStore(a.subagentJobs.dir)
	stored, err := reloaded.Get(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	summary := stored.TaskCapabilities
	if stored.Status != subagentStatusInterrupted || summary == nil || summary.State != "interrupted" ||
		summary.CallsStarted != subagentReadCallLimit-1 || len(summary.Active) != 0 ||
		len(summary.Receipts) != subagentReadCallLimit-1 ||
		summary.Receipts[len(summary.Receipts)-1].Status != "unknown" {
		t.Fatalf("interrupted job = %s, capabilities = %+v", stored.Status, summary)
	}

	a.subagentJobs = reloaded
	var calls int
	a.client = subagentTaskCaller(func(_ context.Context, req protocol.Request) (*protocol.Response, error) {
		calls++
		switch calls {
		case 1:
			checkSubagentTaskSchemas(t, req, subagentCapabilityControl)
			return subagentTaskCall("select-again", subagentCapabilityControl, map[string]any{"action": "select", "name": subagentReadAction}), nil
		case 2:
			checkSubagentTaskSchemas(t, req, subagentCapabilityControl, subagentReadAction)
			return subagentTaskCall("last-read", subagentReadAction, map[string]any{"path": "evidence.txt"}), nil
		case 3:
			checkSubagentTaskResult(t, req, "last-read", "job workspace evidence")
			checkSubagentTaskSchemas(t, req, subagentCapabilityControl)
			return subagentTaskCall("over-budget", subagentReadAction, map[string]any{"path": "evidence.txt"}), nil
		case 4:
			checkSubagentTaskResult(t, req, "over-budget", "call limit reached")
			return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("resumed with remaining budget")}}, nil
		default:
			return nil, fmt.Errorf("unexpected request %d", calls)
		}
	})
	if _, err := a.WorkerRuntime().Resume(t.Context(), workerruntime.JobRef{JobID: job.ID}); err != nil {
		t.Fatal(err)
	}
	finished := waitForSubagentStatus(t, reloaded, job.ID, subagentStatusCompleted)
	actual := finished.TaskCapabilities
	if actual == nil || actual.CallsStarted != subagentReadCallLimit || len(actual.Receipts) != subagentReadCallLimit ||
		!slices.Equal(actual.Receipts[:subagentReadCallLimit-1], summary.Receipts) {
		t.Fatalf("resumed job capability summary = %+v", actual)
	}
}

func TestSubagentTaskCapabilitiesRetainApprovalPause(t *testing.T) {
	a := newTestAgent(t, 4096)
	a.RegisterTools()
	const sessionID = "session-job-approval"
	a.client = subagentTaskCaller(func(_ context.Context, _ protocol.Request) (*protocol.Response, error) {
		return subagentTaskCall("protected-shell", "bash", map[string]any{"command": "command -v sh"}), nil
	})
	handle, err := a.WorkerRuntime().Dispatch(t.Context(), workerruntime.JobRequest{
		SessionID: sessionID, AgentType: "general-purpose", Prompt: "Check whether the shell is available.",
		RuntimeContext: automation.SessionContext{SessionID: sessionID, Source: string(message.SourceWeb), Sender: "user"},
		Capabilities: workerruntime.CapabilitySet{
			ToolNames:  []string{"bash", subagentReadAction},
			ToolPolicy: []string{packages.DeferReadFileToolPolicy},
			WriteScope: []string{"notes"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	pending := waitForSubagentStatus(t, a.subagentJobs, handle.JobID, subagentStatusPendingApproval)
	if err := a.bgWork.wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	requests := a.PendingPermissions(sessionID)
	if len(requests) != 1 {
		t.Fatalf("pending requests = %+v", requests)
	}
	wait := toolruntime.TaskCapabilityApprovalWait{Tool: "bash", Action: "exec", RequestID: requests[0].ID}
	summary := pending.TaskCapabilities
	if summary == nil || summary.State != "waiting_approval" || summary.LastApprovalWait != wait ||
		summary.CallsStarted != 0 || len(summary.Receipts) != 0 {
		t.Fatalf("pending job capabilities = %+v", summary)
	}
	reloaded := newSubagentJobStore(a.subagentJobs.dir)
	stored, err := reloaded.Get(handle.JobID)
	if err != nil || stored.Status != subagentStatusInterrupted || stored.TaskCapabilities == nil ||
		stored.TaskCapabilities.LastApprovalWait != wait {
		t.Fatalf("reloaded job = %+v, %v", stored, err)
	}
	if _, err := a.ApprovePendingPermission(sessionID, wait.RequestID, tools.PermissionGrantOnce); err != nil {
		t.Fatal(err)
	}
	a.subagentJobs = reloaded
	a.client = subagentTaskCaller(func(_ context.Context, _ protocol.Request) (*protocol.Response, error) {
		return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("Continuing with the transcript.")}}, nil
	})
	if _, err := a.ResumeDurableSubagentViewWithContext(t.Context(), sessionID, handle.JobID); err != nil {
		t.Fatal(err)
	}
	finished := waitForSubagentStatus(t, reloaded, handle.JobID, subagentStatusCompleted)
	summary = finished.TaskCapabilities
	if summary == nil || summary.State != "released" || summary.LastApprovalWait != wait ||
		summary.CallsStarted != 0 || len(summary.Receipts) != 0 {
		t.Fatalf("resumed job capabilities = %+v", summary)
	}
}

func TestSubagentTaskCapabilitiesDenyWrongOrCanceledJob(t *testing.T) {
	a := newTestAgent(t, 4096)
	job := prepareSubagentTaskFixture(t, a)
	task, err := a.openSubagentTaskScope(job)
	if err != nil {
		t.Fatal(err)
	}
	other := subagentTaskTestContext(t.Context(), task, "another-job")
	if schemas := task.handler.TaskCapabilitySchemas(other); len(schemas) != 0 {
		t.Fatalf("wrong Job received schemas: %+v", schemas)
	}
	ctx := subagentTaskTestContext(t.Context(), task, job.ID)
	if _, err := task.handler.Handle(ctx, subagentCapabilityControl, map[string]any{"action": "select", "name": subagentReadAction}); err != nil {
		t.Fatal(err)
	}
	task.handler.TaskCapabilitySchemas(ctx)
	execute, err := task.handler.PrepareResult(ctx, subagentReadAction, map[string]any{"path": "evidence.txt"})
	if err != nil {
		t.Fatal(err)
	}
	a.toolHandler.SetActiveToolsExact()
	if schemas := task.handler.TaskCapabilitySchemas(ctx); len(schemas) != 0 {
		t.Fatalf("inactive parent read exposed Job schemas: %+v", schemas)
	}
	if _, err := execute(ctx); err == nil {
		t.Fatal("prepared read survived parent tool deactivation")
	}
	a.toolHandler.SetActiveToolsExact(subagentReadAction)
	execute, err = task.handler.PrepareResult(ctx, subagentReadAction, map[string]any{"path": "evidence.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.WorkerRuntime().Cancel(t.Context(), workerruntime.JobRef{JobID: job.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := execute(ctx); err == nil || task.scope.Snapshot().CallsStarted != 0 {
		t.Fatalf("prepared call after cancellation: %v, summary=%+v", err, task.scope.Snapshot())
	}
	canceled, err := a.subagentJobs.Get(job.ID)
	if err != nil || canceled.TaskCapabilities == nil || canceled.TaskCapabilities.State != "canceled" {
		t.Fatalf("canceled job summary = %+v, %v", canceled, err)
	}
}

func TestSubagentTaskCapabilitiesRevocationSurvivesCheckpointAndResume(t *testing.T) {
	a := newTestAgent(t, 4096)
	job := prepareSubagentTaskFixture(t, a)
	task, err := a.openSubagentTaskScope(job)
	if err != nil {
		t.Fatal(err)
	}
	ctx := subagentTaskTestContext(t.Context(), task, job.ID)
	if _, err := task.handler.Handle(ctx, subagentCapabilityControl, map[string]any{"action": "select", "name": subagentReadAction}); err != nil {
		t.Fatal(err)
	}
	task.handler.TaskCapabilitySchemas(ctx)
	input := map[string]any{"path": "evidence.txt"}
	if _, err := task.handler.Handle(ctx, subagentReadAction, input); err != nil {
		t.Fatal(err)
	}
	prepared, err := task.handler.PrepareResult(ctx, subagentReadAction, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.RevokeSubagentTaskAction("other-session", job.ID, subagentReadAction); err == nil {
		t.Fatal("another session revoked the job action")
	}
	if _, err := a.RevokeSubagentTaskAction(job.SessionID, job.ID, "bash"); err == nil {
		t.Fatal("a direct tool was treated as a scoped action")
	}
	for range 2 {
		view, err := a.RevokeSubagentTaskAction(job.SessionID, job.ID, subagentReadAction)
		if err != nil || view.Status != string(subagentStatusRunning) || view.TaskCapabilities == nil ||
			!slices.Equal(view.TaskCapabilities.RevokedActions, []string{subagentReadAction}) {
			t.Fatalf("revoked job = %+v, %v", view, err)
		}
	}
	if _, err := prepared(ctx); err == nil || task.scope.Snapshot().CallsStarted != 1 {
		t.Fatalf("revoked prepared call: %v, summary=%+v", err, task.scope.Snapshot())
	}
	if err := task.checkpoint(); err != nil {
		t.Fatal(err)
	}
	reloaded := newSubagentJobStore(a.subagentJobs.dir)
	a.subagentJobs = reloaded
	var calls int
	a.client = subagentTaskCaller(func(_ context.Context, req protocol.Request) (*protocol.Response, error) {
		checkSubagentTaskSchemas(t, req)
		calls++
		if calls == 1 {
			return subagentTaskCall("revoked-read", subagentReadAction, input), nil
		}
		checkSubagentTaskResult(t, req, "revoked-read", "unavailable")
		return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("Finished without another read.")}}, nil
	})
	if _, err := a.WorkerRuntime().Resume(t.Context(), workerruntime.JobRef{JobID: job.ID}); err != nil {
		t.Fatal(err)
	}
	finished := waitForSubagentStatus(t, reloaded, job.ID, subagentStatusCompleted)
	summary := finished.TaskCapabilities
	if summary == nil || summary.CallsStarted != 1 || !slices.Equal(summary.RevokedActions, []string{subagentReadAction}) ||
		!slices.Equal(summary.Receipts, []toolruntime.TaskCapabilityReceipt{{Action: subagentReadAction, Status: "completed", CallUnits: 1}}) {
		t.Fatalf("resumed scope = %+v", summary)
	}
}

type subagentTaskCaller func(context.Context, protocol.Request) (*protocol.Response, error)

func (f subagentTaskCaller) Call(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
	return f(ctx, req)
}

func prepareSubagentTaskFixture(t *testing.T, a *Agent) *subagentJob {
	t.Helper()
	a.RegisterTools()
	if err := os.WriteFile(filepath.Join(a.cfg.WorkspaceDir, "evidence.txt"), []byte("job workspace evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	job, err := a.subagentJobs.StartWithOptions(subagentStartOptions{
		SessionID: "owned-session", AgentType: "Explore", Prompt: "read fixture",
		ToolNames: []string{subagentReadAction}, ToolPolicy: []string{packages.DeferReadFileToolPolicy},
	})
	if err != nil {
		t.Fatal(err)
	}
	job, err = a.prepareSubagentWorkspace(job)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func subagentTaskTestContext(ctx context.Context, task *subagentTaskScope, jobID string) context.Context {
	ctx = conversation.WithUsageContext(ctx, conversation.UsageContext{SessionID: task.job.SessionID, JobID: jobID})
	return task.handler.WithTaskCapabilities(ctx, task.scope)
}

func subagentTaskCall(id, name string, input map[string]any) *protocol.Response {
	return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock(id, name, input)}}
}

func checkSubagentTaskSchemas(t *testing.T, req protocol.Request, want ...string) {
	t.Helper()
	var names []string
	for _, schema := range req.Tools {
		names = append(names, schema.Name)
	}
	if !slices.Equal(names, want) {
		t.Errorf("model schemas = %v, want %v", names, want)
	}
}

func checkSubagentTaskResult(t *testing.T, req protocol.Request, id, want string) {
	t.Helper()
	for _, msg := range req.Messages {
		for _, block := range msg.Content {
			if block.Type == protocol.BlockToolResult && block.ToolUseID == id {
				if !strings.Contains(block.Content, want) {
					t.Errorf("tool result %q = %q, want %q", id, block.Content, want)
				}
				return
			}
		}
	}
	t.Errorf("tool result %q missing", id)
}
