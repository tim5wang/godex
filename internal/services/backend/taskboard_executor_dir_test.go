package backend

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

// The delegation fix alone was not enough.
//
// delegate only CREATES the card (it reports started=false) — the worker runs when
// the card is dispatched later, and `cardWorkDir` falls back to the project's first
// work dir (the directory the service was started in) whenever the card carries no
// work_dir. So a card created before the fix, or one executed through dispatch,
// still sent the worker to the wrong tree. These tests pin the EXECUTION moment,
// which is the path an agent-driven delegation actually takes.

// leadExecutorFixture wires a service whose stub can answer repeated turns, plus the
// executor, so a real Execute() can run to completion.
func leadExecutorFixture(t *testing.T) (*Service, *TaskboardExecutor, *workcontext.Store, workcontext.Scope, workcontext.Context) {
	t.Helper()
	cfg := newTestConfig(t)
	responses := make([]protocol.Response, 0, 6)
	for i := 0; i < 6; i++ {
		responses = append(responses, protocol.Response{Content: []protocol.Block{protocol.TextBlock("ok")}})
	}
	service := newTestService(cfg, &stubCaller{responses: responses})
	t.Cleanup(func() { _ = service.CloseWorkContexts() })
	store, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	ledger := service.TaskboardLedger()
	if ledger == nil {
		t.Fatal("ledger missing")
	}
	ctx := context.Background()
	scope := workcontext.Scope{OwnerID: "local-operator"}
	stream, err := store.Create(ctx, scope, workcontext.ContextInput{Title: "委派执行目录", Goal: "worker 跟随主对话"})
	if err != nil {
		t.Fatal(err)
	}
	return service, NewTaskboardExecutor(service, ledger), store, scope, stream
}

// linkedLead makes the stream's first conversation the lead, working in dir.
func linkedLead(t *testing.T, service *Service, store *workcontext.Store, scope workcontext.Scope, contextID, dir string) {
	t.Helper()
	ctx := context.Background()
	opened, err := service.OpenSession(ctx, SessionLocator{
		Channel:  "web",
		Key:      "lead-" + contextID,
		Metadata: map[string]string{sessionProjectDirMetadataKey: dir},
	})
	if err != nil {
		t.Fatalf("open lead session: %v", err)
	}
	link, err := store.LinkSession(ctx, scope, contextID, workcontext.SessionLink{SessionID: opened.SessionID, Topic: "主对话"})
	if err != nil {
		t.Fatalf("link lead session: %v", err)
	}
	if link.Role != "lead" {
		t.Fatalf("fixture: linked session role = %q, want lead", link.Role)
	}
}

// Execution of a delegated card with no work_dir must land in the LEAD directory.
//
// This is the reported case: the agent delegating does not name a directory, so the
// card is bare; the worker then ran in the service's start directory instead of the
// tree the lead was discussing.
func TestExecutePinsBareDelegatedCardToLeadDirectory(t *testing.T) {
	service, executor, store, scope, stream := leadExecutorFixture(t)
	ctx := context.Background()
	lead := leadDir(t)
	linkedLead(t, service, store, scope, stream.ID, lead)

	// No DefaultWorkDir: this is a bare card, exactly like one created before the
	// delegate-moment fix, so only the execution-time resolution can save it.
	project := service.TaskboardLedger().ListProjects()[0]
	delegated, err := service.DelegateWork(ctx, scope, stream.ID, WorkDelegationInput{
		RequestID: "execute-bare", Title: "在错误目录里执行过", Acceptance: []string{"改动落在主对话目录"},
		ProjectID: project.ID,
	})
	if err != nil {
		t.Fatalf("delegate: %v", err)
	}
	if delegated.Card.WorkDir != "" {
		t.Fatalf("fixture: card work_dir = %q, want empty for the bare-card case", delegated.Card.WorkDir)
	}
	// The card's project default is the service start dir, i.e. the WRONG tree.
	if len(project.WorkDirs) == 0 || filepath.Clean(project.WorkDirs[0]) == filepath.Clean(lead) {
		t.Fatalf("fixture: project root %v already equals the lead dir; the test would pass vacuously", project.WorkDirs)
	}

	card, err := service.TaskboardLedger().GetCard(delegated.Card.ID)
	if err != nil {
		t.Fatalf("get card: %v", err)
	}
	_, sessionID, err := executor.Execute(ctx, card)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	waitForBackendSnapshot(t, service, sessionID, func(s Snapshot) bool { return !s.Running })

	got, err := service.TaskboardLedger().GetCard(card.ID)
	if err != nil {
		t.Fatalf("get card after execute: %v", err)
	}
	if len(got.Executions) != 1 || got.Executions[0].Host == nil {
		t.Fatalf("expected one execution with a host, got %+v", got.Executions)
	}
	if dir := got.Executions[0].Host.ProjectDir; filepath.Clean(dir) != filepath.Clean(lead) {
		t.Fatalf("worker ran in %q, want the lead directory %q (this is the reported bug)", dir, lead)
	}
	// And the execution session itself is pinned there, so its shell/git tools agree.
	session, err := service.requireSession(sessionID)
	if err != nil {
		t.Fatalf("require session: %v", err)
	}
	if dir := sessionProjectDir(session); filepath.Clean(dir) != filepath.Clean(lead) {
		t.Fatalf("execution session project_dir = %q, want %q", dir, lead)
	}
}

