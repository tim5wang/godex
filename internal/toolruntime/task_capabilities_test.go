package toolruntime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTaskCapabilitiesRevokeOnePreparedAction(t *testing.T) {
	handler := NewToolHandler()
	scope := NewTaskCapabilities("desktop", "v1", "role", 2, func(context.Context, string) bool { return true },
		fakeTool{name: "read"}, fakeTool{name: "draft"})
	ctx := handler.WithTaskCapabilities(t.Context(), scope)
	for _, action := range []string{"read", "draft"} {
		if _, err := handler.Handle(ctx, taskCapabilitiesTool, map[string]any{"action": "select", "name": action}); err != nil {
			t.Fatal(err)
		}
	}
	handler.TaskCapabilitySchemas(ctx)
	draft, err := handler.PrepareResult(ctx, "draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !scope.RevokeAction("draft") || scope.RevokeAction("outside") {
		t.Fatal("revocation must target an action in this scope")
	}
	if _, err := draft(ctx); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("prepared draft survived revocation: %v", err)
	}
	if _, err := handler.Handle(ctx, taskCapabilitiesTool, map[string]any{"action": "select", "name": "draft"}); err == nil {
		t.Fatal("revoked draft was selected again")
	}
	if schemas := handler.TaskCapabilitySchemas(ctx); len(schemas) != 2 || schemas[1].Name != "read" {
		t.Fatalf("remaining schemas = %+v", schemas)
	}
	if _, err := handler.Handle(ctx, "read", nil); err != nil {
		t.Fatal(err)
	}
	summary := scope.Snapshot()
	if summary.State != "open" || !slices.Equal(summary.RevokedActions, []string{"draft"}) ||
		!slices.Equal(summary.Receipts, []TaskCapabilityReceipt{{Action: "read", Status: "completed", CallUnits: 1}}) {
		t.Fatalf("remaining scope = %+v", summary)
	}
}

func TestTaskCapabilitiesDiscardResultRevokedDuringExecution(t *testing.T) {
	handler := NewToolHandler()
	const action = "review"
	var scope *TaskCapabilities
	tool := NewTypedTool(NewToolSpec(action, "Review one input.", map[string]any{"type": "object"}, nil),
		func(_ context.Context, _ struct{}) (ToolResult, error) {
			scope.RevokeAction(action)
			return ToolResult{Text: "late result"}, nil
		})
	scope = NewTaskCapabilities("desktop", "v1", "role", 1, func(context.Context, string) bool { return true }, tool)
	scope.DiscardResultOnRevocation(action)
	ctx := handler.WithTaskCapabilities(t.Context(), scope)
	if _, err := handler.Handle(ctx, taskCapabilitiesTool, map[string]any{"action": "select", "name": action}); err != nil {
		t.Fatal(err)
	}
	handler.TaskCapabilitySchemas(ctx)
	result, err := handler.HandleResult(ctx, action, map[string]any{})
	if err == nil || result.Text != "" || !strings.Contains(err.Error(), "revoked before delivery") {
		t.Fatalf("late result was delivered: %+v, %v", result, err)
	}
	if summary := scope.Snapshot(); !slices.Equal(summary.Receipts, []TaskCapabilityReceipt{{Action: action, Status: "failed", CallUnits: 1}}) {
		t.Fatalf("late result changed accounting: %+v", summary)
	}
}

func TestReadOnlyTaskCapabilitiesInvalidateReplacedRegistration(t *testing.T) {
	handler := NewToolHandler()
	spec := fakeTool{name: "read"}.Spec()
	spec.ParallelReadOnly = true
	read := NewTypedTool(spec, func(context.Context, struct{}) (ToolResult, error) {
		t.Error("a stale registration executed")
		return ToolResult{}, nil
	})
	handler.Register(read)
	scope := handler.NewReadOnlyTaskCapabilities("workspace", "v1", "test", 1, []string{"read"}, func(context.Context) bool { return true })
	ctx := handler.WithTaskCapabilities(t.Context(), scope)
	if _, err := handler.Handle(ctx, taskCapabilitiesTool, map[string]any{"action": "select", "name": "read"}); err != nil {
		t.Fatal(err)
	}
	if schemas := handler.TaskCapabilitySchemas(ctx); len(schemas) != 2 {
		t.Fatalf("initial schemas = %+v", schemas)
	}
	execute, err := handler.PrepareResult(ctx, "read", nil)
	if err != nil {
		t.Fatal(err)
	}
	handler.Register(read)
	if _, err := execute(ctx); err == nil {
		t.Error("registration replacement left a prepared call authorized")
	}
	if schemas := handler.TaskCapabilitySchemas(ctx); len(schemas) != 1 || schemas[0].Name != taskCapabilitiesTool {
		t.Errorf("schemas after replacement = %+v", schemas)
	}
	if scope.Snapshot().CallsStarted != 0 {
		t.Error("stale invocation consumed an action receipt")
	}
}

