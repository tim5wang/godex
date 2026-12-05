package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/background"
	"github.com/tim5wang/godex/internal/platform/tooling"
)

func TestBackgroundEnvironmentSchemaAllowsStringProperties(t *testing.T) {
	tool := NewBackgroundTool(background.NewManager(), t.TempDir(), "", tooling.ExecutionConfig{})
	properties := tool.Spec().InputSchema["properties"].(map[string]interface{})
	env := properties["env"].(map[string]interface{})
	if _, ok := env["properties"].(map[string]interface{}); !ok {
		t.Fatalf("expected env properties object, got %#v", env["properties"])
	}
	additionalProperties, ok := env["additionalProperties"].(map[string]interface{})
	if !ok || additionalProperties["type"] != "string" {
		t.Fatalf("expected env values to be strings, got %#v", env["additionalProperties"])
	}
}

func TestBackgroundToolRunActionExecutesArgvCommandInWorkspace(t *testing.T) {
	workspace := t.TempDir()
	manager := background.NewManager()
	tool := NewBackgroundTool(manager, workspace, "", tooling.ExecutionConfig{})

	result, err := tool.Execute(context.Background(), map[string]interface{}{
		"action":  "run",
		"command": `sh -c 'pwd'`,
		"timeout": float64(1),
	})
	if err != nil {
		t.Fatalf("background run: %v", err)
	}

	var parsed struct {
		TaskID string   `json:"task_id"`
		Argv   []string `json:"argv"`
	}
	if err := json.Unmarshal([]byte(result), &parsed); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	// argv now reports the shell wrapper, because the command is executed by a
	// shell; the previous assertion pinned the argv-split behaviour that was the
	// bug. Execution semantics are covered by
	// TestBackgroundToolRunsShellSyntaxLikeTheBashTool.
	if len(parsed.Argv) < 2 || !strings.HasSuffix(parsed.Argv[0], "sh") {
		t.Fatalf("expected shell argv payload, got %+v", parsed.Argv)
	}

	task, err := manager.Wait(parsed.TaskID)
	if err != nil {
		t.Fatalf("wait task: %v", err)
	}
	if got := strings.TrimSpace(task.Output); got != workspace {
		t.Fatalf("expected background command to run in %q, got %q", workspace, got)
	}
}

// TestBackgroundToolRunsShellSyntaxLikeTheBashTool is the regression guard for
// the "exit 0, no output, no files" report. A background command is a shell
// command, so redirection, && chains, pipes and `cd` must all behave as they do
// in the bash tool. Before this, the text was split into argv and executed
// directly: `cd repo && go test ./...` was handed to /usr/bin/cd, a documented
// no-op that exits 0, so the job appeared to succeed while doing nothing.
func TestBackgroundToolRunsShellSyntaxLikeTheBashTool(t *testing.T) {
	workspace := t.TempDir()
	sub := filepath.Join(workspace, "sub")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	run := func(t *testing.T, command string) (*background.Manager, string) {
		t.Helper()
		manager := background.NewManager()
		tool := NewBackgroundTool(manager, workspace, "", tooling.ExecutionConfig{})
		result, err := tool.Execute(context.Background(), map[string]interface{}{
			"action": "run", "command": command, "timeout": float64(10),
			"_allow_unlisted_commands": true,
		})
		if err != nil {
			t.Fatalf("run %q: %v", command, err)
		}
		var parsed struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal([]byte(result), &parsed); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		task, err := manager.Wait(parsed.TaskID)
		if err != nil {
			t.Fatalf("wait: %v", err)
		}
		if task.Status != background.StatusCompleted {
			t.Fatalf("%q status = %s (%s)", command, task.Status, task.Output)
		}
		return manager, task.Output
	}

	t.Run("redirection creates the file", func(t *testing.T) {
		run(t, "echo hello > out.txt")
		body, err := os.ReadFile(filepath.Join(workspace, "out.txt"))
		if err != nil {
			t.Fatalf("out.txt not created: %v", err)
		}
		if got := strings.TrimSpace(string(body)); got != "hello" {
			t.Fatalf("out.txt = %q, want hello", got)
		}
	})

	t.Run("cd and chain take effect", func(t *testing.T) {
		_, out := run(t, "cd sub && pwd")
		want, err := filepath.EvalSymlinks(sub)
		if err != nil {
			want = sub
		}
		got := strings.TrimSpace(out)
		if resolved, err := filepath.EvalSymlinks(got); err == nil {
			got = resolved
		}
		if got != want {
			t.Fatalf("cd sub && pwd = %q, want %q", got, want)
		}
	})

	t.Run("pipe is interpreted", func(t *testing.T) {
		if _, err := os.Create(filepath.Join(workspace, "pipe-target.txt")); err != nil {
			t.Fatalf("create: %v", err)
		}
		_, out := run(t, "ls pipe-target.txt | wc -l")
		if got := strings.TrimSpace(out); got != "1" {
			t.Fatalf("pipe output = %q, want 1", got)
		}
	})

	t.Run("working directory is the workspace", func(t *testing.T) {
		_, out := run(t, "pwd")
		got := strings.TrimSpace(out)
		if resolved, err := filepath.EvalSymlinks(got); err == nil {
			got = resolved
		}
		want := workspace
		if resolved, err := filepath.EvalSymlinks(workspace); err == nil {
			want = resolved
		}
		if got != want {
			t.Fatalf("pwd = %q, want %q", got, want)
		}
	})
}

