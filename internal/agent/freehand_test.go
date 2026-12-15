package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/compress"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/modelcontext"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/platform/tooling"
	"github.com/tim5wang/godex/internal/tools"
)

func useFreeHand(t *testing.T, a *Agent) {
	t.Helper()
	tpl, _, err := templates.NewManager(a.cfg.StateDir, a.cfg.SkillsDir).Resolve("freehand")
	if err != nil {
		t.Fatal(err)
	}
	a.ApplyTemplate(tpl)
}

func TestFreeHandRequestBudget(t *testing.T) {
	a := newTestAgent(t, 1_000_000)
	a.RegisterTools()
	firstRequest := func(label string) int {
		t.Helper()
		a.ClearMessages()
		a.AddMessage("排查当前版本 Godex 的远程桌面为什么不能输入")
		c := &capturingCaller{resp: protocol.Response{Content: []protocol.Block{protocol.TextBlock("done")}}}
		a.client = c
		if err := a.RunWithOptions(t.Context(), RunOptions{SessionID: "budget"}); err != nil {
			t.Fatal(err)
		}
		r := c.req
		system, schema := compress.CountTokens(r.System), estimateToolSchemas(r.Tools)
		total := system + schema + compress.CountTokens(r.RuntimeTail)
		for _, m := range r.Messages {
			total += estimateMessage(protocol.Message{Role: m.Role, Content: m.Content})
		}
		t.Logf("%s tools=%d system=%d schemas=%d total=%d", label, len(r.Tools), system, schema, total)
		if (label == "freehand") != strings.Contains(r.RuntimeTail, "[run] round 1") {
			t.Fatalf("unexpected tail %q", r.RuntimeTail)
		}
		if label == "freehand" {
			if system > 500 || strings.Contains(r.System, "Capability Check") {
				t.Fatalf("unexpected system %q", r.System)
			}
			if names := a.toolHandler.ActiveToolNames(); !slices.Equal(names, []string{"bash", "edit_file", "read_file", "tool_exchange", "write_file"}) || len(r.Tools) != 5 {
				t.Fatalf("implicit tools: %v", names)
			}
			for _, m := range r.Messages {
				text := protocol.MessageText(protocol.Message{Role: m.Role, Content: m.Content})
				if strings.Contains(text, "# Tool Availability") || strings.Contains(text, "# Memory") || strings.Contains(text, "# Skill Availability") {
					t.Fatalf("unexpected catalog: %s", text)
				}
			}
		}
		return total
	}
	baseline := firstRequest("default")
	useFreeHand(t, a)
	if got := firstRequest("freehand"); got*100 > baseline*40 {
		t.Fatalf("expected >=60%% savings, got %d vs %d", got, baseline)
	}
	a.ApplyTemplate(templates.AgentTemplate{ID: "freehand", Source: templates.SourceUser, Tools: []string{"bash"}})
	firstRequest("user")
	if !a.toolHandler.IsActive("web_search") {
		t.Fatal("user override lost implicit bundles")
	}
}

func TestFreeHandExplicitBundlesAndMeter(t *testing.T) {
	a := newTestAgent(t, 1_000_000)
	a.RegisterTools()
	useFreeHand(t, a)
	if err := os.WriteFile(filepath.Join(a.cfg.WorkspaceDir, "AGENTS.md"), []byte("Preserve this instruction."), 0600); err != nil {
		t.Fatal(err)
	}
	a.AddMessage("排查当前版本")
	calls := 0
	a.client = subagentTaskCaller(func(ctx context.Context, r protocol.Request) (*protocol.Response, error) {
		calls++
		if !strings.Contains(r.System, "Preserve this instruction.") || strings.Count(r.RuntimeTail, "[run]") != 1 {
			t.Fatalf("lost project instructions or meter: %s %s", r.System, r.RuntimeTail)
		}
		if calls == 1 {
			if len(r.Tools) != 5 || strings.Contains(r.RuntimeTail, "reported input") {
				t.Fatalf("unexpected initial request: %s", r.RuntimeTail)
			}
			return &protocol.Response{Usage: &protocol.Usage{InputTokens: 80, CacheReadTokens: 15, CacheWriteTokens: 5, OutputTokens: 7}, Content: []protocol.Block{protocol.ToolUseBlock("enable", "tool_exchange", map[string]any{"enable_bundles": []any{"web"}})}}, nil
		}
		if !slices.ContainsFunc(r.Tools, func(s protocol.ToolSchema) bool { return s.Name == "web_search" }) || !strings.Contains(r.RuntimeTail, "round 2 | context ~") || !strings.Contains(r.RuntimeTail, "reported input 100 (cached 15) output 7") {
			t.Fatalf("second request tools=%d tail=%q", len(r.Tools), r.RuntimeTail)
		}
		return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("done")}}, nil
	})
	if err := a.RunWithOptions(t.Context(), RunOptions{SessionID: "test"}); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(a.GetMessages())
	if calls != 2 || strings.Contains(string(data), "[run]") {
		t.Fatalf("rounds=%d history=%s", calls, data)
	}
	a.ClearMessages()
	if a.toolHandler.IsActive("web_search") {
		t.Fatal("explicit bundle survived reset")
	}
}