func TestTaskCapabilitiesPersistAdmissionBeforeExecution(t *testing.T) {
	handler := NewToolHandler()
	var executed bool
	action := NewTypedTool(fakeTool{name: "draft"}.Spec(), func(context.Context, struct{}) (ToolResult, error) {
		executed = true
		return ToolResult{}, nil
	})
	scope := NewTaskCapabilities("desktop", "v1", "session-role", 1, func(context.Context, string) bool { return true }, action)
	writeErr := errors.New("receipt store unavailable")
	scope.SetCheckpoint(func() error {
		summary := scope.Snapshot()
		if executed || summary.CallsStarted != 1 || len(summary.Receipts) != 1 || summary.Receipts[0].Status != "started" {
			t.Fatalf("checkpoint ran with unexpected admission state: %+v", summary)
		}
		return writeErr
	})
	ctx := handler.WithTaskCapabilities(t.Context(), scope)
	if _, err := handler.Handle(ctx, taskCapabilitiesTool, map[string]any{"action": "select", "name": "draft"}); err != nil {
		t.Fatal(err)
	}
	handler.TaskCapabilitySchemas(ctx)
	if _, err := handler.Handle(ctx, "draft", nil); !errors.Is(err, writeErr) || executed {
		t.Fatalf("action ran without a durable admission: executed=%v err=%v", executed, err)
	}
}

func TestTaskCapabilitiesProjectionAndPreparedExecution(t *testing.T) {
	handler := NewToolHandler()
	var authorized atomic.Bool
	authorized.Store(true)
	scope := NewTaskCapabilities("desktop", "v1", "session-role", 1, func(context.Context, string) bool {
		return authorized.Load()
	}, fakeTool{name: "read_draft"})
	ctx := handler.WithTaskCapabilities(t.Context(), scope)
	selectAction := func() {
		t.Helper()
		if _, err := handler.Handle(ctx, taskCapabilitiesTool, map[string]any{"action": "select", "name": "read_draft"}); err != nil {
			t.Fatal(err)
		}
	}
	prepare := func() func(context.Context) (ToolResult, error) {
		t.Helper()
		execute, err := handler.PrepareResult(ctx, "read_draft", nil)
		if err != nil {
			t.Fatal(err)
		}
		return execute
	}

	selectAction()
	if _, err := handler.PrepareResult(ctx, "read_draft", nil); err == nil {
		t.Fatal("an action was callable before a model request projected its schema")
	}
	if schemas := handler.TaskCapabilitySchemas(ctx); len(schemas) != 2 || schemas[1].Name != "read_draft" {
		t.Fatalf("selected action did not enter the request: %+v", schemas)
	}
	stale := prepare()
	if _, err := handler.Handle(ctx, taskCapabilitiesTool, map[string]any{"action": "release", "name": "read_draft"}); err != nil {
		t.Fatal(err)
	}
	selectAction()
	handler.TaskCapabilitySchemas(ctx)
	if _, err := stale(ctx); err == nil {
		t.Fatal("a prepared call survived release and reselection")
	}
	checkPermission := prepare()
	authorized.Store(false)
	if _, err := checkPermission(ctx); err == nil {
		t.Fatal("a prepared call survived loss of authorization")
	}
	authorized.Store(true)
	if _, err := prepare()(t.Context()); err == nil {
		t.Fatal("a prepared call accepted a different execution context")
	}
	first, second := prepare(), prepare()
	if _, err := first(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := second(ctx); err == nil || !strings.Contains(err.Error(), "call limit") {
		t.Fatalf("second prepared call bypassed the quota: %v", err)
	}
	if schemas := handler.TaskCapabilitySchemas(ctx); len(schemas) != 1 || schemas[0].Name != taskCapabilitiesTool {
		t.Fatalf("an exhausted action stayed projected: %+v", schemas)
	}
	if handler.IsActive("read_draft") || len(handler.TaskCapabilitySchemas(t.Context())) != 0 {
		t.Fatal("scoped action leaked into an unrelated request")
	}
}

func TestTaskCapabilitiesRevokePreparedCall(t *testing.T) {
	handler := NewToolHandler()
	scope := NewTaskCapabilities("desktop", "v1", "session-role", 4, func(context.Context, string) bool { return true }, fakeTool{name: "read_draft"})
	ctx := handler.WithTaskCapabilities(t.Context(), scope)
	if _, err := handler.Handle(ctx, taskCapabilitiesTool, map[string]any{"action": "select", "name": "read_draft"}); err != nil {
		t.Fatal(err)
	}
	handler.TaskCapabilitySchemas(ctx)
	execute, err := handler.PrepareResult(ctx, "read_draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		scope.Revoke()
		close(done)
	}()
	<-done
	if _, err := execute(ctx); err == nil {
		t.Fatal("revoked call reached its body")
	}
	scope.Release()
	if summary := scope.Snapshot(); summary.State != "revoked" || len(summary.Active) != 0 || summary.CallsStarted != 0 {
		t.Fatalf("revocation summary = %+v", summary)
	}
}

func TestTaskCapabilitiesResumeAcceptsNormalReleaseButNotRevocation(t *testing.T) {
	newScope := func() *TaskCapabilities {
		return NewTaskCapabilities("desktop", "v1", "session-role", 4, func(context.Context, string) bool { return true },
			fakeTool{name: "read"})
	}
	released := newScope()
	if _, err := NewToolHandler().WithTaskCapabilities(t.Context(), released).Value(taskCapabilityKey{}).(taskCapabilityBinding).scope.controlCall(t.Context(), taskCapabilityArgs{Action: "select", Name: "read"}); err != nil {
		t.Fatal(err)
	}
	released.Release()
	summary := released.Snapshot()
	if summary.ScopeRevoked() {
		t.Fatal("normal release was classified as revocation")
	}
	if !newScope().Resume(summary) {
		t.Fatal("normal release must remain resumable for the same scope")
	}
	summary.State = "revoked"
	if newScope().Resume(summary) {
		t.Fatal("explicit revocation must not be resumable")
	}
}
