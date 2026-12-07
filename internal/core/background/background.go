package background

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tim5wang/godex/internal/platform/fsutil"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/platform/tooling"
)

// Status represents the lifecycle of a background task.
type Status string

const (
	StatusRunning   Status = "running"
	StatusCompleted Status = "completed"
	StatusError     Status = "error"
	StatusCanceled  Status = "canceled"
	// StatusTimedOut is the idle (no-response) watchdog's terminal status. It is
	// deliberately distinct from StatusCanceled: a task reaped for silence was
	// never asked to stop by anyone, and reporting it as canceled told the owner
	// their audio-eval job "was cancelled" when nothing cancelled it.
	StatusTimedOut    Status = "timed_out"
	StatusInterrupted Status = "interrupted"

	// StatusIdleWarning is not a task lifecycle state. It is the status carried
	// by the pre-termination notification the idle watchdog emits before it
	// kills anything, so an owner can extend the window instead of losing the
	// process. No task ever holds it, and no terminal-status consumer sees it.
	StatusIdleWarning Status = "idle_warning"
)

// IsTerminalStatus reports whether a background task status is final. The
// idle warning is explicitly not terminal; everything except "running" and
// the warning phase is. Consumers that classify statuses (wake routing, loop
// guards, UI) use this so a new terminal state cannot be silently treated as
// still-running or as success.
func IsTerminalStatus(status string) bool {
	switch Status(strings.ToLower(strings.TrimSpace(status))) {
	case StatusRunning, StatusIdleWarning, "":
		return false
	default:
		return true
	}
}

// Bounds on the idle watchdog knobs. The grace window exists so an owner can
// react, not so a silent process can be kept alive indefinitely, so it is
// capped rather than merely "usually finite". The window cap keeps a typo like
// idle_timeout=31536000 from arming a watchdog that can never fire.
const (
	// maxIdleGrace is a hard ceiling on the reaction window: a notice is only
	// useful if it cannot become "never terminate". Configured values above it
	// are clamped (and the clamp is reported by SetIdlePolicy).
	maxIdleGrace  = 10 * time.Minute
	maxIdleWindow = 24 * time.Hour
)

// clampIdleGrace bounds a configured grace window. Negative and zero both mean
// "no grace", which is the original immediate-kill behavior.
func clampIdleGrace(grace time.Duration) time.Duration {
	if grace <= 0 {
		return 0
	}
	if grace > maxIdleGrace {
		return maxIdleGrace
	}
	return grace
}

// clampIdleWindow bounds an explicit idle window so the watchdog can still fire.
func clampIdleWindow(window time.Duration) time.Duration {
	if window <= 0 {
		return 0
	}
	if window > maxIdleWindow {
		return maxIdleWindow
	}
	return window
}

// Task represents a background task
type Task struct {
	ID              string
	SessionID       string
	TurnID          string
	Command         string
	Argv            []string
	Cmd             *exec.Cmd
	Ctx             context.Context
	Cancel          context.CancelFunc
	StartTime       time.Time
	EndTime         time.Time
	Done            chan struct{}
	Error           error
	Output          string
	OutputPath      string
	OutputTruncated bool
	OutputBytes     int64
	OutputStored    int64
	OutputLogPath   string
	SummaryPath     string
	ExitCode        int
	Status          Status
	Notified        bool
	// IdleTimeout kills the process when it produces no output for this long
	// while still running. Zero disables the idle watchdog. This is the
	// no-response timeout semantic: a long-running service that keeps writing
	// to its log is never killed, while a hung process gets reaped.
	IdleTimeout time.Duration
	// IdleGrace is how long the process may keep running after the idle
	// watchdog announced that it is about to terminate it. Zero keeps the
	// pre-existing behavior (kill the moment the idle threshold is reached).
	// The grace window is always bounded by maxIdleGrace: it exists to let the
	// owner extend the idle window or accept the termination, never to keep a
	// dead-silent process alive forever.
	IdleGrace time.Duration
	// IdleWarningEnabled announces the pending termination through the idle
	// warning handler before the process is killed. When false the watchdog
	// still honors IdleGrace but stays silent.
	IdleWarningEnabled bool
	idleTimedOut       bool
	idleWarned         bool
	// idleWarningAcked records that the owner already saw the pending-
	// termination notice, so the same warning is not re-injected on every
	// request of a long turn.
	idleWarningAcked bool
	idleGraceEndsAt  time.Time
	// idleResetAt is the baseline the idle clock measures from, moved forward by
	// ExtendIdle. It only ever moves forward, so a reset can never rewind the
	// clock and extend a task that was already silent for longer than the window.
	idleResetAt     time.Time
	idleWindow      time.Duration
	cancelRequested bool
	// output is the capture the process writes into. It is kept so a reader
	// answering "has this task gone quiet, and for how long" can ask the
	// capture for its last write time instead of guessing from StartTime.
	// Tasks restored from disk have no capture: their process is gone.
	output *tooling.OutputCapture
}

// Manager handles background tasks
//
// A single Manager is shared by every conversation in the process, so anything
// that reads tasks on behalf of one session must filter by SessionID.
type Manager struct {
	mu       sync.RWMutex
	tasks    map[string]*Task
	storeDir string
	// onComplete is called once per task after its terminal status is persisted.
	// It is what lets a finished task reach owner that has already ended its
	// turn; without it a completion only surfaces on the next unrelated turn.
	onComplete func(Notification)
	// onIdleWarning is called once per task, before the idle watchdog terminates
	// it, so the owner can extend the window instead of losing the process. It
	// is separate from onComplete because it is not a terminal state: routing it
	// through the completion path would tell the owner a running task finished.
	onIdleWarning func(Notification)
	// idlePolicy supplies the grace/warning defaults applied to tasks started
	// without explicit options. Its zero value keeps the original behavior.
	idlePolicy IdlePolicy
}

