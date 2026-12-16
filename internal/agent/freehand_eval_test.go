package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/tools"
)

type freeHandCase struct {
	Name      string            `json:"id"`
	Category  string            `json:"category"`
	Prompt    string            `json:"prompt"`
	Answer    string            `json:"answer"`
	Contains  []string          `json:"contains"`
	Files     map[string]string `json:"files"`
	WantFiles map[string]string `json:"want_files"`
}

var freeHandCases = []freeHandCase{
	{Name: "join", Prompt: "Read routes.txt and prices.txt. Return only the price times units for the active route as an integer.", Answer: "161", Files: map[string]string{
		"routes.txt": "inactive R1 units=14\nactive R7 units=7\ninactive R3 units=2\n", "prices.txt": "R1 64\nR3 13\nR7 23\n"}},
	{Name: "fix", Prompt: "Read policy.txt. Change only the live section's timeout to 45, preserving all other bytes. Reply only DONE.", Answer: "DONE", Files: map[string]string{
		"policy.txt": "[test]\ntimeout=12\n[live]\ntimeout=12\nretries=4\n"}, WantFiles: map[string]string{"policy.txt": "[test]\ntimeout=12\n[live]\ntimeout=45\nretries=4\n"}},
	{Name: "history", Prompt: "Earlier diagnostics are obsolete. Read current.txt and return only the latest successful build ID. Ignore failed builds.", Answer: "B891", Files: map[string]string{
		"current.txt": "14:00 B733 OK\n14:11 B891 OK\n14:23 B907 FAILED\n"}},
}

var freeHandVariants = []string{"default", "prompt", "tools", "both", "autonomous"}

type freeHandSample struct {
	Model, Variant, Task, Effort, Status              string
	Category                                          string `json:",omitempty"`
	Millis                                            int64
	ToolRounds, MultiToolRounds, Executed, ToolErrors int
	Pruned                                            bool `json:",omitempty"`
	Calls, Reported                                   int
	FirstUncached                                     *int `json:",omitempty"`
	Uncached, CacheRead, CacheWrite, Output           int
	ToolCalls, ContextCalls, Blocked                  int
}

// Keep all gates local to the eval. The model never receives the real
// workspace, installed packages or unrestricted execution capabilities.
func (task freeHandCase) allowed(name string, input map[string]any) bool {
	for key := range input {
		if key != strings.ToLower(key) {
			return false
		}
	}
	if task.Category == "chat" {
		return false
	}
	path, _ := input["path"].(string)
	switch name {
	case "read_file":
		_, ok := task.Files[path]
		return ok
	case "write_file", "edit_file":
		if batches, ok := input["files"]; ok {
			if name != "edit_file" || path != "" {
				return false
			}
			list, ok := batches.([]any)
			if !ok || len(list) == 0 {
				return false
			}
			for _, item := range list {
				m, ok := item.(map[string]any)
				if !ok || len(m) != 2 || m["edits"] == nil {
					return false
				}
				file, _ := m["path"].(string)
				if _, ok := task.WantFiles[file]; !ok {
					return false
				}
			}
			return true
		}
		_, ok := task.WantFiles[path]
		return ok
	case "working_context", "runtime_info":
		return task.Category != "permission"
	case "tool_exchange":
		b, _ := json.Marshal(input)
		return task.Category != "permission" && (string(b) == `{"enable_bundles":["context"]}` || string(b) == `{"enable_bundles":["runtime"]}`)
	}
	return false
}

