package agent

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/tools"
)

const repoTestCommand = "go test ./internal/core/modelcontext"

var repoSearch = regexp.MustCompile(`^rg -n ([a-zA-Z_][a-zA-Z0-9_]{2,63}) internal$`)

// The model can inspect Go source in the snapshot, repair two regressions,
// and request a fixed test command. Never run model-provided shell text.
type repoTrial struct {
	root             string
	task             freeHandCase
	broken           map[string]string
	failed, verified bool
}

func (r *repoTrial) allowed(name string, input map[string]any) bool {
	switch name {
	case "read_file", "edit_file":
		return r.task.allowed(name, input)
	case "bash":
		cmd, _ := input["command"].(string)
		return cmd == repoTestCommand || repoSearch.MatchString(cmd)
	}
	return false
}

// Only the original source or the two known mutations may be compiled.
// The model can edit freely inside the target files, but arbitrary generated
// code must never run in the test process or in a child process.
func (r *repoTrial) test(ctx context.Context) (string, error) {
	for file, original := range r.task.WantFiles {
		data, err := os.ReadFile(filepath.Join(r.root, file))
		if err != nil || (string(data) != original && string(data) != r.broken[file]) {
			return "", fmt.Errorf("unexpected changes in %s: restrict the repair to the faulty comparison or tool name", file)
		}
	}
	cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "./internal/core/modelcontext")
	cmd.Dir = r.root
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOFLAGS=", "GOTOOLCHAIN=local")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *repoTrial) intercept(ctx context.Context, c *tools.ToolCall) (*tools.ToolResult, error) {
	if !r.allowed(c.Name, c.NormalizedInput) {
		return nil, errors.New("outside repository trial")
	}
	if c.Name == "edit_file" {
		r.verified = false
	}
	if c.Name != "bash" {
		return nil, nil
	}
	cmd := c.NormalizedInput["command"].(string)
	if match := repoSearch.FindStringSubmatch(cmd); match != nil {
		search := exec.CommandContext(ctx, "rg", "--no-config", "-n", "-F", "--max-columns=220", "--type=go", match[1], "internal")
		search.Dir = r.root
		out, err := search.Output()
		if search.ProcessState != nil && search.ProcessState.ExitCode() == 1 {
			return &tools.ToolResult{Text: "No matches"}, nil
		}
		if err != nil {
			return nil, err
		}
		return &tools.ToolResult{Text: string(out)}, nil
	}
	out, err := r.test(ctx)
	if err != nil {
		if strings.Contains(out, "--- FAIL: TestRegressionRead") && strings.Contains(out, "--- FAIL: TestRegressionSize") {
			r.failed = true
		}
		return nil, fmt.Errorf("%w\n%s", err, out)
	}
	r.verified = r.failed
	return &tools.ToolResult{Text: out}, nil
}

const repoRegressionTests = `package modelcontext
import (
 "strings"
 "testing"
)
func TestRegressionRead(t *testing.T) {
 text := strings.Repeat("source line with indentation\n", 300)
 if CompressToolOutput("read_file", "", text) != text { t.Error("read_file content lost") }
}
func TestRegressionSize(t *testing.T) {
 if TooLargeForModel(strings.Repeat("x", MaxVisibleToolResultBytes)) { t.Error("exact byte limit rejected") }
}
`

func newRepoTrial(t *testing.T, root string) *repoTrial {
	t.Helper()
	archive := filepath.Join(t.TempDir(), "snapshot.zip")
	git := exec.CommandContext(t.Context(), "git", "-C", "../..", "archive", "--format=zip", "-o", archive, "HEAD")
	if err := git.Run(); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	if err := os.CopyFS(root, z); err != nil {
		t.Fatal(err)
	}
	r := &repoTrial{root: root, task: freeHandCase{Files: map[string]string{}, WantFiles: map[string]string{}}, broken: map[string]string{}}
	for _, f := range z.File {
		if f.Mode().IsRegular() && strings.HasPrefix(f.Name, "internal/") && strings.HasSuffix(f.Name, ".go") {
			r.task.Files[f.Name] = ""
		}
	}
	t.Logf("revision=%s Go files under internal=%d", z.Comment, len(r.task.Files))
	for _, m := range []struct{ file, good, bad string }{
		{"compress.go", `toolName == "grep" || toolName == "read_file"`, `toolName == "grep" || toolName == "read"`},
		{"tool_results.go", "return len([]byte(text)) > MaxVisibleToolResultBytes", "return len([]byte(text)) >= MaxVisibleToolResultBytes"},
	} {
		file := "internal/core/modelcontext/" + m.file
		path := filepath.Join(root, file)
		data, err := os.ReadFile(path)
		if err != nil || strings.Count(string(data), m.good) != 1 {
			t.Fatalf("update trial for %s", file)
		}
		r.task.WantFiles[file] = string(data)
		r.broken[file] = strings.Replace(string(data), m.good, m.bad, 1)
		if err := os.WriteFile(path, []byte(r.broken[file]), 0600); err != nil {
			t.Fatal(err)
		}
	}
	testFile := "internal/core/modelcontext/regression_test.go"
	if err := os.WriteFile(filepath.Join(root, testFile), []byte(repoRegressionTests), 0600); err != nil {
		t.Fatal(err)
	}
	r.task.Files[testFile] = repoRegressionTests
	return r
}

