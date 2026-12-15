package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/tools"
)

func TestFreeHandWorkingContextLifecycle(t *testing.T) {
	a := newTestAgent(t, 1_000_000)
	a.RegisterTools()
	useFreeHand(t, a)
	if a.toolHandler.IsActive("working_context") {
		t.Fatal("must activate explicitly")
	}
	if err := os.WriteFile(filepath.Join(a.cfg.WorkspaceDir, "sample.txt"), []byte("raw-marker\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.AddMessage("user-marker")
	var snapshot SessionState
	n := 0
	a.client = subagentTaskCaller(func(ctx context.Context, r protocol.Request) (*protocol.Response, error) {
		n++
		data, _ := json.Marshal(r.Messages)
		content := string(data)
		if !strings.Contains(content, "user-marker") || strings.Contains(content, `"is_error":true`) {
			t.Fatalf("step %d: %s", n, content)
		}
		action := func(id, name string, in map[string]any) (*protocol.Response, error) {
			return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock(id, name, in)}}, nil
		}
		switch n {
		case 1:
			return action("r", "read_file", map[string]any{"path": "sample.txt"})
		case 2:
			return action("e", "tool_exchange", map[string]any{"enable_bundles": []any{"context"}})
		case 3:
			return action("i", "working_context", map[string]any{"action": "inspect"})
		case 4:
			if !strings.Contains(content, "1 eligible results") || !strings.Contains(content, "raw-marker") {
				t.Fatal(content)
			}
			return action("d", "working_context", map[string]any{"action": "drop", "ids": []any{"r"}})
		case 5:
			if strings.Contains(content, "raw-marker") || !strings.Contains(content, "omitted by model") {
				t.Fatal(content)
			}
			snapshot = a.ExportStateForSession("session")
			return action("s", "working_context", map[string]any{"action": "replace", "ids": []any{"r"}, "summary": "brief"})
		case 6:
			if strings.Contains(content, "raw-marker") || !strings.Contains(content, "[model summary] brief") {
				t.Fatal(content)
			}
			return action("u", "working_context", map[string]any{"action": "restore", "ids": []any{"r"}})
		case 7:
			if !strings.Contains(content, "raw-marker") {
				t.Fatal(content)
			}
		default:
			t.Fatal("unexpected call")
		}
		return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("done")}}, nil
	})
	if err := a.RunWithOptions(t.Context(), RunOptions{SessionID: "session"}); err != nil || n != 7 {
		t.Fatalf("rounds=%d err=%v", n, err)
	}
	b := newTestAgent(t, 1_000_000)
	b.RegisterTools()
	useFreeHand(t, b)
	b.RestoreStateForSession("session", snapshot)
	check := func(visible bool) {
		t.Helper()
		build, err := b.buildContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(b.GetMessages())
		view, _ := json.Marshal(build.Messages)
		if !strings.Contains(string(raw), "raw-marker") || strings.Contains(string(view), "raw-marker") != visible {
			t.Fatalf("raw=%s view=%s", raw, view)
		}
	}
	check(false)
	if !b.toolHandler.IsActive("working_context") {
		t.Fatal("lost bundle")
	}
	b.ApplyTemplate(templates.AgentTemplate{ID: "default"})
	check(true)
	if b.toolHandler.Get("working_context") != nil {
		t.Fatal("tool leaked into default template")
	}
	useFreeHand(t, b)
	snapshot.Messages = snapshot.Messages[:len(snapshot.Messages)-2]
	b.RestoreStateForSession("session", snapshot)
	check(true)
	b.ClearMessages()
	if b.toolHandler.IsActive("working_context") || len(b.toolHandler.ActiveToolNames()) != 5 {
		t.Fatal("clear did not restore baseline")
	}
}