func TestFreeHandOutputRoundTrip(t *testing.T) {
	for _, lines := range []int{300, 6000} {
		t.Run(fmt.Sprint(lines), func(t *testing.T) {
			a := newTestAgent(t, 1_000_000)
			a.cfg.StateDir = t.TempDir() // outside the working directory
			a.RegisterTools()
			useFreeHand(t, a)
			var log strings.Builder
			for i := 1; i <= lines; i++ {
				fmt.Fprintf(&log, "line %03d: test fixture payload\n", i)
			}
			if err := os.WriteFile(filepath.Join(a.cfg.WorkspaceDir, "sample.log"), []byte(log.String()), 0600); err != nil {
				t.Fatal(err)
			}
			a.AddMessage("Find the middle line")
			middle := fmt.Sprintf("line %03d:", lines/2)
			var summary modelcontext.LargeToolResultSummary
			calls := 0
			a.client = subagentTaskCaller(func(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
				calls++
				if calls == 1 {
					return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("log", "bash", map[string]any{"command": "cat sample.log"})}}, nil
				}
				last := req.Messages[len(req.Messages)-1].Content[0]
				if last.IsError {
					t.Fatalf("tool failed: %.500s", last.Content)
				}
				if calls == 2 {
					if err := json.Unmarshal([]byte(last.Content), &summary); err != nil || !strings.HasPrefix(summary.ArtifactPath, tools.ToolOutputPrefix) || summary.SHA256 != modelcontext.SHA256Hex(log.String()) || strings.Contains(last.Content, middle) {
						t.Fatalf("missing or incorrect reference: %.500s", last.Content)
					}
					t.Logf("raw=%d visible=%d", log.Len(), len(last.Content))
					return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("read", "read_file", map[string]any{"path": summary.ArtifactPath, "offset": lines / 2, "limit": 1})}}, nil
				}
				if !strings.Contains(last.Content, middle) || strings.Count(last.Content, "test fixture payload") != 1 {
					t.Fatalf("missing line: %.500s", last.Content)
				}
				return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("done")}}, nil
			})
			if err := a.RunWithOptions(t.Context(), RunOptions{SessionID: "sample"}); err != nil {
				t.Fatal(err)
			}
			if calls != 3 {
				t.Fatalf("calls = %d", calls)
			}
			ctx := tools.WithSessionID(t.Context(), "sample")
			opts := tooling.ReadFileLinesOptions{Path: summary.ArtifactPath, Offset: lines / 2, Limit: 1}
			if _, err := a.readFreeHandOutput(tools.WithSessionID(t.Context(), "other"), opts); err == nil {
				t.Fatal("cross-session read succeeded")
			}
			path, err := a.freeHandOutputPath(ctx, summary.SHA256)
			if err != nil {
				t.Fatal(err)
			}
			path = filepath.Join(a.cfg.StateDir, path)
			if err := os.WriteFile(path, []byte("wrong output"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := a.readFreeHandOutput(ctx, opts); err == nil {
				t.Fatal("tampered output returned")
			}
		})
	}
}

func TestFreeHandRetentionFailure(t *testing.T) {
	a := newTestAgent(t, 1_000_000)
	a.RegisterTools()
	useFreeHand(t, a)
	ctx := tools.WithSessionID(t.Context(), "s")
	a.cfg.StateDir = filepath.Join(t.TempDir(), "unavailable")
	if err := os.WriteFile(a.cfg.StateDir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	raw := strings.Repeat("a line of output\n", 300)
	tool := conversation.ExecutedTool{Name: "bash", Output: raw}
	if got := a.filterModelToolResult(ctx, tool); got.Output != raw {
		t.Fatal("lost recoverable output on store failure")
	}
	tool.Output = strings.Repeat(raw, 10)
	got := a.filterModelToolResult(ctx, tool)
	if !strings.Contains(got.Output, "Could not retain") || strings.Contains(got.Output, tools.ToolOutputPrefix) || modelcontext.TooLargeForModel(got.Output) {
		t.Fatalf("bad failure preview: %.500s", got.Output)
	}
}

func TestFreeHandOutputLongLineAndInvalidRefs(t *testing.T) {
	a := newTestAgent(t, 1_000_000)
	a.RegisterTools()
	useFreeHand(t, a)
	ctx := tools.WithSessionID(t.Context(), "s")
	line := strings.Repeat("汉字", 8000)
	raw := "head\n" + line + "\ntail"
	sha := modelcontext.SHA256Hex(raw)
	ref, err := a.saveFreeHandOutput(ctx, raw, sha)
	if err != nil {
		t.Fatal(err)
	}
	if dup, err := a.saveFreeHandOutput(ctx, raw, sha); err != nil || dup != ref {
		t.Fatalf("duplicate: %q %v", dup, err)
	}
	opts := tooling.ReadFileLinesOptions{Path: ref, Offset: 2, Limit: 1}
	first, err := a.readFreeHandOutput(ctx, opts)
	if err != nil || modelcontext.TooLargeForModel(first) {
		t.Fatalf("first page: %v length %d", err, len(first))
	}
	_, body, _ := strings.Cut(first, "\n")
	firstPart, more, ok := strings.Cut(body, "\n[continue with path=")
	if !ok {
		t.Fatal("missing continuation")
	}
	opts.Path, _, _ = strings.Cut(more, " ")
	second, err := a.readFreeHandOutput(ctx, opts)
	_, body, _ = strings.Cut(second, "\n")
	lastPart, _, _ := strings.Cut(body, "\n")
	if err != nil || modelcontext.TooLargeForModel(second) || firstPart+lastPart != line {
		t.Fatalf("incomplete second page: %v", err)
	}
	for _, bad := range []string{tools.ToolOutputPrefix + "../sample.log", ref + "#-1", ref + "#999999", ref + "#1"} {
		opts.Path = bad
		if _, err := a.readFreeHandOutput(ctx, opts); err == nil {
			t.Fatalf("accepted invalid ref %q", bad)
		}
	}
}