// IdlePolicy configures what the idle (no-response) watchdog does when it
// decides a task has gone silent for too long.
//
// The zero value is the original behavior: terminate the moment the threshold
// is reached, report canceled, and notify nobody beforehand. Grace and
// WarningEnabled are only meaningful together — a notice without a window to
// react in would just add a message.
type IdlePolicy struct {
	// Grace is how long the process keeps running after the pending-termination
	// notice. It is always bounded; the task is killed when it elapses.
	Grace time.Duration
	// WarningEnabled delivers the pending-termination notice before the kill.
	WarningEnabled bool
	// LegacyCanceledStatus restores the old "idle timeout reports canceled"
	// behavior. Callers that configure a policy leave it false so an idle kill
	// is reported as timed_out; it exists so an operator can turn the new status
	// off and get exactly the previous reporting back.
	LegacyCanceledStatus bool
}

// timedOutStatus reports the terminal status an idle kill should record.
func (p IdlePolicy) timedOutStatus() Status {
	if p.LegacyCanceledStatus {
		return StatusCanceled
	}
	return StatusTimedOut
}

// OutputOptions controls retained output for a background task.
type OutputOptions struct {
	SpillDir  string
	StoreDir  string
	SessionID string
	TurnID    string
	Command   string
	Argv      []string
	// IdleTimeout enables the no-response watchdog: the process is killed when
	// it stays running but produces no output for this duration. Zero disables.
	IdleTimeout time.Duration
	// IdleGrace delays the kill after the pending-termination notice so the
	// owner can extend the window. Zero means "kill immediately", which is the
	// behavior before this option existed.
	IdleGrace time.Duration
	// IdleWarningEnabled emits that notice. Only meaningful when IdleGrace > 0.
	IdleWarningEnabled bool
}

type OutputReadOptions struct {
	Offset     int64
	LimitBytes int64
	TailLines  int
	Query      string
}

type OutputReadResult struct {
	TaskID     string `json:"task_id"`
	Status     string `json:"status"`
	Output     string `json:"output"`
	OutputPath string `json:"output_path,omitempty"`
	Offset     int64  `json:"offset,omitempty"`
	Bytes      int64  `json:"bytes"`
	TotalBytes int64  `json:"total_bytes"`
	Truncated  bool   `json:"truncated,omitempty"`
	Query      string `json:"query,omitempty"`
	MatchCount int    `json:"match_count,omitempty"`
}

type taskSummary struct {
	ID              string    `json:"id"`
	SessionID       string    `json:"session_id,omitempty"`
	TurnID          string    `json:"turn_id,omitempty"`
	Command         string    `json:"command,omitempty"`
	Argv            []string  `json:"argv,omitempty"`
	StartTime       time.Time `json:"start_time"`
	EndTime         time.Time `json:"end_time,omitempty"`
	Error           string    `json:"error,omitempty"`
	Output          string    `json:"output,omitempty"`
	OutputPath      string    `json:"output_path,omitempty"`
	OutputTruncated bool      `json:"output_truncated,omitempty"`
	OutputBytes     int64     `json:"output_bytes,omitempty"`
	OutputStored    int64     `json:"output_stored,omitempty"`
	OutputLogPath   string    `json:"output_log_path,omitempty"`
	ExitCode        int       `json:"exit_code,omitempty"`
	Status          Status    `json:"status"`
	Notified        bool      `json:"notified,omitempty"`
}

var (
	configureProcessGroup = func(cmd *exec.Cmd) error {
		_ = cmd
		return nil
	}
	killProcessTree = func(cmd *exec.Cmd) error {
		if cmd == nil || cmd.Process == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
)

// NewManager creates a new background manager
func NewManager() *Manager {
	return NewManagerWithStore("")
}

func NewManagerWithStore(storeDir string) *Manager {
	mgr := &Manager{
		tasks:    make(map[string]*Task),
		storeDir: strings.TrimSpace(storeDir),
	}
	mgr.loadStoredTasks()
	return mgr
}

func (m *Manager) loadStoredTasks() {
	if m.storeDir == "" {
		return
	}
	entries, err := os.ReadDir(m.storeDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		summary, err := readTaskSummary(filepath.Join(m.storeDir, entry.Name(), "summary.json"))
		if err != nil {
			continue
		}
		task := taskFromSummary(summary)
		task.SummaryPath = filepath.Join(m.storeDir, entry.Name(), "summary.json")
		if task.OutputLogPath == "" {
			task.OutputLogPath = filepath.Join(m.storeDir, entry.Name(), "output.log")
		}
		if task.Status == StatusRunning {
			task.Status = StatusInterrupted
			task.Error = fmt.Errorf("previous process stopped before background task completed")
			task.EndTime = time.Now()
		}
		if task.Done == nil {
			task.Done = make(chan struct{})
			close(task.Done)
		}
		m.tasks[task.ID] = task
		if task.Status == StatusInterrupted {
			_ = m.saveTaskSummary(task)
		}
	}
}

func readTaskSummary(path string) (taskSummary, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return taskSummary{}, err
	}
	var summary taskSummary
	if err := json.Unmarshal(data, &summary); err != nil {
		return taskSummary{}, err
	}
	return summary, nil
}