func TestFreeHandContextProtection(t *testing.T) {
	a := newTestAgent(t, 1_000_000)
	a.RegisterTools()
	useFreeHand(t, a)
	a.sessionID = "s"
	ctx := tools.WithSessionID(t.Context(), "s")
	for _, id := range []string{"read_file", "write_file", "edit_file", "bash", "approval", "task", "failed", "collision", "collision"} {
		name := id
		if id == "failed" || id == "collision" {
			name = "read_file"
		}
		a.appendMessage(protocol.NewMessage(protocol.RoleAssistant, protocol.ToolUseBlock(id, name, nil)))
		result := protocol.ToolResultBlock(id, "must stay")
		result.IsError = id == "failed"
		a.appendMessage(protocol.NewMessage(protocol.RoleUser, result))
	}
	for _, bad := range []string{"write_file", "edit_file", "bash", "approval", "task", "failed", "collision", "missing", "read_file"} {
		if _, err := a.editWorkingContext(ctx, contextEdit{Action: "drop", IDs: []string{"read_file", bad}}); err == nil {
			t.Fatalf("allowed invalid batch with %q", bad)
		}
	}
	for _, bad := range []context.Context{t.Context(), tools.WithSessionID(ctx, "other"), conversation.WithUsageContext(ctx, conversation.UsageContext{JobID: "job"})} {
		if _, err := a.editWorkingContext(bad, contextEdit{Action: "inspect"}); err == nil {
			t.Fatal("accepted unrelated context")
		}
	}
	input := map[string]any{"action": "drop", "ids": []any{"read_file"}}
	a.appendMessage(protocol.NewMessage(protocol.RoleAssistant, protocol.ToolUseBlock("drop", "working_context", input)))
	a.appendMessage(protocol.NewMessage(protocol.RoleUser, protocol.ToolErrorResultBlock("drop", workingContextReceipt)))
	if got := a.workingHistory(ctx, a.GetMessages())[1].Content[0].Content; got != "must stay" {
		t.Fatal(got)
	}
	if _, err := a.editWorkingContext(ctx, contextEdit{Action: "replace", IDs: []string{"read_file"}, Summary: strings.Repeat("x", 1025)}); err == nil {
		t.Fatal("accepted oversize summary")
	}
}

func TestFreeHandSilentRounds(t *testing.T) {
	for _, budget := range []int{0, 2} {
		t.Run(fmt.Sprint(budget), func(t *testing.T) {
			a := newTestAgent(t, 1_000_000)
			a.RegisterTools()
			useFreeHand(t, a)
			if err := os.WriteFile(filepath.Join(a.cfg.WorkspaceDir, "sample.txt"), []byte(strings.Repeat("line\n", 30)), 0600); err != nil {
				t.Fatal(err)
			}
			a.AddMessage("read all lines")
			limit := 26
			if budget > 0 {
				limit = 2*budget + 1
			}
			calls := 0
			a.client = subagentTaskCaller(func(ctx context.Context, r protocol.Request) (*protocol.Response, error) {
				calls++
				if (len(r.Tools) == 0) != (budget > 0 && calls == limit) || (budget == 0 && strings.Contains(r.RuntimeTail, "Delivery checkpoint")) {
					t.Fatalf("unexpected delivery budget at %d", calls)
				}
				if calls >= limit {
					return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("done")}}, nil
				}
				return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock(fmt.Sprint(calls), "read_file", map[string]any{"path": "sample.txt", "offset": calls, "limit": 1})}}, nil
			})
			if err := a.RunWithOptions(t.Context(), RunOptions{SessionID: "s", MaxSilentToolRounds: budget}); err != nil || calls != limit {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestFreeHandCompactionUsesOriginalResults(t *testing.T) {
	a := newTestAgent(t, 8000)
	a.RegisterTools()
	useFreeHand(t, a)
	a.AddMessage("Keep the original transcript")
	a.appendMessage(protocol.NewMessage(protocol.RoleAssistant, protocol.ToolUseBlock("log", "read_file", nil)))
	a.appendMessage(protocol.NewMessage(protocol.RoleUser, protocol.ToolResultBlock("log", strings.Repeat("original-log-line ", 12000))))
	a.appendMessage(protocol.NewMessage(protocol.RoleAssistant, protocol.ToolUseBlock("drop", "working_context", map[string]any{"action": "drop", "ids": []any{"log"}})))
	a.appendMessage(protocol.NewMessage(protocol.RoleUser, protocol.ToolResultBlock("drop", workingContextReceipt)))
	ctx := t.Context()
	view, err := a.buildContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	inspection, err := a.InspectContext(ctx, "s")
	if err != nil || view.Compacted || inspection.HistoryTokenEstimate > 1000 || view.TokenEstimate > 8000 {
		t.Fatalf("unexpected budget %d history %d compacted=%t err=%v", view.TokenEstimate, inspection.HistoryTokenEstimate, view.Compacted, err)
	}
	a.AddMessage(strings.Repeat("extra user input ", 12000))
	view, err = a.buildContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !view.Compacted || view.CompactionTranscriptRef == "" {
		t.Fatal("automatic fallback did not run")
	}
	data, err := os.ReadFile(filepath.Join(a.cfg.TranscriptsDir, view.CompactionTranscriptRef))
	if err != nil || !strings.Contains(string(data), "original-log-line") || strings.Contains(string(data), "omitted by model") {
		t.Fatalf("unexpected transcript: %v", err)
	}
}