func TestBackgroundToolRunActionIgnoresCanceledRequestContext(t *testing.T) {
	workspace := t.TempDir()
	manager := background.NewManager()
	tool := NewBackgroundTool(manager, workspace, "", tooling.ExecutionConfig{})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := tool.Execute(ctx, map[string]interface{}{
		"action":  "run",
		"command": `sh -c 'printf ok'`,
	})
	if err != nil {
		t.Fatalf("background run with canceled context: %v", err)
	}

	var parsed struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal([]byte(result), &parsed); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	task, err := manager.Wait(parsed.TaskID)
	if err != nil {
		t.Fatalf("wait task: %v", err)
	}
	if got := strings.TrimSpace(task.Output); got != "ok" {
		t.Fatalf("expected output %q, got %q", "ok", got)
	}
}

func TestBackgroundToolRunActionExpandsHomeDirectoryArguments(t *testing.T) {
	workspace := t.TempDir()
	manager := background.NewManager()
	tool := NewBackgroundTool(manager, workspace, "", tooling.ExecutionConfig{})

	result, err := tool.Execute(context.Background(), map[string]interface{}{
		"action":  "run",
		"command": `sh -c 'printf "%s" "$1"' sh ~/.openclaw/test-script.sh`,
	})
	if err != nil {
		t.Fatalf("background run with home dir arg: %v", err)
	}

	var parsed struct {
		TaskID string   `json:"task_id"`
		Argv   []string `json:"argv"`
	}
	if err := json.Unmarshal([]byte(result), &parsed); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("user home dir: %v", err)
	}
	expectedPath := filepath.Join(homeDir, ".openclaw", "test-script.sh")
	// The home reference is now expanded by the shell rather than by
	// SplitCommandLine/expandHomeArgs, so argv no longer carries the path.
	// The observable contract — the path reaches the command — is asserted
	// against the task output below.

	task, err := manager.Wait(parsed.TaskID)
	if err != nil {
		t.Fatalf("wait task: %v", err)
	}
	if got := strings.TrimSpace(task.Output); got != expectedPath {
		t.Fatalf("expected output %q, got %q", expectedPath, got)
	}
}

func TestBackgroundToolRunActionReturnsExecutionBackendError(t *testing.T) {
	workspace := t.TempDir()
	manager := background.NewManager()
	tool := NewBackgroundTool(manager, workspace, "", tooling.ExecutionConfig{Mode: tooling.ExecutionModeSSH})

	_, err := tool.Execute(context.Background(), map[string]interface{}{
		"action":  "run",
		"command": `pwd`,
	})
	if err == nil || !strings.Contains(err.Error(), "ssh_target") {
		t.Fatalf("expected ssh config error, got %v", err)
	}
}