func taskFromSummary(summary taskSummary) *Task {
	task := &Task{
		ID:              summary.ID,
		SessionID:       summary.SessionID,
		TurnID:          summary.TurnID,
		Command:         summary.Command,
		Argv:            append([]string{}, summary.Argv...),
		StartTime:       summary.StartTime,
		EndTime:         summary.EndTime,
		Output:          summary.Output,
		OutputPath:      summary.OutputPath,
		OutputTruncated: summary.OutputTruncated,
		OutputBytes:     summary.OutputBytes,
		OutputStored:    summary.OutputStored,
		OutputLogPath:   summary.OutputLogPath,
		ExitCode:        summary.ExitCode,
		Status:          summary.Status,
		Notified:        summary.Notified,
	}
	if summary.Error != "" {
		task.Error = fmt.Errorf("%s", summary.Error)
	}
	return task
}

// Start starts a command in background.
func (m *Manager) Start(id string, cmd *exec.Cmd, timeout time.Duration) (*Task, error) {
	return m.StartWithOptions(id, cmd, timeout, OutputOptions{})
}

// StartWithOptions starts a command in background with bounded output capture.
func (m *Manager) StartWithOptions(id string, cmd *exec.Cmd, timeout time.Duration, opts OutputOptions) (*Task, error) {
	if cmd == nil {
		return nil, fmt.Errorf("missing command")
	}
	storeDir := strings.TrimSpace(opts.StoreDir)
	if storeDir == "" {
		storeDir = m.storeDir
	}
	taskDir := ""
	outputPath := ""
	summaryPath := ""
	if storeDir != "" {
		taskDir = filepath.Join(storeDir, id)
		outputPath = filepath.Join(taskDir, "output.log")
		summaryPath = filepath.Join(taskDir, "summary.json")
		if err := os.MkdirAll(taskDir, 0755); err != nil {
			return nil, err
		}
	}

	baseCtx := context.Background()
	ctx, cancel := context.WithCancel(baseCtx)
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(baseCtx, timeout)
	}

	output := tooling.NewOutputCapture(tooling.CommandOutputOptions{
		SpillDir:    opts.SpillDir,
		OutputPath:  outputPath,
		SpillBytes:  64 << 20,
		SpillPrefix: "background-",
	})
	cmd.Stdout = output
	cmd.Stderr = output

	// Grace and warning come from the caller, and fall back to the manager-wide
	// policy so an operator configuring the watchdog once covers every task.
	// The idle window itself stays per-task: only an explicit idle_timeout arms
	// the watchdog, so no configuration can start killing silent-by-default
	// tasks that never opted in.
	m.mu.RLock()
	policy := m.idlePolicy
	m.mu.RUnlock()
	idleGrace := opts.IdleGrace
	if idleGrace <= 0 {
		idleGrace = policy.Grace
	}
	idleGrace = clampIdleGrace(idleGrace)
	idleWarningEnabled := opts.IdleWarningEnabled || policy.WarningEnabled
	idleWindow := clampIdleWindow(opts.IdleTimeout)

	task := &Task{
		ID:                 id,
		SessionID:          strings.TrimSpace(opts.SessionID),
		TurnID:             strings.TrimSpace(opts.TurnID),
		Command:            strings.TrimSpace(opts.Command),
		Argv:               append([]string{}, opts.Argv...),
		Cmd:                cmd,
		Ctx:                ctx,
		Cancel:             cancel,
		StartTime:          time.Now(),
		Done:               make(chan struct{}),
		OutputLogPath:      outputPath,
		OutputPath:         outputPath,
		SummaryPath:        summaryPath,
		Status:             StatusRunning,
		IdleTimeout:        idleWindow,
		IdleGrace:          idleGrace,
		IdleWarningEnabled: idleWarningEnabled && idleGrace > 0 && idleWindow > 0,
		idleWindow:         idleWindow,
		output:             output,
	}
	if task.Command == "" && len(task.Argv) > 0 {
		task.Command = strings.Join(task.Argv, " ")
	}

	if err := configureProcessGroup(cmd); err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}

	m.mu.Lock()
	m.tasks[id] = task
	saveErr := m.saveTaskSummaryLocked(task)
	if saveErr != nil {
		delete(m.tasks, id)
	}
	m.mu.Unlock()
	if saveErr != nil {
		task.Cancel()
		return nil, saveErr
	}

	go m.waitForTask(task, output)

	return task, nil
}

func (m *Manager) saveTaskSummary(task *Task) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.saveTaskSummaryLocked(task)
}

func (m *Manager) saveTaskSummaryLocked(task *Task) error {
	if task == nil || strings.TrimSpace(task.SummaryPath) == "" {
		return nil
	}
	summary := taskSummary{
		ID:              task.ID,
		SessionID:       task.SessionID,
		TurnID:          task.TurnID,
		Command:         task.Command,
		Argv:            append([]string{}, task.Argv...),
		StartTime:       task.StartTime,
		EndTime:         task.EndTime,
		Error:           errorString(task.Error),
		Output:          task.Output,
		OutputPath:      task.OutputPath,
		OutputTruncated: task.OutputTruncated,
		OutputBytes:     task.OutputBytes,
		OutputStored:    task.OutputStored,
		OutputLogPath:   task.OutputLogPath,
		ExitCode:        task.ExitCode,
		Status:          task.Status,
		Notified:        task.Notified,
	}
	return fsutil.WriteJSONAtomic(task.SummaryPath, summary, 0644)
}

// Get returns a task by ID
func (m *Manager) Get(id string) (*Task, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if task, ok := m.tasks[id]; ok {
		return task, nil
	}
	return nil, fmt.Errorf("task not found: %s", id)
}

