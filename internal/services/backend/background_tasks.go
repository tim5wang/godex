package backend

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tim5wang/godex/internal/core/background"
)

// Bounds on what a background task view may carry to a browser.
//
// The whole point of this view is a glance ("what is still running in THIS
// conversation, how long, and is it quiet"), not the transcript. Command lines
// can be arbitrarily long (a heredoc, a minified flag list), and a panel that
// received them in full would render a wall of text and grow the response with
// every poll, so the summary is bounded here rather than at each client.
const (
	backgroundCommandSummaryRunes = 240
	backgroundArgvLimit           = 32
	backgroundArgvElementRunes    = 240
)

// BackgroundTaskView is one running background task, as shown to its owner.
//
// Environment variables are deliberately absent: the background tool accepts an
// env map, and echoing it back would publish secrets (tokens, keys) into an HTTP
// response and the browser's memory. The command summary and argv are bounded
// for the same reason a log preview is: the panel is not an archive.
type BackgroundTaskView struct {
	ID        string   `json:"id"`
	Command   string   `json:"command"`
	Argv      []string `json:"argv,omitempty"`
	Status    string   `json:"status"`
	StartedAt string   `json:"started_at"`
	// RunningSeconds is computed by the server so the panel can render an
	// initial value before its local ticker advances.
	RunningSeconds int `json:"running_seconds"`
	// LastOutputAt is empty when the task has not written anything yet (or when
	// it was restored from disk and no capture exists). Readers distinguish the
	// two by RunningSeconds: silence equals running time when there is no output.
	LastOutputAt string `json:"last_output_at,omitempty"`
	// IdleTimeoutSeconds is the no-response window the watchdog measures
	// against; 0 means no watchdog is armed for this task.
	IdleTimeoutSeconds int `json:"idle_timeout_seconds"`
	// IdleWarningPending reports that the watchdog already announced a pending
	// termination and the grace window is running down.
	IdleWarningPending bool `json:"idle_warning_pending,omitempty"`
	// IdleGraceSeconds is the configured reaction window between the
	// pre-termination notice and the kill. 0 means a silent threshold kill.
	// Reported even when no notice is pending: "how long do I get" is the
	// question the owner asks before anything is on fire.
	IdleGraceSeconds int `json:"idle_grace_seconds,omitempty"`
	// IdleGraceEndsAt is when the process will be killed. Empty unless a notice
	// is pending, so the panel never shows a countdown that is not running.
	IdleGraceEndsAt string `json:"idle_grace_ends_at,omitempty"`
	// IdleWarningEnabled reports whether the notice is delivered at all. Grace
	// with warnings off still kills silently, which is why the two are reported
	// separately rather than folded into one flag.
	IdleWarningEnabled bool `json:"idle_warning_enabled,omitempty"`
}