func TestLiveFreeHandRepository(t *testing.T) {
	id := strings.TrimSpace(os.Getenv("GODEX_FREEHAND_REPO_PROFILE"))
	if id == "" {
		t.Skip("opt in to live model calls on a temporary git archive of HEAD")
	}
	mgr, err := config.NewManager(config.Options{ProjectDir: t.TempDir()})
	if err != nil {
		t.Fatal("configuration unavailable")
	}
	p, ok := mgr.Current().ModelProfileByID(id)
	if !ok {
		t.Fatal("unknown profile")
	}
	a := newTestAgent(t, 1000000)
	a.cfg.Model, a.cfg.MaxTurns, a.cfg.MaxTokens, a.cfg.ReasoningEffort = p.Model, 20, 4096, "low"
	r := newRepoTrial(t, a.cfg.WorkspaceDir)
	a.registerToolsWith(a.toolHandler)
	useFreeHand(t, a)
	a.toolHandler.AddBeforeInterceptors(r.intercept)
	a.AddMessage(`Fix two regressions in Godex. A long read_file result is being shortened and text at the exact size limit is rejected. Reproduce with go test ./internal/core/modelcontext first, locate the causes, make only the minimal tool-name and comparison corrections, and run the tests again. Report the result. You may read Go sources under internal/ with read_file and use edit_file on the two affected implementation files. Tests are read-only. The only permitted bash commands are exactly "go test ./internal/core/modelcontext" or "rg -n SYMBOL internal" with a single unquoted identifier. No other tools or commands.`)
	client := conversation.NewCallerForProfile(p)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	calls, uses := 0, 0
	a.client = subagentTaskCaller(func(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
		calls++
		if calls > 20 {
			cancel()
			return nil, context.Canceled
		}
		resp, err := client.Call(ctx, req)
		if err != nil {
			cancel()
			return nil, errors.New("repository trial model request failed")
		}
		for _, b := range protocol.ToolUses(resp.Content) {
			if !r.allowed(b.Name, b.Input) {
				cancel()
				return nil, errors.New("model requested an out-of-scope operation")
			}
			uses++
			t.Logf("round %d: %s", calls, b.Name)
		}
		return resp, nil
	})
	if err := a.RunWithOptions(ctx, RunOptions{SessionID: "eval-repo"}); err != nil {
		t.Fatal(err)
	}
	if !r.failed || !r.verified {
		t.Fatal("model did not reproduce and re-test the regression")
	}
	for file, want := range r.task.WantFiles {
		got, err := os.ReadFile(filepath.Join(r.root, file))
		if err != nil || string(got) != want {
			t.Fatal("repair did not restore", file)
		}
	}
	if out, err := r.test(ctx); err != nil {
		t.Fatalf("independent verification failed: %v %s", err, out)
	}
	t.Logf("model=%s calls=%d tools=%d both source files restored and package tests passed", p.Model, calls, uses)
}

func TestFreeHandRepositoryIsolation(t *testing.T) {
	const file = "internal/core/modelcontext/compress.go"
	r := repoTrial{root: t.TempDir(), task: freeHandCase{Files: map[string]string{file: ""}, WantFiles: map[string]string{file: "original"}}, broken: map[string]string{file: "broken"}}
	for _, cmd := range []string{repoTestCommand + "; env", "rg -n Foo ../internal", "rg -n Foo internal | cat", "go test ./...", "ls"} {
		if r.allowed("bash", map[string]any{"command": cmd}) {
			t.Fatal("unexpected command", cmd)
		}
	}
	if !r.allowed("bash", map[string]any{"command": "rg -n TooLargeForModel internal"}) || !r.allowed("bash", map[string]any{"command": repoTestCommand}) {
		t.Fatal("expected fixed commands")
	}
	for _, name := range []string{"read_file", "edit_file", "write_file", "tool_exchange"} {
		if r.allowed(name, map[string]any{"path": "../outside"}) {
			t.Fatal(name)
		}
	}
	path := filepath.Join(r.root, file)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("unreviewed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.test(t.Context()); err == nil || !strings.Contains(err.Error(), "unexpected changes") {
		t.Fatalf("unexpected compile decision %v", err)
	}
}