// List returns all running tasks
func (m *Manager) List() []*Task {
	m.mu.RLock()
	defer m.mu.RUnlock()

	tasks := make([]*Task, 0, len(m.tasks))
	for _, task := range m.tasks {
		if task.Status == StatusRunning {
			tasks = append(tasks, task)
		}
	}
	return tasks
}

// LastOutputAt reports when the process last wrote output, or the zero time
// when it has not written anything (or when the task was restored from disk and
// no longer has a live capture).
//
// A task that is silent is not necessarily stuck, but the difference between
// "running for 40 minutes" and "silent for 40 minutes" is what makes an idle
// timeout decision legible, so readers that show a running task show both.
func (t *Task) LastOutputAt() time.Time {
	if t == nil || t.output == nil {
		return time.Time{}
	}
	return t.output.LastWrite()
}

// RunningForSession returns the running tasks owned by sessionID.
//
// Manager.List is process-wide, and one Manager serves every conversation, so
// handing its result to a caller that acts for a single session would expose
// other conversations' commands. An empty session id matches nothing: a task
// started without an owner is not any session's business.
func (m *Manager) RunningForSession(sessionID string) []*Task {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	tasks := make([]*Task, 0, len(m.tasks))
	for _, task := range m.tasks {
		if task.Status != StatusRunning {
			continue
		}
		if strings.TrimSpace(task.SessionID) != sessionID {
			continue
		}
		tasks = append(tasks, task)
	}
	// Map iteration is random; a stable order keeps the panel from reshuffling
	// rows between two polls.
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].StartTime.Before(tasks[j].StartTime) })
	return tasks
}

// ErrTaskNotFound and ErrTaskNotRunning let an HTTP layer answer 404 and 409
// without string matching on Cancel's messages.
var (
	ErrTaskNotFound   = errors.New("background task not found")
	ErrTaskNotRunning = errors.New("background task not running")
)

// CancelForSession cancels a running task only when it belongs to sessionID.
//
// It exists because Cancel takes a bare task id: a per-session route that called
// Cancel directly would let any conversation kill any other conversation's
// process. A task belonging to someone else reports not-found rather than
// forbidden, so the endpoint cannot be used to enumerate other sessions' tasks.
func (m *Manager) CancelForSession(sessionID, id string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ErrTaskNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	task, ok := m.tasks[id]
	if !ok || strings.TrimSpace(task.SessionID) != sessionID {
		return ErrTaskNotFound
	}
	if task.Status != StatusRunning {
		return ErrTaskNotRunning
	}
	task.cancelRequested = true
	task.Cancel()
	return nil
}

// Cancel cancels a running task
func (m *Manager) Cancel(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	task, ok := m.tasks[id]
	if !ok {
		return fmt.Errorf("task not found: %s", id)
	}
	if task.Status != StatusRunning {
		return fmt.Errorf("task not running: %s", id)
	}

	task.cancelRequested = true
	task.Cancel()
	return nil
}

// Wait waits for a task to complete
func (m *Manager) Wait(id string) (*Task, error) {
	task, err := m.Get(id)
	if err != nil {
		return nil, err
	}

	<-task.Done
	return task, nil
}

// IsRunning checks if a task is still running
func (m *Manager) IsRunning(id string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	task, ok := m.tasks[id]
	return ok && task.Status == StatusRunning
}

// ReadOutputForSession reads output only when the task belongs to sessionID.
//
// It exists for the same reason as CancelForSession: ReadOutput takes a bare task
// id, and the manager is process-wide, so a per-session HTTP route that called it
// directly would let any conversation read any other conversation's stdout —
// which carries far more than a command line (paths, tokens a script echoed,
// model prompts). A task owned by another session reports ErrTaskNotFound rather
// than a forbidden error, so the endpoint cannot be used to enumerate ids.
//
// The read itself is ReadOutput unchanged: a finished task stays readable,
// because its output.log survives on disk and "what did it print before it died"
// is the question the owner asks after the fact.
func (m *Manager) ReadOutputForSession(sessionID, id string, opts OutputReadOptions) (OutputReadResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return OutputReadResult{}, ErrTaskNotFound
	}
	m.mu.RLock()
	task, ok := m.tasks[id]
	owned := ok && strings.TrimSpace(task.SessionID) == sessionID
	m.mu.RUnlock()
	if !owned {
		return OutputReadResult{}, ErrTaskNotFound
	}
	result, err := m.ReadOutput(id, opts)
	if err != nil {
		// Get's not-found is a plain fmt error, so a task canceled between the
		// ownership check and the read would surface as a 500. Report it through
		// the sentinel the HTTP layer already maps to 404.
		if _, getErr := m.Get(id); getErr != nil {
			return OutputReadResult{}, ErrTaskNotFound
		}
		// A running task that has not written anything yet has an output.log path
		// recorded but no file on disk, so reading it reports ENOENT. That is the
		// "no output yet" state, not a failure: surfacing it as an error would make
		// a perfectly healthy but quiet task look broken in the panel, which is the
		// opposite of what this surface is for. ReadOutput keeps its own behaviour;
		// only this session-scoped entry point interprets the missing file.
		if os.IsNotExist(err) {
			if current, getErr := m.Get(id); getErr == nil {
				task = current
			}
			return OutputReadResult{
				TaskID:     id,
				Status:     string(task.Status),
				OutputPath: outputLogPathOf(task),
			}, nil
		}
		return OutputReadResult{}, err
	}
	return result, nil
}

