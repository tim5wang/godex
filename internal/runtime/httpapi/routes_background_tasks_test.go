package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/core/background"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/services/backend"
)

// newBackgroundTaskTestServer builds a service with its real shared
// dependencies (so the background manager is the one the tool would use) and a
// mux registered exactly like the production one, except that the principal is
// supplied by the caller.
func newBackgroundTaskTestServer(t *testing.T, cfgOwner memory.Owner) (*backend.Service, *agent.SharedDependencies, *http.ServeMux, *memory.Owner) {
	t.Helper()
	cfg := newTestConfig(t)
	shared := agent.NewSharedDependencies(cfg)
	service := backend.NewService(cfg, shared, nil)
	// The service owns writers that outlive the last assertion: a lazily opened
	// SQLite store under cfg.StateDir plus per-session goroutines flushing
	// checkpoints. Leaving either running races t.TempDir's RemoveAll, which fails
	// as "directory not empty" — naming the directory rather than the cause, and
	// appearing to blame whichever test finished last. Same drain the rest of the
	// package uses.
	t.Cleanup(func() {
		_ = service.CancelIdleSessions(context.Background())
		_ = service.CloseWorkContexts()
	})
	owner := cfgOwner
	mux := http.NewServeMux()
	registerWorkflowRoutes(mux, service, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := memory.WithOwner(r.Context(), owner)
			principal := identity.NewPrincipal(owner.TenantID, owner.UserID, "", identity.KindUser, identity.EntitlementCenterExecution)
			next.ServeHTTP(w, r.WithContext(WithPrincipal(ctx, principal)))
		})
	})
	return service, shared, mux, &owner
}

// stopTaskOnCleanup cancels a task at cleanup time and waits for it to reach a
// terminal state. Cancelling alone is not enough: the manager writes the task
// summary from the task's own goroutine, so a cleanup that returned immediately
// could race t.TempDir's RemoveAll ("directory not empty").
func stopTaskOnCleanup(t *testing.T, manager *background.Manager, task *background.Task) {
	t.Helper()
	t.Cleanup(func() {
		_ = manager.Cancel(task.ID)
		select {
		case <-task.Done:
		case <-time.After(10 * time.Second):
			t.Errorf("background task %s did not finish before cleanup", task.ID)
		}
	})
}

