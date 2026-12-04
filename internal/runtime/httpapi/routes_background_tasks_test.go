package httpapi

import (
	"context"
	"encoding/json"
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