// outputLogPathOf reports the log file a task writes to, preferring the capture
// path and falling back to the spill/summary path recorded at start.
func outputLogPathOf(task *Task) string {
	if task == nil {
		return ""
	}
	if path := strings.TrimSpace(task.OutputLogPath); path != "" {
		return path
	}
	return strings.TrimSpace(task.OutputPath)
}

func (m *Manager) ReadOutput(id string, opts OutputReadOptions) (OutputReadResult, error) {
	task, err := m.Get(id)
	if err != nil {
		return OutputReadResult{}, err
	}
	path := strings.TrimSpace(task.OutputLogPath)
	if path == "" {
		path = strings.TrimSpace(task.OutputPath)
	}
	if path == "" {
		return OutputReadResult{
			TaskID: id,
			Status: string(task.Status),
			Output: task.Output,
			Bytes:  int64(len([]byte(task.Output))),
		}, nil
	}
	data, total, offset, truncated, matches, err := readTaskOutput(path, opts)
	if err != nil {
		return OutputReadResult{}, err
	}
	return OutputReadResult{
		TaskID:     id,
		Status:     string(task.Status),
		Output:     data,
		OutputPath: path,
		Offset:     offset,
		Bytes:      int64(len([]byte(data))),
		TotalBytes: total,
		Truncated:  truncated,
		Query:      strings.TrimSpace(opts.Query),
		MatchCount: matches,
	}, nil
}

func readTaskOutput(path string, opts OutputReadOptions) (string, int64, int64, bool, int, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", 0, 0, false, 0, err
	}
	total := info.Size()
	limit := opts.LimitBytes
	if limit <= 0 {
		limit = 32 << 10
	}
	if limit > 512<<10 {
		limit = 512 << 10
	}
	query := strings.TrimSpace(opts.Query)
	if query != "" {
		return searchTaskOutput(path, query, limit, total)
	}
	if opts.TailLines > 0 {
		return tailTaskOutput(path, opts.TailLines, limit, total)
	}
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	file, err := os.Open(path)
	if err != nil {
		return "", total, offset, false, 0, err
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return "", total, offset, false, 0, err
	}
	buf := make([]byte, limit)
	n, err := file.Read(buf)
	if err != nil && !errorsIsEOF(err) {
		return "", total, offset, false, 0, err
	}
	return string(buf[:n]), total, offset, offset+int64(n) < total, 0, nil
}

func searchTaskOutput(path, query string, limit, total int64) (string, int64, int64, bool, int, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", total, 0, false, 0, err
	}
	defer file.Close()
	var builder strings.Builder
	scanner := bufio.NewScanner(file)
	matches := 0
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.Contains(strings.ToLower(line), strings.ToLower(query)) {
			continue
		}
		matches++
		if int64(builder.Len()+len(line)+1) <= limit {
			builder.WriteString(line)
			builder.WriteByte('\n')
		}
	}
	if err := scanner.Err(); err != nil {
		return "", total, 0, false, matches, err
	}
	return strings.TrimRight(builder.String(), "\n"), total, 0, matches > 0 && int64(builder.Len()) >= limit, matches, nil
}

func tailTaskOutput(path string, lines int, limit, total int64) (string, int64, int64, bool, int, error) {
	if lines <= 0 {
		lines = 20
	}
	if lines > 500 {
		lines = 500
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", total, 0, false, 0, err
	}
	text := strings.TrimRight(string(data), "\n")
	parts := strings.Split(text, "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	out := strings.Join(parts, "\n")
	truncated := false
	if int64(len([]byte(out))) > limit {
		runes := []rune(out)
		for len([]byte(string(runes))) > int(limit) && len(runes) > 0 {
			runes = runes[1:]
			truncated = true
		}
		out = string(runes)
	}
	offset := total - int64(len([]byte(out)))
	if offset < 0 {
		offset = 0
	}
	return out, total, offset, truncated, 0, nil
}

func errorsIsEOF(err error) bool {
	return err == nil || err == io.EOF
}

// Notification represents a background task notification
type Notification struct {
	TaskID string `json:"task_id"`
	// SessionID is the owning conversation. PeekNotificationsForSession needs
	// it: without the owner a shared Manager cannot tell whose output it holds.
	SessionID string `json:"session_id,omitempty"`
	Status    string `json:"status"`
	Result    string `json:"result"`
	Error     string `json:"error,omitempty"`
	// GraceSeconds is set on an idle warning: how long the owner has to extend
	// the window before the process is terminated.
	GraceSeconds int `json:"grace_seconds,omitempty"`
	// IdleTimeoutSeconds is set on an idle warning: the silence window that
	// expired, so the notice can state what actually happened.
	IdleTimeoutSeconds int `json:"idle_timeout_seconds,omitempty"`
}

// SetIdleWarningHandler installs the pre-termination callback. It fires at most
// once per task, from its own goroutine, and never replaces the completion
// notification: a warned task that is later killed still reports its terminal
// status through onComplete.
func (m *Manager) SetIdleWarningHandler(handler func(Notification)) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.onIdleWarning = handler
	m.mu.Unlock()
}

// SetIdlePolicy installs the watchdog defaults for tasks started without
// explicit idle options. Callers apply this from configuration; the zero value
// means "behave exactly as before this policy existed".
func (m *Manager) SetIdlePolicy(policy IdlePolicy) {
	if m == nil {
		return
	}
	// A notice without a window to react in is just noise, and the window must
	// stay bounded, so both are normalized here rather than trusted from config.
	if policy.Grace > maxIdleGrace {
		logger.Warnf("background idle grace %s exceeds the %s ceiling; clamping so the watchdog still terminates", policy.Grace, maxIdleGrace)
	}
	policy.Grace = clampIdleGrace(policy.Grace)
	if policy.Grace <= 0 {
		policy.WarningEnabled = false
	}
	m.mu.Lock()
	m.idlePolicy = policy
	m.mu.Unlock()
}

