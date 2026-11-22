package backend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

// Delegating without naming a directory must hand the worker the LEAD's directory.
//
// The bug was a silent fallback: an empty card.WorkDir made cardWorkDir pick the
// project's FIRST work dir, which is the directory the service was started in. A
// worker therefore edited a different tree than the lead was discussing, and the
// delegation could not close. These tests pin the inheritance, and that it sticks.

func delegationFixture(t *testing.T) (*Service, *workcontext.Store, workcontext.Scope, workcontext.Context) {
	t.Helper()
	cfg := newTestConfig(t)
	service := newTestService(cfg, &stubCaller{responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("ok")}}}})
	t.Cleanup(func() { _ = service.CloseWorkContexts() })
	store, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	scope := workcontext.Scope{OwnerID: "local-operator"}
	stream, err := store.Create(ctx, scope, workcontext.ContextInput{Title: "委派闭环", Goal: "worker 跟随主对话目录"})
	if err != nil {
		t.Fatal(err)
	}
	return service, store, scope, stream
}

// leadDir creates a directory OUTSIDE the service workspace, which is the case that
// used to break: the lead was opened against a project elsewhere on disk.
func leadDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "lead-project")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Resolve symlinks the way a real project_dir does (macOS /var -> /private/var),
	// so the assertion compares physical paths rather than two spellings of one.
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestDelegateWorkInheritsLeadDirectoryWhenUnset(t *testing.T) {
	service, _, scope, stream := delegationFixture(t)
	ctx := context.Background()
	ledger := service.TaskboardLedger()
	if ledger == nil {
		t.Fatal("ledger missing")
	}
	before := ledger.ListProjects()[0]
	lead := leadDir(t)

	out, err := service.DelegateWork(ctx, scope, stream.ID, WorkDelegationInput{
		RequestID: "inherit-one", Title: "跟随主对话目录", Acceptance: []string{"改动落在主对话目录"},
		ProjectID: before.ID, DefaultWorkDir: lead,
	})
	if err != nil {
		t.Fatalf("delegate: %v", err)
	}

	// The card carries it, which is what the executor reads (cardWorkDir).
	if got := out.Card.WorkDir; got != lead {
		t.Fatalf("card work_dir = %q, want the lead directory %q", got, lead)
	}

	// And it is registered on the project, else cardWorkDir would ignore it and fall
	// back to WorkDirs[0] again — the exact silent failure being fixed.
	var project afterProject
	for _, p := range ledger.ListProjects() {
		if p.ID == before.ID {
			project.found = true
			project.dirs = p.WorkDirs
		}
	}
	if !project.found {
		t.Fatal("project disappeared")
	}
	if !containsDir(project.dirs, lead) {
		t.Fatalf("lead directory not registered on the project: %v", project.dirs)
	}
	// Appending must not move the existing root: other cards still default to it.
	if len(project.dirs) == 0 || project.dirs[0] != before.WorkDirs[0] {
		t.Fatalf("project root moved: got %v, want first %q", project.dirs, before.WorkDirs[0])
	}
}

type afterProject struct {
	found bool
	dirs  []string
}

func containsDir(dirs []string, want string) bool {
	for _, dir := range dirs {
		if filepath.Clean(dir) == filepath.Clean(want) {
			return true
		}
	}
	return false
}

// Registering twice must not keep growing the list: two delegations from the same
// lead share one entry.
func TestDelegateWorkDoesNotDuplicateTheInheritedDirectory(t *testing.T) {
	service, _, scope, stream := delegationFixture(t)
	ctx := context.Background()
	ledger := service.TaskboardLedger()
	project := ledger.ListProjects()[0]
	lead := leadDir(t)

	for i, requestID := range []string{"inherit-a", "inherit-b"} {
		if _, err := service.DelegateWork(ctx, scope, stream.ID, WorkDelegationInput{
			RequestID: requestID, Title: "第 " + requestID + " 次委派", Acceptance: []string{"可验证"},
			ProjectID: project.ID, DefaultWorkDir: lead,
		}); err != nil {
			t.Fatalf("delegate %d: %v", i, err)
		}
	}

	count := 0
	for _, p := range ledger.ListProjects() {
		if p.ID != project.ID {
			continue
		}
		for _, dir := range p.WorkDirs {
			if filepath.Clean(dir) == filepath.Clean(lead) {
				count++
			}
		}
	}
	if count != 1 {
		t.Fatalf("inherited directory registered %d times, want 1", count)
	}
}