func TestBackgroundToolCheckActionReturnsStringError(t *testing.T) {
	manager := background.NewManager()
	task, err := manager.Start("task-error", exec.Command("sh", "-c", "exit 3"), 0)
	if err != nil {
		t.Fatalf("start failing task: %v", err)
	}
	<-task.Done

	tool := NewBackgroundTool(manager, "", "", tooling.ExecutionConfig{})
	result, err := tool.Execute(context.Background(), map[string]interface{}{"action": "check", "task_id": task.ID})
	if err != nil {
		t.Fatalf("check background: %v", err)
	}

	var parsed struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(result), &parsed); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if parsed.Error == "" {
		t.Fatalf("expected string error in check background result, got %s", result)
	}
}

func TestBackgroundToolCheckActionReturnsRerunHintForInterruptedStoredTask(t *testing.T) {
	storeDir := t.TempDir()
	manager := background.NewManagerWithStore(storeDir)
	task, err := manager.StartWithOptions("task-interrupted", exec.Command("sh", "-c", "sleep 2"), 0, background.OutputOptions{
		Command: "sleep 2",
	})
	if err != nil {
		t.Fatalf("start task: %v", err)
	}
	defer func() {
		task.Cancel()
		_, _ = manager.Wait(task.ID)
	}()

	restored := background.NewManagerWithStore(storeDir)
	tool := NewBackgroundTool(restored, "", "", tooling.ExecutionConfig{})
	result, err := tool.Execute(context.Background(), map[string]interface{}{"action": "check", "task_id": "task-interrupted"})
	if err != nil {
		t.Fatalf("check interrupted background: %v", err)
	}

	var parsed struct {
		Status    string `json:"status"`
		RerunHint string `json:"rerun_hint"`
	}
	if err := json.Unmarshal([]byte(result), &parsed); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if parsed.Status != string(background.StatusInterrupted) || !strings.Contains(parsed.RerunHint, "sleep 2") {
		t.Fatalf("expected interrupted rerun hint, got %+v", parsed)
	}
}

func TestBackgroundToolCheckActionReturnsSpillMetadata(t *testing.T) {
	workspace := t.TempDir()
	tempDir := filepath.Join(workspace, ".godex", ".tmp")
	manager := background.NewManager()
	tool := NewBackgroundTool(manager, workspace, tempDir, tooling.ExecutionConfig{})

	runResult, err := tool.Execute(context.Background(), map[string]interface{}{
		"action":  "run",
		"command": `sh -c 'printf "%070000d" 0'`,
	})
	if err != nil {
		t.Fatalf("background run: %v", err)
	}
	var runParsed struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal([]byte(runResult), &runParsed); err != nil {
		t.Fatalf("unmarshal run result: %v", err)
	}
	if _, err := manager.Wait(runParsed.TaskID); err != nil {
		t.Fatalf("wait task: %v", err)
	}

	checkResult, err := tool.Execute(context.Background(), map[string]interface{}{"action": "check", "task_id": runParsed.TaskID})
	if err != nil {
		t.Fatalf("check background: %v", err)
	}
	var checked struct {
		Output          string `json:"output"`
		OutputPath      string `json:"output_path"`
		OutputTruncated bool   `json:"output_truncated"`
		OutputBytes     int64  `json:"output_bytes"`
	}
	if err := json.Unmarshal([]byte(checkResult), &checked); err != nil {
		t.Fatalf("unmarshal check result: %v", err)
	}
	if !checked.OutputTruncated || checked.OutputPath == "" || checked.OutputBytes == 0 {
		t.Fatalf("expected spill metadata, got %+v", checked)
	}
	if _, err := os.Stat(checked.OutputPath); err != nil {
		t.Fatalf("expected spill file to exist: %v", err)
	}
	if !strings.Contains(checked.Output, "captured output saved") {
		t.Fatalf("expected output to mention spill file, got %q", checked.Output)
	}
}