// IdlePolicy reports the installed watchdog defaults.
func (m *Manager) IdlePolicy() IdlePolicy {
	if m == nil {
		return IdlePolicy{}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.idlePolicy
}

// SetCompletionHandler installs the completion callback. It is called once per
// finished task, from a goroutine so a slow handler cannot stall the waiter.
func (m *Manager) SetCompletionHandler(handler func(Notification)) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.onComplete = handler
	m.mu.Unlock()
}

// PeekNotifications previews completed task notifications without acknowledging them.
func (m *Manager) PeekNotifications() []Notification {
	return m.PeekNotificationsForSession("")
}

// PeekNotificationsForSession previews notifications owed to one conversation.
// An empty sessionID returns every owner's notifications.
//
// The filter is not cosmetic. One Manager is shared by all conversations, so an
// unfiltered peek hands a session another session's task output — the model then
// reasons about work it never started.
func (m *Manager) PeekNotificationsForSession(sessionID string) []Notification {
	m.mu.RLock()
	defer m.mu.RUnlock()

	sessionID = strings.TrimSpace(sessionID)
	var notifs []Notification
	for id, task := range m.tasks {
		if task.Status == StatusRunning || task.Notified {
			continue
		}
		if sessionID != "" && strings.TrimSpace(task.SessionID) != sessionID {
			continue
		}

		result := task.Output
		if len(result) > 500 {
			result = result[:500]
		}
		if task.OutputTruncated && task.OutputPath != "" {
			result = fmt.Sprintf("%s\n[full output: %s]", result, task.OutputPath)
		}
		notifs = append(notifs, Notification{
			TaskID:             id,
			SessionID:          task.SessionID,
			Status:             string(task.Status),
			Result:             result,
			Error:              errorString(task.Error),
			GraceSeconds:       idleGraceSeconds(task),
			IdleTimeoutSeconds: idleWindowSeconds(task),
		})
	}
	// Map iteration is random; a stable order keeps transcripts comparable.
	sort.Slice(notifs, func(i, j int) bool { return notifs[i].TaskID < notifs[j].TaskID })
	return notifs
}

// PendingIdleWarningsForSession reports tasks the watchdog has warned about but
// not yet killed. They are running tasks, so they cannot travel through
// PeekNotificationsForSession (which only reports terminal states); this is the
// separate channel that lets a session that is already working find out that a
// job is one grace window away from being terminated.
func (m *Manager) PendingIdleWarningsForSession(sessionID string) []Notification {
	m.mu.RLock()
	defer m.mu.RUnlock()

	sessionID = strings.TrimSpace(sessionID)
	var notifs []Notification
	for id, task := range m.tasks {
		if task.Status != StatusRunning || !task.idleWarned || task.idleWarningAcked {
			continue
		}
		if sessionID != "" && strings.TrimSpace(task.SessionID) != sessionID {
			continue
		}
		notifs = append(notifs, Notification{
			TaskID:             id,
			SessionID:          task.SessionID,
			Status:             string(StatusIdleWarning),
			GraceSeconds:       int(task.IdleGrace / time.Second),
			IdleTimeoutSeconds: int(task.idleWindow / time.Second),
		})
	}
	sort.Slice(notifs, func(i, j int) bool { return notifs[i].TaskID < notifs[j].TaskID })
	return notifs
}