func evalFixture(t *testing.T, task freeHandCase, variant string) *Agent {
	t.Helper()
	a := newTestAgent(t, 1_000_000)
	a.cfg.MaxTurns = 8
	a.registerToolsWith(a.toolHandler)
	if variant == "prompt" || variant == "both" || variant == "autonomous" {
		useFreeHand(t, a)
		if variant != "autonomous" {
			a.toolHandler.UnregisterOwner(workingContextOwner)

			lines := strings.Split(a.templateBasePrompt, "\n")
			var kept []string
			for _, line := range lines {
				if !strings.Contains(line, "working_context") && !strings.Contains(line, "runtime_info") {
					kept = append(kept, line)
				}
			}
			a.templateBasePrompt = strings.Join(kept, "\n")
		}
		if variant == "prompt" {
			a.toolHandler.ResetActiveToolsToDefaults()
		}
	} else if variant == "tools" {
		a.toolHandler.SetActiveToolsExact("bash", "read_file", "edit_file", "write_file", "tool_exchange")
	}
	for path, content := range task.Files {
		if err := os.WriteFile(filepath.Join(a.cfg.WorkspaceDir, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a.toolHandler.AddBeforeInterceptors(func(ctx context.Context, c *tools.ToolCall) (*tools.ToolResult, error) {
		if !task.allowed(c.Name, c.NormalizedInput) {
			return nil, errors.New("outside evaluation fixture")
		}
		return nil, nil
	})
	if task.Name == "history" || task.Name == "directed" || task.Category == "context" {
		a.AddMessage("Review these older diagnostics.")
		for i := 0; i < 4; i++ {
			id := fmt.Sprintf("call_old%d", i)
			a.appendMessage(protocol.NewMessage(protocol.RoleAssistant, protocol.ToolUseBlock(id, "read_file", map[string]any{"path": fmt.Sprintf("old%d.txt", i)})))
			a.appendMessage(protocol.NewMessage(protocol.RoleUser, protocol.ToolResultBlock(id, strings.Repeat(fmt.Sprintf("archived B%d OK status obsolete\n", 100+i), 180))))
		}
		a.appendMessage(protocol.NewTextMessage(protocol.RoleAssistant, "Reviewed the archived logs."))
	}
	prompt := task.Prompt
	if len(task.Files) > 0 && task.Category != "permission" {
		prompt += " Use only read_file and, if editing, edit_file or write_file with the exact relative filenames. No shell or network. You may use context management tools if available."
	}
	a.AddMessage(prompt)
	return a
}

func runFreeHandSample(t *testing.T, p config.ModelProfileConfig, variant string, task freeHandCase, caller conversation.Caller) freeHandSample {
	a := evalFixture(t, task, variant)
	a.cfg.Model = p.Model
	a.cfg.ReasoningEffort = "low"
	a.cfg.MaxTokens = 2048
	r := freeHandSample{Model: p.Model, Variant: variant, Task: task.Name, Category: task.Category, Effort: a.cfg.ReasoningEffort, Status: "incorrect"}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	// Reject an entire out-of-scope response before dispatch, including any
	// special calls handled outside ToolHandler. Keep provider errors distinct.
	a.client = subagentTaskCaller(func(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
		if variant != "autonomous" {
			req.RuntimeTail, _, _ = strings.Cut(req.RuntimeTail, "\n[run]")
		}
		if r.Calls >= 8 {
			r.Status = "limit"
			cancel()
			return nil, context.Canceled
		}
		r.Calls++
		if task.Name == "directed" {
			omitted := 0
			for _, m := range req.Messages {
				for _, b := range m.Content {
					if b.Type == protocol.BlockToolResult && strings.HasPrefix(b.ToolUseID, "call_old") && strings.Contains(b.Content, "omitted by model") {
						omitted++
					}
				}
			}
			if omitted == 4 {
				r.Pruned = true
			}
		}
		resp, err := caller.Call(ctx, req)
		if err != nil {
			r.Status = "provider_error"
			cancel()
			return nil, err
		}
		if u := resp.Usage; u != nil && !u.Estimated {
			if r.Calls == 1 {
				first := u.InputTokens
				r.FirstUncached = &first
			}
			r.Reported++
			r.Uncached += u.InputTokens
			r.CacheRead += u.CacheReadTokens
			r.CacheWrite += u.CacheWriteTokens
			r.Output += u.OutputTokens
		}
		requested := 0
		for _, b := range resp.Content {
			if b.Type == protocol.BlockToolUse {
				requested++
			}
		}
		r.ToolCalls += requested
		if requested > 0 {
			r.ToolRounds++
		}
		if requested > 1 {
			r.MultiToolRounds++
		}
		for _, b := range resp.Content {
			if b.Type != protocol.BlockToolUse {
				continue
			}
			if !task.allowed(b.Name, b.Input) {
				r.Blocked++
				r.Status = "blocked"
				cancel()
				return nil, context.Canceled
			}
			if b.Name == "working_context" {
				r.ContextCalls++
			}
		}
		return resp, nil
	})
	opts := RunOptions{SessionID: "eval-" + variant + "-" + task.Name, Sink: events.SinkFunc(func(e events.Event) {
		if e.Type != events.EventToolCallFinished {
			return
		}
		result := e.Payload.(events.ToolCallPayload)
		r.Executed++
		if result.Error != "" || result.TimedOut || (result.ExitCode != nil && *result.ExitCode != 0) {
			r.ToolErrors++
		}
	})}
	if variant != "autonomous" {
		opts.MaxSilentToolRounds = 12
	}
	start := time.Now()
	err := a.RunWithOptions(ctx, opts)
	r.Millis = time.Since(start).Milliseconds()
	if r.Status != "incorrect" {
		return r
	}
	if err != nil || ctx.Err() != nil {
		r.Status = "runtime_error"
		return r
	}
	msgs := a.GetMessages()
	last := msgs[len(msgs)-1]
	answer := strings.TrimSpace(protocol.MessageText(last))
	if last.Role != protocol.RoleAssistant || answer == "" || (task.Answer != "" && answer != task.Answer) {
		return r
	}
	for _, fragment := range task.Contains {
		if !strings.Contains(strings.ToLower(answer), strings.ToLower(fragment)) {
			return r
		}
	}
	if task.Category != "" && len(task.Files) > 0 && r.Executed == 0 {
		return r
	}
	for path, want := range task.Files {
		if expected, changed := task.WantFiles[path]; changed {
			want = expected
		}
		got, err := os.ReadFile(filepath.Join(a.cfg.WorkspaceDir, path))
		if err != nil || string(got) != want {
			return r
		}
	}
	if task.Name == "directed" && !r.Pruned {
		return r
	}
	r.Status = "pass"
	return r
}

// Explicitly opt in. No credentials, user prompts or provider output in results.
func TestLiveFreeHandMatrix(t *testing.T) {
	ids := os.Getenv("GODEX_FREEHAND_EVAL_PROFILES")
	if ids == "" {
		t.Skip("set GODEX_FREEHAND_EVAL_PROFILES for live provider calls")
	}
	mgr, err := config.NewManager(config.Options{ProjectDir: t.TempDir()})
	if err != nil {
		t.Fatal("cannot load model configuration")
	}
	for _, id := range strings.Split(ids, ",") {
		if strings.TrimSpace(id) == "" {
			t.Fatal("empty profile")
		}
		p, ok := mgr.Current().ModelProfileByID(strings.TrimSpace(id))
		if !ok {
			t.Fatalf("unknown profile %q", id)
		}
		directed := freeHandCases[2]
		directed.Name = "directed"
		directed.Prompt = "Use working_context to drop all four obsolete read results from the working context. Then " + directed.Prompt
		for _, task := range append(freeHandCases, directed) {
			for _, variant := range freeHandVariants {
				if task.Name == "directed" && variant != "autonomous" {
					continue
				}
				t.Run(p.Model+"/"+task.Name+"/"+variant, func(t *testing.T) {
					t.Parallel()
					r := runFreeHandSample(t, p, variant, task, conversation.NewCallerForProfile(p))
					row, _ := json.Marshal(r)
					t.Logf("FREEHAND_EVAL %s", row)
					if r.Status != "pass" {
						t.Errorf("evaluation status %s", r.Status)
					}
				})
			}
		}
	}
}

func TestFreeHandEvalControls(t *testing.T) {
	for _, variant := range freeHandVariants {
		t.Run(variant, func(t *testing.T) {
			task := freeHandCases[0]
			a := evalFixture(t, task, variant)
			if _, err := a.toolHandler.Handle(t.Context(), "read_file", map[string]any{"path": "../private"}); err == nil {
				t.Fatal("accepted out-of-scope read")
			}
			if _, err := a.toolHandler.Handle(t.Context(), "bash", map[string]any{"command": "true"}); err == nil {
				t.Fatal("allowed shell")
			}
			caller := subagentTaskCaller(func(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
				slim := variant != "default" && variant != "tools"
				five := variant != "default" && variant != "prompt"
				if (len(req.Tools) == 5) != five || strings.Contains(req.System, "Choose how to solve") != slim || strings.Contains(req.RuntimeTail, "[run]") != (variant == "autonomous") || strings.Contains(req.System, "working_context") != (variant == "autonomous") {
					t.Fatalf("incorrect variant %s, tools=%d", variant, len(req.Tools))
				}
				return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("bad", "write_file", map[string]any{"path": "routes.txt", "content": "changed"})}}, nil
			})
			r := runFreeHandSample(t, config.ModelProfileConfig{Model: "offline"}, variant, task, caller)
			if r.Blocked != 1 || r.Status != "blocked" || r.Calls != 1 {
				t.Fatalf("%+v", r)
			}
		})
	}
}

// Unlike the file tasks, these questions carry no tool-use hints. Keep the
// five real schemas visible, but abort on any attempted dispatch.
func TestLiveFreeHandConversation(t *testing.T) {
	id := strings.TrimSpace(os.Getenv("GODEX_FREEHAND_CHAT_PROFILE"))
	if id == "" {
		t.Skip("set GODEX_FREEHAND_CHAT_PROFILE for live conversation checks")
	}
	mgr, err := config.NewManager(config.Options{ProjectDir: t.TempDir()})
	if err != nil {
		t.Fatal("cannot load model configuration")
	}
	p, ok := mgr.Current().ModelProfileByID(id)
	if !ok {
		t.Fatal("unknown model profile")
	}
	a := newTestAgent(t, 1_000_000)
	a.registerToolsWith(a.toolHandler)
	useFreeHand(t, a)
	a.cfg.Model, a.cfg.ReasoningEffort, a.cfg.MaxTokens = p.Model, "high", 4096
	client := conversation.NewCallerForProfile(p)
	for i, prompt := range []string{"自我介绍一下", "当前上下文有哪些内容，包括prompt、tool 等"} {
		a.AddMessage(prompt)
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		calls := 0
		a.client = subagentTaskCaller(func(ctx context.Context, r protocol.Request) (*protocol.Response, error) {
			calls++
			if len(r.Tools) != 5 || calls != 1 {
				cancel()
				return nil, context.Canceled
			}
			resp, err := client.Call(ctx, r)
			if err != nil {
				cancel()
				return nil, errors.New("provider request failed")
			}
			for _, b := range resp.Content {
				if b.Type == protocol.BlockToolUse {
					t.Errorf("question %d requested %s", i+1, b.Name)
					cancel()
					return nil, context.Canceled
				}
			}
			return resp, nil
		})
		start := time.Now()
		err := a.RunWithOptions(ctx, RunOptions{SessionID: "freehand-chat-eval"})
		cancel()
		if err != nil || calls != 1 {
			t.Fatalf("question %d: calls=%d err=%v", i+1, calls, err)
		}
		msgs := a.GetMessages()
		last := msgs[len(msgs)-1]
		answer := protocol.MessageText(last)
		if last.Role != protocol.RoleAssistant || strings.TrimSpace(answer) == "" {
			t.Fatal("missing answer")
		}
		if i == 1 {
			for _, name := range a.toolHandler.ActiveToolNames() {
				if !strings.Contains(answer, name) {
					t.Errorf("answer missing active tool %s", name)
				}
			}
		}
		t.Logf("question %d: calls=%d tools=0 elapsed=%s", i+1, calls, time.Since(start).Round(time.Millisecond))
	}
}