// action=extend is how a woken agent takes over a task the idle watchdog is
// about to kill. It has to be reachable through the tool, not just the manager.
func TestBackgroundToolExtendActionResetsIdleWindow(t *testing.T) {
	manager := background.NewManager()
	tool := NewBackgroundTool(manager, t.TempDir(), "", tooling.ExecutionConfig{})

	warned := make(chan struct{}, 1)
	manager.SetIdleWarningHandler(func(n background.Notification) {
		select {
		case warned <- struct{}{}:
		default:
		}
	})
	// The grace window comes from the manager policy, so this also covers the
	// config -> policy -> task plumbing. Without it no notice is sent, which is
	// the safe default asserted by TestLegacyDefaultsWarnNobodyAndKillImmediately.
	manager.SetIdlePolicy(background.IdlePolicy{Grace: 3 * time.Second, WarningEnabled: true})

	runResult, err := tool.Execute(context.Background(), map[string]interface{}{
		"action":                   "run",
		"command":                  `sh -c 'printf started; sleep 30'`,
		"idle_timeout":             float64(1),
		"_allow_unlisted_commands": true,
	})
	if err != nil {
		t.Fatalf("background run: %v", err)
	}
	var started struct {
		TaskID      string `json:"task_id"`
		IdleTimeout string `json:"idle_timeout"`
		IdleWarning bool   `json:"idle_warning"`
	}
	if err := json.Unmarshal([]byte(runResult), &started); err != nil {
		t.Fatalf("unmarshal run result: %v", err)
	}
	if started.IdleTimeout != "1s" {
		t.Fatalf("run result should report the armed idle window, got %q", started.IdleTimeout)
	}
	defer func() {
		if err := manager.Cancel(started.TaskID); err == nil {
			_, _ = manager.Wait(started.TaskID)
		}
	}()

	select {
	case <-warned:
	case <-time.After(15 * time.Second):
		t.Fatal("idle warning never fired; the extend path was never exercised")
	}

	extendResult, err := tool.Execute(context.Background(), map[string]interface{}{
		"action":         "extend",
		"task_id":        started.TaskID,
		"extend_seconds": float64(30),
	})
	if err != nil {
		t.Fatalf("extend: %v", err)
	}
	var extended struct {
		TaskID     string `json:"task_id"`
		IdleWindow string `json:"idle_window"`
		Extended   bool   `json:"extended"`
	}
	if err := json.Unmarshal([]byte(extendResult), &extended); err != nil {
		t.Fatalf("unmarshal extend result: %v", err)
	}
	if !extended.Extended || extended.IdleWindow != "30s" {
		t.Fatalf("extend should report the new window, got %+v", extended)
	}
	if !manager.IsRunning(started.TaskID) {
		t.Fatal("task must keep running after extend")
	}
}

func TestBackgroundToolExtendRejectsTaskWithoutIdleTimeout(t *testing.T) {
	manager := background.NewManager()
	tool := NewBackgroundTool(manager, t.TempDir(), "", tooling.ExecutionConfig{})

	runResult, err := tool.Execute(context.Background(), map[string]interface{}{
		"action":                   "run",
		"command":                  `sleep 30`,
		"_allow_unlisted_commands": true,
	})
	if err != nil {
		t.Fatalf("background run: %v", err)
	}
	var parsed struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal([]byte(runResult), &parsed); err != nil {
		t.Fatalf("unmarshal run result: %v", err)
	}
	defer func() {
		if err := manager.Cancel(parsed.TaskID); err == nil {
			_, _ = manager.Wait(parsed.TaskID)
		}
	}()

	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"action":  "extend",
		"task_id": parsed.TaskID,
	}); err == nil {
		t.Fatal("extending a task with no idle timeout should fail")
	}
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"action": "extend"}); err == nil {
		t.Fatal("extend without task_id should fail")
	}
}

// Default safety at the tool surface: not passing idle_timeout must not arm the
// watchdog or enable any notice behavior.
func TestBackgroundToolRunWithoutIdleTimeoutReportsNoWatchdog(t *testing.T) {
	manager := background.NewManager()
	tool := NewBackgroundTool(manager, t.TempDir(), "", tooling.ExecutionConfig{})

	result, err := tool.Execute(context.Background(), map[string]interface{}{
		"action":  "run",
		"command": `sh -c 'printf ok'`,
	})
	if err != nil {
		t.Fatalf("background run: %v", err)
	}
	var parsed struct {
		TaskID      string `json:"task_id"`
		IdleTimeout string `json:"idle_timeout"`
		IdleWarning bool   `json:"idle_warning"`
	}
	if err := json.Unmarshal([]byte(result), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed.IdleTimeout != "0s" || parsed.IdleWarning {
		t.Fatalf("no idle_timeout should mean no watchdog, got %+v", parsed)
	}
	if _, err := manager.Wait(parsed.TaskID); err != nil {
		t.Fatalf("wait: %v", err)
	}
}