// AckIdleWarnings marks pending-termination notices as seen. It is separate
// from AckNotifications on purpose: acknowledging a warning must not mark the
// task's eventual terminal result as already delivered.
func (m *Manager) AckIdleWarnings(notifs []Notification) {
	if m == nil || len(notifs) == 0 {
		return
	}
	ids := make(map[string]struct{}, len(notifs))
	for _, notif := range notifs {
		if notif.TaskID != "" {
			ids[notif.TaskID] = struct{}{}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, task := range m.tasks {
		if _, ok := ids[id]; ok && task.Status == StatusRunning {
			task.idleWarningAcked = true
		}
	}
}

// IdleWarningPending reports whether the watchdog has announced a pending
// termination for a running task and is counting down its grace window.
func (m *Manager) IdleWarningPending(id string) bool {
	return m.IdleWarningState(id).Pending
}

// IdleWarningState reports the pre-termination notice state of one running task.
//
// Pending alone is not enough to act on: an owner looking at "about to be
// terminated" needs to know how long is left before the kill and whether the
// notice was even delivered, otherwise the only options are guess or wait. The
// grace deadline is a private field because it moves (beginIdleWarning opens it,
// ExtendIdle clears it, fresh output during the window cancels it), so it is
// read under the lock here rather than by exporting the field.
type IdleWarningState struct {
	// Pending is true between the notice and the terminal kill, or until fresh
	// output cancels it.
	Pending bool
	// GraceEndsAt is when the process is killed. Zero unless Pending.
	GraceEndsAt time.Time
	// Grace is the configured reaction window, whether or not it is running now.
	Grace time.Duration
	// WarningEnabled reports whether a notice would be delivered at all. Grace
	// without a notice still kills, so "how much time do I have" has to be read
	// together with "will I be told".
	WarningEnabled bool
}

func (m *Manager) IdleWarningState(id string) IdleWarningState {
	if m == nil {
		return IdleWarningState{}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	task, ok := m.tasks[id]
	if !ok {
		return IdleWarningState{}
	}
	state := IdleWarningState{
		Grace:          task.IdleGrace,
		WarningEnabled: task.IdleWarningEnabled,
	}
	if task.Status == StatusRunning && task.idleWarned {
		state.Pending = true
		state.GraceEndsAt = task.idleGraceEndsAt
	}
	return state
}

// AckNotifications marks the provided notifications as delivered.
func (m *Manager) AckNotifications(notifs []Notification) {
	if len(notifs) == 0 {
		return
	}

	ackIDs := make(map[string]struct{}, len(notifs))
	for _, notif := range notifs {
		if notif.TaskID != "" {
			ackIDs[notif.TaskID] = struct{}{}
		}
	}
	if len(ackIDs) == 0 {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for id, task := range m.tasks {
		if _, ok := ackIDs[id]; ok {
			task.Notified = true
			_ = m.saveTaskSummaryLocked(task)
		}
	}
}

// Drain drains completed task notifications.
func (m *Manager) Drain() []Notification {
	notifs := m.PeekNotifications()
	m.AckNotifications(notifs)
	return notifs
}

func (m *Manager) waitForTask(task *Task, output *tooling.OutputCapture) {
	ctxDone := make(chan struct{})
	go func() {
		select {
		case <-task.Ctx.Done():
			m.mu.Lock()
			running := task.Status == StatusRunning
			if running {
				task.cancelRequested = true
			}
			m.mu.Unlock()

			if running && task.Cmd != nil && task.Cmd.Process != nil {
				if err := killProcessTree(task.Cmd); err != nil {
					_ = task.Cmd.Process.Kill()
				}
			}
		case <-ctxDone:
		}
	}()

	// No-response (idle) watchdog: when IdleTimeout > 0, the process is killed if
	// it stays running but produces no output for that long. Long-running
	// services that keep writing to their log are never killed; a hung process
	// that stopped producing output gets reaped even without a total wall-clock
	// timeout. This is the "no-response timeout" semantic, distinct from the
	// total-process timeout applied via ctx above.
	//
	// When a grace window is configured the watchdog announces the pending kill
	// first and only terminates after the window elapses. That is the whole point
	// of the split: before, reaching the idle threshold killed immediately, so
	// the owner's wake arrived after the process was already dead and there was
	// nothing left for it to take over.
	idleDone := make(chan struct{})
	if task.IdleTimeout > 0 {
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctxDone:
					return
				case <-idleDone:
					return
				case <-ticker.C:
					m.mu.Lock()
					running := task.Status == StatusRunning
					if !running {
						m.mu.Unlock()
						return
					}
					now := time.Now()
					warned := task.idleWarned
					graceEndsAt := task.idleGraceEndsAt
					window := task.idleWindow
					if window <= 0 {
						window = task.IdleTimeout
					}
					grace := task.IdleGrace
					warningEnabled := task.IdleWarningEnabled
					m.mu.Unlock()

					last := output.LastWrite()
					if last.IsZero() {
						continue
					}

					// Fresh output during the grace window means the process was
					// only quiet, not stuck: drop the pending termination and keep
					// measuring from the new write.
					if warned {
						if last.After(graceEndsAt.Add(-grace)) {
							m.mu.Lock()
							task.idleWarned = false
							task.idleGraceEndsAt = time.Time{}
							m.mu.Unlock()
							continue
						}
						if now.Before(graceEndsAt) {
							continue
						}
						m.terminateIdleTask(task)
						return
					}

					baseline := last
					m.mu.RLock()
					resetAt := task.idleResetAt
					m.mu.RUnlock()
					if resetAt.After(baseline) {
						baseline = resetAt
					}
					if now.Sub(baseline) < window {
						continue
					}

					if warningEnabled && grace > 0 {
						notification, handler, ok := m.beginIdleWarning(task, now, window, grace)
						if !ok {
							continue
						}
						if handler != nil {
							go handler(notification)
						}
						continue
					}

					m.terminateIdleTask(task)
					return
				}
			}
		}()
	}

	err := task.Cmd.Wait()
	close(ctxDone)
	close(idleDone)
	_ = output.Close()
	outputResult := output.Result()

	// Read the policy before taking the write lock: IdlePolicy takes the read
	// lock itself, and this is the only place the terminal status needs it.
	m.mu.RLock()
	timedOutStatus := m.idlePolicy.timedOutStatus()
	m.mu.RUnlock()

	m.mu.Lock()
	task.Output = outputResult.ModelText()
	task.OutputPath = outputResult.FilePath
	task.OutputTruncated = outputResult.Truncated
	task.OutputBytes = outputResult.Bytes
	task.OutputStored = outputResult.StoredBytes
	task.Error = err
	task.EndTime = time.Now()
	task.ExitCode = 0
	if err != nil && task.Cmd != nil && task.Cmd.ProcessState != nil {
		task.ExitCode = task.Cmd.ProcessState.ExitCode()
	}

	if task.idleTimedOut {
		task.Error = idleTimeoutError(task)
	}

	switch {
	case task.idleTimedOut:
		// An idle kill is reported as timed_out, not canceled: nobody asked for
		// this stop, and calling it canceled told owners their job was cancelled
		// when the watchdog ended it. The legacy switch keeps the old status for
		// deployments that turn the new behavior off.
		task.Status = timedOutStatus
	case task.cancelRequested || (task.Ctx != nil && task.Ctx.Err() != nil):
		task.Status = StatusCanceled
	case err != nil:
		task.Status = StatusError
	default:
		task.Status = StatusCompleted
	}
	_ = m.saveTaskSummaryLocked(task)
	handler := m.onComplete
	finished := Notification{
		TaskID:             task.ID,
		SessionID:          task.SessionID,
		Status:             string(task.Status),
		Result:             task.Output,
		Error:              errorString(task.Error),
		IdleTimeoutSeconds: idleWindowSeconds(task),
		GraceSeconds:       idleGraceSeconds(task),
	}
	if len(finished.Result) > 500 {
		finished.Result = finished.Result[:500]
	}
	m.mu.Unlock()

	close(task.Done)
	task.Cancel()

	// Announce after the terminal state is durable and the lock is released, so
	// a handler that reads the manager cannot deadlock and never sees a task
	// that is still "running".
	if handler != nil {
		go handler(finished)
	}
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// idleWindowSeconds reports the silence window a task is measured against, in
// whole seconds, for notification payloads.
func idleWindowSeconds(task *Task) int {
	if task == nil {
		return 0
	}
	window := task.idleWindow
	if window <= 0 {
		window = task.IdleTimeout
	}
	return int(window / time.Second)
}

// idleGraceSeconds reports the grace window that was actually offered: zero
// unless the pre-termination notice was really sent, so a wake never claims a
// window the owner could never have reacted to.
func idleGraceSeconds(task *Task) int {
	if task == nil || !task.idleWarned {
		return 0
	}
	return int(task.IdleGrace / time.Second)
}

// idleTimeoutError describes how the idle watchdog ended the task. The message
// has to say "silent timeout" rather than just "stopped": the previous single
// error string and the shared canceled status left an owner unable to tell a
// watchdog kill from their own cancel.
func idleTimeoutError(task *Task) error {
	if task == nil {
		return fmt.Errorf("background task terminated: idle timeout")
	}
	window := task.idleWindow
	if window <= 0 {
		window = task.IdleTimeout
	}
	if task.IdleGrace <= 0 {
		// Unchanged legacy wording: with no grace window this is exactly the old
		// "reached the threshold, killed immediately" path.
		return fmt.Errorf("background task killed: no output for %s (idle timeout)", window)
	}
	if task.idleWarned {
		return fmt.Errorf("background task terminated: silent for %s (idle timeout). A pre-termination notice was sent and the %s grace window elapsed without an extension", window, task.IdleGrace)
	}
	// Grace configured but the notice was not delivered: do not claim a notice the
	// owner never received.
	return fmt.Errorf("background task terminated: silent for %s (idle timeout); the %s grace window elapsed silently (notice disabled)", window, task.IdleGrace)
}

// beginIdleWarning opens the grace window and returns the notice to deliver.
// It reports false when another goroutine already warned the task, which is
// what keeps "about to terminate" from firing twice for one task.
func (m *Manager) beginIdleWarning(task *Task, now time.Time, window, grace time.Duration) (Notification, func(Notification), bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if task == nil || task.Status != StatusRunning || task.idleWarned {
		return Notification{}, nil, false
	}
	task.idleWarned = true
	task.idleWindow = window
	task.idleGraceEndsAt = now.Add(grace)
	return Notification{
		TaskID:             task.ID,
		SessionID:          task.SessionID,
		Status:             string(StatusIdleWarning),
		GraceSeconds:       int(grace / time.Second),
		IdleTimeoutSeconds: int(window / time.Second),
	}, m.onIdleWarning, true
}

// terminateIdleTask kills a task the watchdog gave up on and records why, so
// the terminal status becomes timed_out instead of canceled.
func (m *Manager) terminateIdleTask(task *Task) {
	if task == nil {
		return
	}
	m.mu.Lock()
	if task.Status != StatusRunning {
		m.mu.Unlock()
		return
	}
	task.idleTimedOut = true
	task.cancelRequested = true
	m.mu.Unlock()

	if task.Cmd != nil && task.Cmd.Process != nil {
		if err := killProcessTree(task.Cmd); err != nil {
			_ = task.Cmd.Process.Kill()
		}
	}
}

// IdleExtension reports the outcome of a successful ExtendIdle call.
type IdleExtension struct {
	TaskID     string        `json:"task_id"`
	IdleWindow time.Duration `json:"-"`
	Grace      time.Duration `json:"-"`
}

// ExtendIdle restarts the idle clock of a running task, which is how an owner
// takes over a task the watchdog was about to kill. It clears a pending
// warning so the task gets a full window instead of dying on the notice's
// already-running deadline.
//
// Extending is deliberately narrow: only a running task that actually has an
// idle window can be extended (there is nothing to reset otherwise), and the
// clock only ever moves forward. A task that has already been silent for
// longer than its window cannot be revived by an extension that claims it was
// recently alive.
func (m *Manager) ExtendIdle(id string, extend time.Duration) (IdleExtension, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	task, ok := m.tasks[id]
	if !ok {
		return IdleExtension{}, fmt.Errorf("task not found: %s", id)
	}
	if task.Status != StatusRunning {
		return IdleExtension{}, fmt.Errorf("task not running: %s (status %s)", id, task.Status)
	}
	if task.IdleTimeout <= 0 {
		return IdleExtension{}, fmt.Errorf("task has no idle timeout to extend: %s", id)
	}

	window := task.idleWindow
	if window <= 0 {
		window = task.IdleTimeout
	}
	if extend > 0 {
		window = clampIdleWindow(extend)
	}
	task.idleWindow = window
	if now := time.Now(); now.After(task.idleResetAt) {
		task.idleResetAt = now
	}
	task.idleWarned = false
	task.idleWarningAcked = false
	task.idleGraceEndsAt = time.Time{}

	return IdleExtension{TaskID: task.ID, IdleWindow: window, Grace: task.IdleGrace}, nil
}