// An explicit card work_dir still wins over the lead directory: inheritance is a
// default, not an override.
func TestExecuteKeepsExplicitCardWorkDir(t *testing.T) {
	service, executor, store, scope, stream := leadExecutorFixture(t)
	ctx := context.Background()
	lead := leadDir(t)
	linkedLead(t, service, store, scope, stream.ID, lead)

	// A second, explicit directory registered on the project.
	explicit := leadDir(t)
	ledger := service.TaskboardLedger()
	project := ledger.ListProjects()[0]
	if _, err := ledger.UpdateProject(project.ID, project.Name, append(append([]string{}, project.WorkDirs...), explicit)); err != nil {
		t.Fatalf("register explicit dir: %v", err)
	}

	delegated, err := service.DelegateWork(ctx, scope, stream.ID, WorkDelegationInput{
		RequestID: "execute-explicit", Title: "指定了目录就走指定目录", Acceptance: []string{"可验证"},
		ProjectID: project.ID, WorkDir: explicit,
	})
	if err != nil {
		t.Fatalf("delegate: %v", err)
	}
	if filepath.Clean(delegated.Card.WorkDir) != filepath.Clean(explicit) {
		t.Fatalf("card work_dir = %q, want %q", delegated.Card.WorkDir, explicit)
	}

	card, err := ledger.GetCard(delegated.Card.ID)
	if err != nil {
		t.Fatalf("get card: %v", err)
	}
	_, sessionID, err := executor.Execute(ctx, card)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	waitForBackendSnapshot(t, service, sessionID, func(s Snapshot) bool { return !s.Running })

	got, err := ledger.GetCard(card.ID)
	if err != nil {
		t.Fatalf("get card after execute: %v", err)
	}
	if len(got.Executions) == 0 || got.Executions[0].Host == nil {
		t.Fatalf("expected an execution host, got %+v", got.Executions)
	}
	if dir := got.Executions[0].Host.ProjectDir; filepath.Clean(dir) != filepath.Clean(explicit) {
		t.Fatalf("worker ran in %q, want the explicit %q (inheritance must not override)", dir, explicit)
	}
}

// A plain taskboard card that has no desktop delegation keeps the old behaviour: the
// project root. The lead lookup must not invent a directory for it.
func TestExecuteKeepsProjectRootForUndelegatedCard(t *testing.T) {
	service, executor, store, scope, stream := leadExecutorFixture(t)
	ctx := context.Background()
	lead := leadDir(t)
	linkedLead(t, service, store, scope, stream.ID, lead)

	ledger := service.TaskboardLedger()
	card, err := ledger.CreateCard(taskboard.CreateCardInput{ProjectID: ledger.ListProjects()[0].ID, Title: "看板直接建卡"})
	if err != nil {
		t.Fatalf("create card: %v", err)
	}
	_, sessionID, err := executor.Execute(ctx, card)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	waitForBackendSnapshot(t, service, sessionID, func(s Snapshot) bool { return !s.Running })

	project := ledger.ListProjects()[0]
	got, err := ledger.GetCard(card.ID)
	if err != nil {
		t.Fatalf("get card after execute: %v", err)
	}
	if len(got.Executions) == 0 || got.Executions[0].Host == nil {
		t.Fatalf("expected an execution host, got %+v", got.Executions)
	}
	if dir, want := got.Executions[0].Host.ProjectDir, project.WorkDirs[0]; filepath.Clean(dir) != filepath.Clean(want) {
		t.Fatalf("worker ran in %q, want the project root %q", dir, want)
	}
	if _, err := os.Stat(lead); err != nil {
		t.Fatalf("fixture lead dir vanished: %v", err)
	}
}