// ListBackgroundTasks returns the running background tasks owned by one session.
//
// The manager is process-wide, so the session filter is not an optimization: it
// is the isolation boundary. RunningForSession does the filtering under the
// manager's lock, and a session that does not exist (or belongs to another
// desktop owner) fails before any task is read.
func (s *Service) ListBackgroundTasks(ctx context.Context, sessionID string) ([]BackgroundTaskView, error) {
	session, err := s.requireSessionFor(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	manager := s.backgroundManager()
	if manager == nil {
		return []BackgroundTaskView{}, nil
	}
	tasks := manager.RunningForSession(session.id)
	now := s.now()
	views := make([]BackgroundTaskView, 0, len(tasks))
	for _, task := range tasks {
		views = append(views, backgroundTaskView(task, now, manager.IdleWarningState(task.ID)))
	}
	return views, nil
}

// CancelBackgroundTask cancels a running background task of one session.
//
// Cancellation is the manager's existing Cancel semantics (the process tree is
// killed and the task records its terminal status), narrowed to the owning
// session: the route takes only a task id, so a version that did not check the
// owner would let any conversation kill another conversation's process.
func (s *Service) CancelBackgroundTask(ctx context.Context, sessionID, taskID string) error {
	session, err := s.requireSessionFor(ctx, sessionID)
	if err != nil {
		return err
	}
	manager := s.backgroundManager()
	if manager == nil {
		return background.ErrTaskNotFound
	}
	if strings.TrimSpace(taskID) == "" {
		return background.ErrTaskNotFound
	}
	return manager.CancelForSession(session.id, taskID)
}

// BackgroundTaskOutput is what one output read carries to a client.
//
// It is the manager's OutputReadResult verbatim: the fields a browser needs to
// decide "is there more I have not seen" (offset/total_bytes/truncated) and
// "where is the whole log" (output_path) are already part of that contract, and
// re-deriving them here would give the endpoint a second, drifting set of
// semantics.
type BackgroundTaskOutput struct {
	TaskID     string `json:"task_id"`
	Status     string `json:"status"`
	Output     string `json:"output"`
	OutputPath string `json:"output_path,omitempty"`
	Offset     int64  `json:"offset"`
	Bytes      int64  `json:"bytes"`
	TotalBytes int64  `json:"total_bytes"`
	Truncated  bool   `json:"truncated"`
	Query      string `json:"query,omitempty"`
	MatchCount int    `json:"match_count,omitempty"`
	// ExitCode is the child's exit status, reported only once the task is no
	// longer running: a running task has no exit code yet, and a 0 there would
	// read as "it succeeded" in the panel. Pointer so "absent" and "exited 0"
	// stay distinguishable through JSON.
	ExitCode *int `json:"exit_code,omitempty"`
}

// ReadBackgroundTaskOutput reads the captured stdout/stderr of one task of this
// session, bounded by the manager's existing limits (32 KiB default, 512 KiB
// ceiling).
//
// Isolation is the point of this method: the manager is process-wide and
// ReadOutput takes only a task id, so the owner check happens in
// ReadOutputForSession and a task of another session reports not-found. The read
// is deliberately not restricted to running tasks — an interrupted or finished
// task's output.log survives a restart, and reading a dead task's last words is
// the main reason this surface exists.
func (s *Service) ReadBackgroundTaskOutput(ctx context.Context, sessionID, taskID string, opts background.OutputReadOptions) (BackgroundTaskOutput, error) {
	session, err := s.requireSessionFor(ctx, sessionID)
	if err != nil {
		return BackgroundTaskOutput{}, err
	}
	manager := s.backgroundManager()
	if manager == nil {
		return BackgroundTaskOutput{}, background.ErrTaskNotFound
	}
	if strings.TrimSpace(taskID) == "" {
		return BackgroundTaskOutput{}, background.ErrTaskNotFound
	}
	result, err := manager.ReadOutputForSession(session.id, taskID, opts)
	if err != nil {
		return BackgroundTaskOutput{}, err
	}
	output := BackgroundTaskOutput{
		TaskID:     result.TaskID,
		Status:     result.Status,
		Output:     result.Output,
		OutputPath: result.OutputPath,
		Offset:     result.Offset,
		Bytes:      result.Bytes,
		TotalBytes: result.TotalBytes,
		Truncated:  result.Truncated,
		Query:      result.Query,
		MatchCount: result.MatchCount,
	}
	// The exit status lives on the Task, not in the read result. It is only
	// meaningful once the process is gone ("how did it end" is a different
	// question from "is it still going"), and the owner check is repeated here
	// because Get, like ReadOutput, takes a bare id.
	if task, taskErr := manager.Get(taskID); taskErr == nil && strings.TrimSpace(task.SessionID) == session.id {
		if task.Status != background.StatusRunning {
			code := task.ExitCode
			output.ExitCode = &code
		}
	}
	return output, nil
}

// backgroundManager returns the shared background task manager, or nil when the
// dependency set is not assembled (tests, relays).
func (s *Service) backgroundManager() *background.Manager {
	if s == nil || s.shared == nil {
		return nil
	}
	return s.shared.BackgroundManager()
}

func backgroundTaskView(task *background.Task, now time.Time, idle background.IdleWarningState) BackgroundTaskView {
	view := BackgroundTaskView{
		ID:                 task.ID,
		Command:            truncateRunes(task.Command, backgroundCommandSummaryRunes),
		Argv:               boundedArgv(task.Argv),
		Status:             string(task.Status),
		IdleTimeoutSeconds: int(task.IdleTimeout / time.Second),
		IdleWarningPending: idle.Pending,
		IdleWarningEnabled: idle.WarningEnabled,
	}
	if idle.Grace > 0 {
		view.IdleGraceSeconds = int(idle.Grace / time.Second)
	}
	if !idle.GraceEndsAt.IsZero() {
		view.IdleGraceEndsAt = idle.GraceEndsAt.UTC().Format(time.RFC3339)
	}
	if !task.StartTime.IsZero() {
		view.StartedAt = task.StartTime.UTC().Format(time.RFC3339)
		if elapsed := now.Sub(task.StartTime); elapsed > 0 {
			view.RunningSeconds = int(elapsed / time.Second)
		}
	}
	if last := task.LastOutputAt(); !last.IsZero() {
		view.LastOutputAt = last.UTC().Format(time.RFC3339)
	}
	return view
}

// truncateRunes bounds a string by runes, not bytes, so a truncated command does
// not end in a broken multibyte sequence. The ellipsis marks that the text is a
// summary.
func truncateRunes(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 || utf8.RuneCountInString(value) <= limit {
		return value
	}
	runes := []rune(value)
	return strings.TrimSpace(string(runes[:limit])) + "…"
}

// boundedArgv caps both the number of arguments and each argument's length. The
// element cap keeps a pathological argv from turning one poll into a large
// response; the count is reported through the omission of the rest.
func boundedArgv(argv []string) []string {
	if len(argv) == 0 {
		return nil
	}
	limit := len(argv)
	if limit > backgroundArgvLimit {
		limit = backgroundArgvLimit
	}
	out := make([]string, 0, limit)
	for _, arg := range argv[:limit] {
		out = append(out, truncateRunes(arg, backgroundArgvElementRunes))
	}
	return out
}