// No lead directory and no explicit one still means "no card work_dir", so the
// project default keeps applying. Inheritance must not invent a directory.
func TestDelegateWorkWithoutAnyDirectoryKeepsProjectDefault(t *testing.T) {
	service, _, scope, stream := delegationFixture(t)
	ctx := context.Background()
	project := service.TaskboardLedger().ListProjects()[0]

	out, err := service.DelegateWork(ctx, scope, stream.ID, WorkDelegationInput{
		RequestID: "no-dir", Title: "没有目录", Acceptance: []string{"可验证"}, ProjectID: project.ID,
	})
	if err != nil {
		t.Fatalf("delegate: %v", err)
	}
	if out.Card.WorkDir != "" {
		t.Fatalf("card work_dir = %q, want empty so the project default applies", out.Card.WorkDir)
	}
}

// An EXPLICIT work_dir that the project does not contain is still rejected: the
// inheritance path must not loosen the validation that existed before it.
func TestDelegateWorkRejectsExplicitDirectoryOutsideProject(t *testing.T) {
	service, _, scope, stream := delegationFixture(t)
	ctx := context.Background()
	project := service.TaskboardLedger().ListProjects()[0]

	_, err := service.DelegateWork(ctx, scope, stream.ID, WorkDelegationInput{
		RequestID: "bogus", Title: "越界目录", Acceptance: []string{"可验证"},
		ProjectID: project.ID, WorkDir: leadDir(t),
	})
	if err == nil {
		t.Fatal("an explicit work_dir outside the project was accepted")
	}
}

func TestDelegateWorkAcceptanceBlanksAreRejectedBeforeProjectLookup(t *testing.T) {
	service, _, scope, stream := delegationFixture(t)
	ctx := context.Background()

	_, err := service.DelegateWork(ctx, scope, stream.ID, WorkDelegationInput{
		RequestID:  "blank-acceptance",
		Title:      "缺少验收",
		ProjectID:  "missing-project",
		Acceptance: []string{" "},
	})
	if !errors.Is(err, workcontext.ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
	if want := "blank or oversized acceptance"; !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not mention %q", err, want)
	}
}

// The helper reads the session locator, which is where a conversation's directory
// actually lives.
func TestSessionProjectDirReadsLocator(t *testing.T) {
	lead := leadDir(t)
	session := &sessionState{locator: SessionLocator{Metadata: map[string]string{sessionProjectDirMetadataKey: lead + string(filepath.Separator)}}}
	if got := sessionProjectDir(session); got != lead {
		t.Fatalf("sessionProjectDir = %q, want %q (trailing slash cleaned)", got, lead)
	}
	if got := sessionProjectDir(&sessionState{}); got != "" {
		t.Fatalf("sessionProjectDir without metadata = %q, want empty", got)
	}
	if got := sessionProjectDir(nil); got != "" {
		t.Fatalf("sessionProjectDir(nil) = %q, want empty", got)
	}
}

// A delegation created from the WEB UI carries no session id, so the HTTP route has
// to resolve the lead's directory from persisted state. Without this the UI path
// kept the old behaviour while the tool path was fixed — the same bug reachable by
// a different door.
func TestLeadProjectDirResolvesFromPersistedLead(t *testing.T) {
	service, store, scope, stream := delegationFixture(t)
	ctx := context.Background()
	lead := leadDir(t)

	opened, err := service.OpenSession(ctx, SessionLocator{
		Channel:  "web",
		Key:      "lead-thread",
		Metadata: map[string]string{sessionProjectDirMetadataKey: lead},
	})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	link, err := store.LinkSession(ctx, scope, stream.ID, workcontext.SessionLink{SessionID: opened.SessionID, Topic: "主对话"})
	if err != nil {
		t.Fatalf("link session: %v", err)
	}
	// The first linked conversation becomes the lead; if that ever changes the
	// delegation-default would silently resolve to nothing, so assert the fixture.
	if link.Role != "lead" {
		t.Fatalf("fixture: first linked session role = %q, want lead", link.Role)
	}

	if got := service.LeadProjectDir(ctx, scope, stream.ID); got != lead {
		t.Fatalf("LeadProjectDir = %q, want %q", got, lead)
	}

	// A stream with no lead conversation must yield no opinion, so the project
	// default keeps applying instead of a directory being invented.
	other, err := store.Create(ctx, scope, workcontext.ContextInput{Title: "没有主对话", Goal: "回退"})
	if err != nil {
		t.Fatal(err)
	}
	if got := service.LeadProjectDir(ctx, scope, other.ID); got != "" {
		t.Fatalf("LeadProjectDir for lead-less stream = %q, want empty", got)
	}
}