// TestBackgroundTasksAreVisibleOnlyToTheirOwnSession pins the isolation
// requirement: one Manager serves every conversation, so a route that returned
// List() would publish other sessions' command lines (and their existence) to
// any authenticated caller.
func TestBackgroundTasksAreVisibleOnlyToTheirOwnSession(t *testing.T) {
	owner := memory.Owner{TenantID: "tenant", UserID: "owner"}
	service, shared, mux, _ := newBackgroundTaskTestServer(t, owner)
	ctx := memory.WithOwner(t.Context(), owner)
	locatorA := backend.SessionLocator{Channel: "web", Key: "own-a"}
	locatorB := backend.SessionLocator{Channel: "web", Key: "own-b"}
	openedA, err := service.OpenSession(ctx, locatorA)
	if err != nil {
		t.Fatal(err)
	}
	openedB, err := service.OpenSession(ctx, locatorB)
	if err != nil {
		t.Fatal(err)
	}
	manager := shared.BackgroundManager()
	if manager == nil {
		t.Fatal("shared dependencies must carry a background manager")
	}
	// These tests exercise the read/cancel surface, not the wake routing: the
	// production completion handler opens a turn in the owning session, which
	// writes session state from the task's goroutine while the test is tearing its
	// temp dir down. Detaching it keeps the assertions about this route and its
	// isolation, and removes a cleanup race that is not part of the behavior under
	// test (that path has its own tests in background_completion_test.go).
	manager.SetCompletionHandler(nil)
	manager.SetIdleWarningHandler(nil)

	start := func(id, sessionID, script string, idle time.Duration) *background.Task {
		t.Helper()
		task, err := manager.StartWithOptions(id, exec.Command("sh", "-c", script), 0, background.OutputOptions{
			SessionID:   sessionID,
			Command:     script,
			IdleTimeout: idle,
		})
		if err != nil {
			t.Fatalf("start %s: %v", id, err)
		}
		stopTaskOnCleanup(t, manager, task)
		return task
	}
	start("bg-a", openedA.SessionID, "echo hello-a; sleep 30", time.Minute)
	start("bg-b", openedB.SessionID, "echo hello-b; sleep 30", 0)

	// Output is written by the child process, not by Start, so wait for the
	// capture to record a write instead of sleeping a fixed guess.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		seen := false
		for _, task := range manager.RunningForSession(openedA.SessionID) {
			if !task.LastOutputAt().IsZero() {
				seen = true
			}
		}
		if seen {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sessions/"+openedA.SessionID+"/background-tasks", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", response.Code, response.Body)
	}
	raw := response.Body.String()
	if !strings.Contains(raw, "bg-a") {
		t.Fatalf("own task missing from response: %s", raw)
	}
	if strings.Contains(raw, "bg-b") || strings.Contains(raw, "hello-b") {
		t.Fatalf("another session's task leaked into the response: %s", raw)
	}
	// The tool accepts an env map; echoing it would publish secrets into an HTTP
	// response, so the view must not carry the field at all.
	if strings.Contains(raw, `"env"`) {
		t.Fatalf("background task view must not serialize env: %s", raw)
	}
	var items []struct {
		ID                 string   `json:"id"`
		Command            string   `json:"command"`
		Argv               []string `json:"argv"`
		Status             string   `json:"status"`
		StartedAt          string   `json:"started_at"`
		RunningSeconds     int      `json:"running_seconds"`
		LastOutputAt       string   `json:"last_output_at"`
		IdleTimeoutSeconds int      `json:"idle_timeout_seconds"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode: %v (%s)", err, raw)
	}
	if len(items) != 1 {
		t.Fatalf("expected exactly the caller's own task, got %+v", items)
	}
	item := items[0]
	if item.ID != "bg-a" || item.Status != string(background.StatusRunning) {
		t.Fatalf("unexpected task row: %+v", item)
	}
	if item.StartedAt == "" || item.RunningSeconds < 0 {
		t.Fatalf("started_at/running_seconds must describe the task's age: %+v", item)
	}
	if item.IdleTimeoutSeconds != 60 {
		t.Fatalf("idle_timeout_seconds = %d, want 60", item.IdleTimeoutSeconds)
	}
	if item.LastOutputAt == "" {
		t.Fatalf("last_output_at must report the last write once the child has produced output: %+v", item)
	}

	// A session with nothing running shows an explicit empty list, not a null and
	// not someone else's work.
	other, err := service.OpenSession(ctx, backend.SessionLocator{Channel: "web", Key: "own-empty"})
	if err != nil {
		t.Fatal(err)
	}
	empty := httptest.NewRecorder()
	mux.ServeHTTP(empty, httptest.NewRequest(http.MethodGet, "/sessions/"+other.SessionID+"/background-tasks", nil))
	if empty.Code != http.StatusOK || strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Fatalf("empty session = %d %s, want 200 []", empty.Code, empty.Body)
	}
}

// TestBackgroundTaskCancelIsScopedToTheOwningSession is the write half of the
// isolation: the cancel route takes a bare task id, so an unscoped version would
// let any conversation kill another conversation's process.
func TestBackgroundTaskCancelIsScopedToTheOwningSession(t *testing.T) {
	owner := memory.Owner{TenantID: "tenant", UserID: "owner"}
	service, shared, mux, _ := newBackgroundTaskTestServer(t, owner)
	ctx := memory.WithOwner(t.Context(), owner)
	openedA, err := service.OpenSession(ctx, backend.SessionLocator{Channel: "web", Key: "cancel-a"})
	if err != nil {
		t.Fatal(err)
	}
	openedB, err := service.OpenSession(ctx, backend.SessionLocator{Channel: "web", Key: "cancel-b"})
	if err != nil {
		t.Fatal(err)
	}
	manager := shared.BackgroundManager()
	task, err := manager.StartWithOptions("bg-owned", exec.Command("sh", "-c", "sleep 30"), 0,
		background.OutputOptions{SessionID: openedA.SessionID, Command: "sleep 30"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	stopTaskOnCleanup(t, manager, task)

	foreign := httptest.NewRecorder()
	mux.ServeHTTP(foreign, httptest.NewRequest(http.MethodPost, "/sessions/"+openedB.SessionID+"/background-tasks/bg-owned/cancel", nil))
	if foreign.Code != http.StatusNotFound {
		t.Fatalf("cancel from a foreign session = %d, want 404: %s", foreign.Code, foreign.Body)
	}
	if !manager.IsRunning(task.ID) {
		t.Fatal("a foreign session must not be able to stop another session's task")
	}

	unknown := httptest.NewRecorder()
	mux.ServeHTTP(unknown, httptest.NewRequest(http.MethodPost, "/sessions/"+openedA.SessionID+"/background-tasks/bg-missing/cancel", nil))
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("cancel of an unknown task = %d, want 404: %s", unknown.Code, unknown.Body)
	}

	own := httptest.NewRecorder()
	mux.ServeHTTP(own, httptest.NewRequest(http.MethodPost, "/sessions/"+openedA.SessionID+"/background-tasks/bg-owned/cancel", nil))
	if own.Code != http.StatusOK {
		t.Fatalf("owner cancel = %d, want 200: %s", own.Code, own.Body)
	}
	waitDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(waitDeadline) && manager.IsRunning(task.ID) {
		time.Sleep(20 * time.Millisecond)
	}
	if manager.IsRunning(task.ID) {
		t.Fatal("owner cancel must actually stop the task")
	}

	// Cancelling twice is a conflict, not a second kill.
	again := httptest.NewRecorder()
	mux.ServeHTTP(again, httptest.NewRequest(http.MethodPost, "/sessions/"+openedA.SessionID+"/background-tasks/bg-owned/cancel", nil))
	if again.Code != http.StatusNotFound && again.Code != http.StatusConflict {
		t.Fatalf("cancel of a finished task = %d, want 404/409: %s", again.Code, again.Body)
	}
}

// TestBackgroundTasksFailClosedWithoutPrincipal: the route must not be readable
// when no principal reached it (a misconfigured middleware chain), because the
// payload is another conversation's command lines.
func TestBackgroundTasksFailClosedWithoutPrincipal(t *testing.T) {
	cfg := newTestConfig(t)
	shared := agent.NewSharedDependencies(cfg)
	service := backend.NewService(cfg, shared, nil)
	t.Cleanup(func() {
		_ = service.CancelIdleSessions(context.Background())
		_ = service.CloseWorkContexts()
	})
	owner := memory.Owner{TenantID: "tenant", UserID: "owner"}
	opened, err := service.OpenSession(memory.WithOwner(t.Context(), owner), backend.SessionLocator{Channel: "web", Key: "no-principal"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	// A protected chain that authenticates nothing: this is the failure mode the
	// gate exists to catch.
	registerWorkflowRoutes(mux, service, func(next http.Handler) http.Handler { return next })

	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sessions/"+opened.SessionID+"/background-tasks", nil))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 when no principal is attached: %s", response.Code, response.Body)
	}
}

// TestBackgroundTasksAreScopedToTheSessionOwner: another desktop owner must not
// read a session's tasks even with a valid principal.
func TestBackgroundTasksAreScopedToTheSessionOwner(t *testing.T) {
	owner := memory.Owner{TenantID: "tenant", UserID: "owner"}
	service, shared, mux, principalOwner := newBackgroundTaskTestServer(t, owner)
	ctx := memory.WithOwner(t.Context(), owner)
	opened, err := service.OpenSession(ctx, backend.SessionLocator{Channel: "web", Key: "owner-scope"})
	if err != nil {
		t.Fatal(err)
	}
	manager := shared.BackgroundManager()
	task, err := manager.StartWithOptions("bg-owner", exec.Command("sh", "-c", "sleep 30"), 0,
		background.OutputOptions{SessionID: opened.SessionID, Command: "sleep 30"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	stopTaskOnCleanup(t, manager, task)

	*principalOwner = memory.Owner{TenantID: "tenant", UserID: "peer"}
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sessions/"+opened.SessionID+"/background-tasks", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("peer read = %d, want 404: %s", response.Code, response.Body)
	}
	if strings.Contains(response.Body.String(), "bg-owner") {
		t.Fatalf("peer learned a task id: %s", response.Body)
	}
}

// waitForTaskOutput blocks until the task's capture has recorded `want`, so the
// assertions below do not race the child process that writes it.
func waitForTaskOutput(t *testing.T, manager *background.Manager, sessionID, taskID, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, task := range manager.RunningForSession(sessionID) {
			if task.ID != taskID {
				continue
			}
			if result, err := manager.ReadOutput(taskID, background.OutputReadOptions{TailLines: 50}); err == nil && strings.Contains(result.Output, want) {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("task %s never produced %q", taskID, want)
}

// TestBackgroundTaskOutputBelongsToItsSession pins the read-side isolation for
// the output route. Unlike the list route, a leak here is not metadata: the body
// would be the other conversation's stdout, which is where tokens a script echoed
// and the commands' file paths land. The assertion therefore checks both the
// status (404, not 403 — see statusForBackgroundTaskError) and that no byte of
// the other task's output appears in the body.
func TestBackgroundTaskOutputBelongsToItsSession(t *testing.T) {
	owner := memory.Owner{TenantID: "tenant", UserID: "owner"}
	service, shared, mux, _ := newBackgroundTaskTestServer(t, owner)
	ctx := memory.WithOwner(t.Context(), owner)
	openedA, err := service.OpenSession(ctx, backend.SessionLocator{Channel: "web", Key: "out-a"})
	if err != nil {
		t.Fatal(err)
	}
	openedB, err := service.OpenSession(ctx, backend.SessionLocator{Channel: "web", Key: "out-b"})
	if err != nil {
		t.Fatal(err)
	}
	manager := shared.BackgroundManager()
	if manager == nil {
		t.Fatal("shared dependencies must carry a background manager")
	}
	manager.SetCompletionHandler(nil)
	manager.SetIdleWarningHandler(nil)

	taskA, err := manager.StartWithOptions("bg-out-a", exec.Command("sh", "-c", "printf 'alpha-only-line\\n'; sleep 30"), 0,
		background.OutputOptions{SessionID: openedA.SessionID, Command: "printf alpha"})
	if err != nil {
		t.Fatalf("start a: %v", err)
	}
	stopTaskOnCleanup(t, manager, taskA)
	waitForTaskOutput(t, manager, openedA.SessionID, "bg-out-a", "alpha-only-line")

	// The owner reads its own output.
	own := httptest.NewRecorder()
	mux.ServeHTTP(own, httptest.NewRequest(http.MethodGet, "/sessions/"+openedA.SessionID+"/background-tasks/bg-out-a/output?tail_lines=50", nil))
	if own.Code != http.StatusOK {
		t.Fatalf("owner output read = %d, want 200: %s", own.Code, own.Body)
	}
	var payload struct {
		TaskID     string `json:"task_id"`
		Status     string `json:"status"`
		Output     string `json:"output"`
		OutputPath string `json:"output_path"`
		Offset     int64  `json:"offset"`
		Bytes      int64  `json:"bytes"`
		TotalBytes int64  `json:"total_bytes"`
		Truncated  bool   `json:"truncated"`
	}
	if err := json.Unmarshal(own.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v (%s)", err, own.Body)
	}
	if !strings.Contains(payload.Output, "alpha-only-line") {
		t.Fatalf("owner output missing: %+v", payload)
	}
	if payload.TaskID != "bg-out-a" || payload.Status != string(background.StatusRunning) {
		t.Fatalf("unexpected identity/status: %+v", payload)
	}
	// The panel needs these three to say "there is more you have not seen" and
	// "the full log is here", so the contract is asserted rather than assumed.
	if payload.OutputPath == "" || payload.TotalBytes == 0 || payload.Bytes == 0 {
		t.Fatalf("output_path/total_bytes/bytes must describe the read: %+v", payload)
	}

	// Another session asking for the same task id gets a 404 and no output.
	foreign := httptest.NewRecorder()
	mux.ServeHTTP(foreign, httptest.NewRequest(http.MethodGet, "/sessions/"+openedB.SessionID+"/background-tasks/bg-out-a/output?tail_lines=50", nil))
	if foreign.Code != http.StatusNotFound {
		t.Fatalf("foreign output read = %d, want 404: %s", foreign.Code, foreign.Body)
	}
	if strings.Contains(foreign.Body.String(), "alpha-only-line") {
		t.Fatalf("another session's output leaked: %s", foreign.Body)
	}
	if strings.Contains(foreign.Body.String(), "output.log") {
		t.Fatalf("another session's log path leaked: %s", foreign.Body)
	}

	// An id that never existed is indistinguishable from a foreign one.
	unknown := httptest.NewRecorder()
	mux.ServeHTTP(unknown, httptest.NewRequest(http.MethodGet, "/sessions/"+openedA.SessionID+"/background-tasks/bg-absent/output", nil))
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown task output = %d, want 404: %s", unknown.Code, unknown.Body)
	}
}

// TestBackgroundTaskOutputSupportsIncrementalReads covers the query surface the
// panel polls with: a bounded tail while running, an offset read for the delta,
// a byte cap that the manager clamps rather than rejects, and the bounds that keep
// one request from materialising the whole log.
func TestBackgroundTaskOutputSupportsIncrementalReads(t *testing.T) {
	owner := memory.Owner{TenantID: "tenant", UserID: "owner"}
	service, shared, mux, _ := newBackgroundTaskTestServer(t, owner)
	ctx := memory.WithOwner(t.Context(), owner)
	opened, err := service.OpenSession(ctx, backend.SessionLocator{Channel: "web", Key: "out-incremental"})
	if err != nil {
		t.Fatal(err)
	}
	manager := shared.BackgroundManager()
	manager.SetCompletionHandler(nil)
	manager.SetIdleWarningHandler(nil)

	task, err := manager.StartWithOptions("bg-lines", exec.Command("sh", "-c", "printf 'line-1\\nline-2\\nline-3\\n'; sleep 30"), 0,
		background.OutputOptions{SessionID: opened.SessionID, Command: "printf lines"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	stopTaskOnCleanup(t, manager, task)
	waitForTaskOutput(t, manager, opened.SessionID, "bg-lines", "line-3")

	get := func(query string) (int, backgroundTaskOutputPayload) {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions/"+opened.SessionID+"/background-tasks/bg-lines/output"+query, nil))
		var body backgroundTaskOutputPayload
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode %s: %v (%s)", query, err, rec.Body)
			}
		}
		return rec.Code, body
	}

	// tail_lines returns the last lines, so a panel that only wants the visible
	// window never asks for the head of a long log.
	if code, body := get("?tail_lines=2"); code != http.StatusOK || !strings.Contains(body.Output, "line-3") || strings.Contains(body.Output, "line-1") {
		t.Fatalf("tail_lines=2 = %d %+v", code, body)
	}

	// offset is the delta read: polling from the last byte seen returns only what
	// arrived since, which is what keeps a long task from re-sending its log on
	// every tick.
	code, first := get("?offset=0&limit_bytes=7")
	if code != http.StatusOK {
		t.Fatalf("offset=0 = %d", code)
	}
	if first.Output != "line-1\n" {
		t.Fatalf("offset=0 limit_bytes=7 = %q, want the first 7 bytes", first.Output)
	}
	if !first.Truncated {
		t.Fatal("a partial read must report truncated so the panel keeps polling")
	}
	code, next := get(fmt.Sprintf("?offset=%d&limit_bytes=7", first.Offset+first.Bytes))
	if code != http.StatusOK {
		t.Fatalf("delta read = %d", code)
	}
	if !strings.Contains(next.Output, "line-2") || strings.Contains(next.Output, "line-1") {
		t.Fatalf("delta read must return only the unseen bytes: %+v", next)
	}

	// A limit past the manager's 512 KiB ceiling is clamped, not refused: a panel
	// guessing high still gets a bounded answer instead of an error screen.
	if code, body := get("?limit_bytes=10485760"); code != http.StatusOK {
		t.Fatalf("oversized limit_bytes = %d, want 200 with a clamped read", code)
	} else if body.Bytes > 512<<10 {
		t.Fatalf("clamped read returned %d bytes, want <= 512KiB", body.Bytes)
	}

	// query searches instead of reading a window; match_count tells the panel the
	// search actually ran.
	if code, body := get("?query=line-2"); code != http.StatusOK || body.MatchCount != 1 || !strings.Contains(body.Output, "line-2") {
		t.Fatalf("query search = %d %+v", code, body)
	}

	// A malformed limit falls back to the manager's default rather than failing.
	if code, body := get("?limit_bytes=abc"); code != http.StatusOK || body.Output == "" {
		t.Fatalf("malformed limit_bytes = %d %+v", code, body)
	}
}

// backgroundTaskOutputPayload mirrors the route's response contract.
type backgroundTaskOutputPayload struct {
	TaskID     string `json:"task_id"`
	Status     string `json:"status"`
	Output     string `json:"output"`
	OutputPath string `json:"output_path"`
	Offset     int64  `json:"offset"`
	Bytes      int64  `json:"bytes"`
	TotalBytes int64  `json:"total_bytes"`
	Truncated  bool   `json:"truncated"`
	Query      string `json:"query"`
	MatchCount int    `json:"match_count"`
}

// TestBackgroundTaskOutputOfAFinishedTaskStillReads: output.log survives the
// process (and a restart), so "what did it print before it died" must remain
// answerable — the panel shows final output with the exit status, not a blank.
func TestBackgroundTaskOutputOfAFinishedTaskStillReads(t *testing.T) {
	owner := memory.Owner{TenantID: "tenant", UserID: "owner"}
	service, shared, mux, _ := newBackgroundTaskTestServer(t, owner)
	ctx := memory.WithOwner(t.Context(), owner)
	opened, err := service.OpenSession(ctx, backend.SessionLocator{Channel: "web", Key: "out-finished"})
	if err != nil {
		t.Fatal(err)
	}
	manager := shared.BackgroundManager()
	manager.SetCompletionHandler(nil)
	manager.SetIdleWarningHandler(nil)

	task, err := manager.StartWithOptions("bg-done", exec.Command("sh", "-c", "printf 'final-word\\n'; exit 3"), 0,
		background.OutputOptions{SessionID: opened.SessionID, Command: "printf final"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	select {
	case <-task.Done:
	case <-time.After(10 * time.Second):
		t.Fatal("task did not finish")
	}

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions/"+opened.SessionID+"/background-tasks/bg-done/output?tail_lines=20", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("finished task output = %d: %s", rec.Code, rec.Body)
	}
	var body backgroundTaskOutputPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body)
	}
	if !strings.Contains(body.Output, "final-word") {
		t.Fatalf("finished task output missing: %+v", body)
	}
	if body.Status != string(background.StatusError) {
		t.Fatalf("status = %q, want %q so the panel can stop polling", body.Status, background.StatusError)
	}
}

// TestBackgroundTaskOutputOfATaskWithNoOutput: a silent task must answer 200 with
// total_bytes 0 so the panel can say "no output yet" instead of failing.
func TestBackgroundTaskOutputOfATaskWithNoOutput(t *testing.T) {
	owner := memory.Owner{TenantID: "tenant", UserID: "owner"}
	service, shared, mux, _ := newBackgroundTaskTestServer(t, owner)
	ctx := memory.WithOwner(t.Context(), owner)
	opened, err := service.OpenSession(ctx, backend.SessionLocator{Channel: "web", Key: "out-silent"})
	if err != nil {
		t.Fatal(err)
	}
	manager := shared.BackgroundManager()
	manager.SetCompletionHandler(nil)
	manager.SetIdleWarningHandler(nil)

	task, err := manager.StartWithOptions("bg-silent", exec.Command("sh", "-c", "sleep 30"), 0,
		background.OutputOptions{SessionID: opened.SessionID, Command: "sleep 30"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	stopTaskOnCleanup(t, manager, task)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions/"+opened.SessionID+"/background-tasks/bg-silent/output?tail_lines=20", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("silent task output = %d: %s", rec.Code, rec.Body)
	}
	var body backgroundTaskOutputPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body)
	}
	if body.Output != "" {
		t.Fatalf("a silent task must not invent output: %+v", body)
	}
	if body.TotalBytes != 0 {
		t.Fatalf("total_bytes = %d, want 0 for a task that has not written anything", body.TotalBytes)
	}
}

// TestBackgroundTaskOutputRejectsAnEmptyTaskID: a blank id must be a 404, not a
// 500 and not a fallback that reads "the first task". ServeMux redirects a truly
// empty path segment before the handler runs, so the reachable blank forms are a
// whitespace id and a missing tail; both are asserted here so the guard cannot be
// dropped later without a failure.
func TestBackgroundTaskOutputRejectsAnEmptyTaskID(t *testing.T) {
	owner := memory.Owner{TenantID: "tenant", UserID: "owner"}
	service, shared, mux, _ := newBackgroundTaskTestServer(t, owner)
	ctx := memory.WithOwner(t.Context(), owner)
	opened, err := service.OpenSession(ctx, backend.SessionLocator{Channel: "web", Key: "out-blank"})
	if err != nil {
		t.Fatal(err)
	}
	manager := shared.BackgroundManager()
	manager.SetCompletionHandler(nil)
	manager.SetIdleWarningHandler(nil)

	task, err := manager.StartWithOptions("bg-blank", exec.Command("sh", "-c", "printf 'must-not-be-reachable\\n'; sleep 30"), 0,
		background.OutputOptions{SessionID: opened.SessionID, Command: "printf x"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	stopTaskOnCleanup(t, manager, task)
	waitForTaskOutput(t, manager, opened.SessionID, "bg-blank", "must-not-be-reachable")

	for _, target := range []string{
		"/sessions/" + opened.SessionID + "/background-tasks/%20/output",
		"/sessions/" + opened.SessionID + "/background-tasks/%20%20/output",
		"/sessions/" + opened.SessionID + "/background-tasks/important/output?tail_lines=0",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s = %d, want 404: %s", target, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "must-not-be-reachable") {
			t.Fatalf("%s leaked output: %s", target, rec.Body)
		}
	}
}
