// godex-feature: background
// 后台命令：长耗时命令后台执行、状态查询与结果回收。
// 入口：background 工具、background bundle
// 文档：docs/user-guide.md
package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/tim5wang/godex/internal/core/background"
	"github.com/tim5wang/godex/internal/platform/tooling"
)

func backgroundError(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func backgroundRerunHint(task *background.Task) string {
	if task == nil || task.Status != background.StatusInterrupted {
		return ""
	}
	if task.Command != "" {
		return "Previous process was interrupted before completion; rerun with background action=run command: " + task.Command
	}
	if len(task.Argv) > 0 {
		return "Previous process was interrupted before completion; rerun with background action=run argv: " + fmt.Sprint(task.Argv)
	}
	return "Previous process was interrupted before completion; start the background task again if it is still needed."
}

// NewBackgroundTool creates a unified background task tool (run / check).
type backgroundToolArgs struct {
	Action                string            `json:"action"`
	Command               string            `json:"command,omitempty"`
	Timeout               int               `json:"timeout,omitempty"`
	IdleTimeout           int               `json:"idle_timeout,omitempty"`
	Env                   map[string]string `json:"env,omitempty"`
	TaskID                string            `json:"task_id,omitempty"`
	TailLines             int               `json:"tail_lines,omitempty"`
	Offset                int64             `json:"offset,omitempty"`
	LimitBytes            int64             `json:"limit_bytes,omitempty"`
	Query                 string            `json:"query,omitempty"`
	ExtendSeconds         int               `json:"extend_seconds,omitempty"`
	AllowUnlistedCommands bool              `json:"_allow_unlisted_commands,omitempty"`
	AllowLocalURLs        bool              `json:"_allow_local_urls,omitempty"`
}

func NewBackgroundTool(mgr *background.Manager, workspace, tempDir string, execution tooling.ExecutionConfig) Tool {
	executor := tooling.NewWorkspaceExecutorWithTempDirAndExecution(workspace, tempDir, execution)
	return NewTypedTool(NewToolSpec("background", "Run and check long-running background tasks. action=run: start command in background. action=check: get status and output of a running or completed task. action=extend: restart a running task's idle clock when a pending-termination notice says it has gone silent. timeout is a total process wall-clock deadline (seconds); omit it (or set 0) for long-running services, and use idle_timeout instead: the process is only killed when it produces no output for that many seconds. env passes extra environment variables (e.g. USE_TF=0 for transformers services). Completion is delivered to this conversation automatically: if you are still working the result folds into the current turn, and if you have already answered a new turn wakes you with the status and an output summary. So end your turn after starting a job instead of polling action=check in a loop — polling only spends roundtrips on the same wait. When a task with idle_timeout goes silent you receive a warning BEFORE it is killed; use action=extend with task_id if the job is legitimately quiet (loading a model, long inference with no logging) and you want it kept alive.", map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"action":       map[string]interface{}{"type": "string", "enum": []string{"run", "check", "extend"}},
			"command":      map[string]string{"type": "string"},
			"timeout":      map[string]string{"type": "integer", "description": "Total process wall-clock deadline in seconds. 0 or omitted = no total timeout (long-running services)."},
			"idle_timeout": map[string]string{"type": "integer", "description": "No-response timeout: kill the process only when it stays running but produces no output for this many seconds. Zero disables. Prefer this over timeout for long-running services. When it fires, the owner is warned first and may extend the window before the process is terminated."},
			"env": map[string]interface{}{
				"type": "object", "properties": map[string]interface{}{},
				"additionalProperties": map[string]interface{}{"type": "string"},
				"description":          "Extra environment variables for the command, e.g. {\"USE_TF\": \"0\"}.",
			},
			"task_id":                  map[string]string{"type": "string"},
			"extend_seconds":           map[string]string{"type": "integer", "description": "action=extend: new idle window in seconds. 0 or omitted keeps the task's current idle_timeout."},
			"tail_lines":               map[string]string{"type": "integer"},
			"offset":                   map[string]string{"type": "integer"},
			"limit_bytes":              map[string]string{"type": "integer"},
			"query":                    map[string]string{"type": "string"},
			"_allow_unlisted_commands": map[string]string{"type": "boolean"},
			"_allow_local_urls":        map[string]string{"type": "boolean", "description": "Allow the command to target loopback/private addresses (127.0.0.1, localhost). Cloud metadata hosts stay blocked."},
		},
		"required": []string{"action"},
	}, nil), func(ctx context.Context, args backgroundToolArgs) (ToolResult, error) {
		_ = ctx
		switch args.Action {
		case "run":
			if args.Command == "" {
				return ToolResult{}, fmt.Errorf("missing command for run action")
			}
			taskID := fmt.Sprintf("bg_%d", time.Now().UnixNano())
			runtimeCtx := SessionContextFromContext(ctx)
			options := shellCommandOptionsForContext(runtimeCtx, tooling.ShellCommandOptions{
				AllowUnlistedCommands: args.AllowUnlistedCommands,
				AllowLocalURLs:        args.AllowLocalURLs,
			})
			// Run through a shell, exactly like the synchronous bash tool. Executing
			// the split argv directly silently reinterprets anything with shell
			// syntax: `cd repo && go test ./...` was handed to argv[0]="cd", and
			// /usr/bin/cd is a no-op that exits 0, so the task reported success with
			// no output and no side effects. Background context deliberately:
			// Manager owns cancellation and timeouts.
			cmd, err := executor.BuildShellCommandWithOptions(context.Background(), args.Command, options)
			if err != nil {
				return ToolResult{}, err
			}
			argv := cmd.Args
			if len(args.Env) > 0 {
				cmd.Env = tooling.ApplyEnvOverrides(cmd.Env, args.Env)
			}
			var timeout time.Duration
			if args.Timeout > 0 {
				timeout = time.Duration(args.Timeout) * time.Second
			}
			task, err := mgr.StartWithOptions(taskID, cmd, timeout, background.OutputOptions{
				SpillDir:    filepath.Join(executor.TempDir, "background"),
				SessionID:   runtimeCtx.SessionID,
				TurnID:      runtimeCtx.Metadata["turn_id"],
				Command:     args.Command,
				Argv:        argv,
				IdleTimeout: time.Duration(args.IdleTimeout) * time.Second,
			})
			if err != nil {
				return ToolResult{}, err
			}
			return ToolResult{Structured: map[string]interface{}{
				"task_id":           taskID,
				"argv":              argv,
				"status":            task.Status,
				"running":           mgr.IsRunning(taskID),
				"start_time":        task.StartTime.Format(time.RFC3339),
				"output_log_path":   task.OutputLogPath,
				"execution_backend": executor.ExecutionBackend(),
				"idle_timeout":      task.IdleTimeout.String(),
				"idle_grace":        task.IdleGrace.String(),
				"idle_warning":      task.IdleWarningEnabled,
			}}, nil

		case "check":
			if args.TaskID == "" {
				return ToolResult{}, fmt.Errorf("missing task_id for check action")
			}
			if mgr.IsRunning(args.TaskID) {
				result := map[string]interface{}{
					"task_id": args.TaskID,
					"status":  background.StatusRunning,
				}
				if task, err := mgr.Get(args.TaskID); err == nil {
					result["idle_timeout"] = task.IdleTimeout.String()
					result["idle_grace"] = task.IdleGrace.String()
				}
				result["idle_warning_pending"] = mgr.IdleWarningPending(args.TaskID)
				if args.TailLines > 0 || args.Offset > 0 || args.LimitBytes > 0 || args.Query != "" {
					read, err := mgr.ReadOutput(args.TaskID, background.OutputReadOptions{
						Offset:     args.Offset,
						LimitBytes: args.LimitBytes,
						TailLines:  args.TailLines,
						Query:      args.Query,
					})
					if err == nil {
						result["output"] = read.Output
						result["output_path"] = read.OutputPath
						result["output_bytes"] = read.TotalBytes
						result["offset"] = read.Offset
						result["truncated"] = read.Truncated
					}
				}
				return ToolResult{Structured: result}, nil
			}
			task, err := mgr.Get(args.TaskID)
			if err != nil {
				return ToolResult{}, err
			}
			select {
			case <-task.Done:
			default:
			}
			output := task.Output
			outputPath := task.OutputPath
			outputBytes := task.OutputBytes
			if args.TailLines > 0 || args.Offset > 0 || args.LimitBytes > 0 || args.Query != "" {
				read, err := mgr.ReadOutput(args.TaskID, background.OutputReadOptions{
					Offset:     args.Offset,
					LimitBytes: args.LimitBytes,
					TailLines:  args.TailLines,
					Query:      args.Query,
				})
				if err != nil {
					return ToolResult{}, err
				}
				output = read.Output
				outputPath = read.OutputPath
				outputBytes = read.TotalBytes
			}
			return ToolResult{Structured: map[string]interface{}{
				"task_id":          args.TaskID,
				"status":           task.Status,
				"terminal":         background.IsTerminalStatus(string(task.Status)),
				"output":           output,
				"output_path":      outputPath,
				"output_truncated": task.OutputTruncated,
				"output_bytes":     outputBytes,
				"output_log_path":  task.OutputLogPath,
				"exit_code":        task.ExitCode,
				"error":            backgroundError(task.Error),
				"rerun_hint":       backgroundRerunHint(task),
			}}, nil

		case "extend":
			if args.TaskID == "" {
				return ToolResult{}, fmt.Errorf("missing task_id for extend action")
			}
			var extend time.Duration
			if args.ExtendSeconds > 0 {
				extend = time.Duration(args.ExtendSeconds) * time.Second
			}
			extension, err := mgr.ExtendIdle(args.TaskID, extend)
			if err != nil {
				return ToolResult{}, err
			}
			return ToolResult{Structured: map[string]interface{}{
				"task_id":     extension.TaskID,
				"status":      background.StatusRunning,
				"idle_window": extension.IdleWindow.String(),
				"idle_grace":  extension.Grace.String(),
				"extended":    true,
			}}, nil

		default:
			return ToolResult{}, fmt.Errorf("unknown action: %s. Valid actions: run, check, extend", args.Action)
		}
	})
}
