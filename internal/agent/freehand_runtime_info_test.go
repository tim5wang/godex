package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/tools"
)

func TestFreeHandRuntimeInfo(t *testing.T) {
	a := newTestAgent(t, 1_000_000)
	a.RegisterTools()
	useFreeHand(t, a)
	a.AddMessage("private-marker")
	calls := 0
	var system string
	var schemas []protocol.ToolSchema
	a.client = subagentTaskCaller(func(_ context.Context, r protocol.Request) (*protocol.Response, error) {
		calls++
		switch calls {
		case 1:
			schemas = r.Tools
			if len(r.Tools) != 5 || a.toolHandler.IsActive("runtime_info") {
				t.Fatal("unexpected activation")
			}
			return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("enable", "tool_exchange", map[string]any{"enable_bundles": []any{"runtime"}})}}, nil
		case 2:
			if len(r.Tools) != 6 || !reflect.DeepEqual(schemas, r.Tools[:5]) {
				t.Fatal("bundle changed original schema prefix")
			}
			system, schemas = r.System, r.Tools
			return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("info", "runtime_info", map[string]any{})}}, nil
		case 3:
			if r.System != system || !slices.EqualFunc(schemas, r.Tools, func(x, y protocol.ToolSchema) bool { return x.Name == y.Name }) {
				t.Fatal("unstable system or tools")
			}
			var raw string
			for _, m := range r.Messages {
				for _, b := range m.Content {
					if b.ToolUseID == "info" {
						raw = b.Content
					}
				}
			}
			var got struct {
				Model, Template string
				Tools           []string
				Tokens          tools.ContextTokenBreakdown `json:"estimated_context_tokens"`
			}
			if json.Unmarshal([]byte(raw), &got) != nil || got.Model != r.Model || got.Template != "freehand" || got.Tokens.Total == 0 || !slices.EqualFunc(got.Tools, r.Tools, func(name string, s protocol.ToolSchema) bool { return name == s.Name }) {
				t.Fatalf("bad runtime info %s", raw)
			}
			for _, bad := range []string{a.cfg.WorkspaceDir, "private-marker", "Choose how to solve", "api_key"} {
				if strings.Contains(raw, bad) {
					t.Fatalf("leaked %q", bad)
				}
			}
			if !strings.Contains(r.RuntimeTail, "tools 2 (errors 0, writes 0)") {
				t.Fatal(r.RuntimeTail)
			}
		case 4:
			if strings.Contains(r.RuntimeTail, "tools 2") {
				t.Fatal("meter leaked across turns")
			}
		default:
			t.Fatal("unexpected call")
		}
		return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("done")}}, nil
	})
	for i := 0; i < 2; i++ {
		if i > 0 {
			a.AddMessage("continue")
		}
		if err := a.RunWithOptions(t.Context(), RunOptions{SessionID: "s"}); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 4 {
		t.Fatal(calls)
	}
	ctx := context.WithValue(tools.WithSessionID(t.Context(), "s"), runtimeInfoKey{}, &freeHandRuntimeInfo{session: "s", names: []string{"runtime_info"}})
	scope := a.toolHandler.NewReadOnlyTaskCapabilities("fixture", "v1", "test", 1, []string{"read_file"}, func(context.Context) bool { return true })
	for _, bad := range []context.Context{t.Context(), tools.WithSessionID(ctx, "other"), conversation.WithUsageContext(ctx, conversation.UsageContext{JobID: "job"}), a.toolHandler.WithTaskCapabilities(ctx, scope)} {
		if _, err := a.runtimeInfo(bad, struct{}{}); err == nil {
			t.Fatal("unrelated context accepted")
		}
	}
	a.ApplyTemplate(templates.AgentTemplate{ID: "default"})
	if a.toolHandler.Get("runtime_info") != nil {
		t.Fatal("leaked runtime tool")
	}
}

func TestFreeHandCacheSuffix(t *testing.T) {
	a := newTestAgent(t, 1_000_000)
	a.RegisterTools()
	useFreeHand(t, a)
	for i := 0; i < 22; i++ {
		id := fmt.Sprintf("r%d", i)
		a.appendMessage(protocol.NewMessage(protocol.RoleAssistant, protocol.ToolUseBlock(id, "read_file", nil)))
		a.appendMessage(protocol.NewMessage(protocol.RoleUser, protocol.ToolResultBlock(id, strings.Repeat("old text ", 100))))
	}
	a.appendMessage(protocol.NewMessage(protocol.RoleAssistant, protocol.ToolUseBlock("d", "working_context", map[string]any{"action": "drop", "ids": []any{"r20"}})))
	a.appendMessage(protocol.NewMessage(protocol.RoleUser, protocol.ToolResultBlock("d", workingContextReceipt)))
	ctx := tools.WithSessionID(t.Context(), "s")
	got, err := a.editWorkingContext(ctx, contextEdit{Action: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(got.Text, "\n")
	if len(lines) != 22 {
		t.Fatal(got.Text)
	}
	var prior int
	for i, line := range lines[2:] {
		var id, state string
		var raw, visible, suffix int
		if _, err := fmt.Sscanf(line, "%q read_file %d/%d/%d %s", &id, &raw, &visible, &suffix, &state); err != nil || suffix <= prior || (id == "r20") != (visible < raw) {
			t.Fatal(line, err)
		}
		prior = suffix
		if id != fmt.Sprintf("r%d", 21-i) {
			t.Fatal(line)
		}
	}
	more, err := a.editWorkingContext(ctx, contextEdit{Action: "inspect", Offset: 20})
	if err != nil || len(strings.Split(more.Text, "\n")) != 4 || !strings.Contains(more.Text, `"r0"`) {
		t.Fatal(more.Text, err)
	}
}
