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

	"github.com/tim5wang/godex/internal/contracts/protocol"
)

// Run real tools on an isolated copy of Godex's modelcontext package. Only
// the model is scripted. Interrupt after the edit receipt reaches a checkpoint,
// then resume in a fresh agent without replaying the write.
func TestFreeHandLongTaskResume(t *testing.T) {
	a := newTestAgent(t, 1000000)
	a.RegisterTools()
	useFreeHand(t, a)
	root := a.cfg.WorkspaceDir
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/isolated\n\ngo 1.22\n")
	const original = "return len([]byte(text)) > MaxVisibleToolResultBytes"
	const broken = "return len([]byte(text)) >= MaxVisibleToolResultBytes"
	var want string
	var calls []protocol.Block
	for _, name := range []string{"compress.go", "compress_test.go", "tool_results.go"} {
		raw, err := os.ReadFile(filepath.Join("../core/modelcontext", name))
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		if name == "tool_results.go" {
			want = src
			if strings.Count(src, original) != 1 {
				t.Fatal("update regression fixture")
			}
			src = strings.Replace(src, original, broken, 1)
		}
		write(name, src)
		for line, lines := 1, strings.Count(src, "\n"); line <= lines; line += 25 {
			calls = append(calls, protocol.ToolUseBlock(fmt.Sprintf("page-%d", len(calls)), "read_file", map[string]any{"path": name, "offset": line, "limit": 25}))
		}
	}
	write("boundary_test.go", `package modelcontext
import (
	"strings"
	"testing"
)
func TestExactBoundary(t *testing.T) {
	if TooLargeForModel(strings.Repeat("x", MaxVisibleToolResultBytes)) {
		t.Fatal("exact limit must fit")
	}
}
`)
	test := func(id string) protocol.Block {
		return protocol.ToolUseBlock(id, "bash", map[string]any{"command": "go test -count=1 ."})
	}
	calls = append(calls, test("before"), protocol.ToolUseBlock("fix", "edit_file", map[string]any{"path": "tool_results.go", "old_text": broken, "new_text": original}))
	if len(calls) < 25 {
		t.Fatal("expected more than 24 tool rounds")
	}
	a.cfg.MaxTurns = len(calls) + 5
	a.AddMessage("Check the package and fix the exact-size regression, then verify the tests.")
	const sid = "freehand-resume"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var checkpoint []byte
	round := 0
	a.client = subagentTaskCaller(func(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
		if round >= len(calls) {
			t.Fatal("dispatch after cancellation")
		}
		if round > 0 {
			result := req.Messages[len(req.Messages)-1].Content[0]
			id := calls[round-1].ID
			if id == "before" && (!strings.Contains(result.Content, "exact limit must fit") || !strings.Contains(result.Content, "FAIL")) {
				t.Fatal("expected the boundary test to fail before the edit")
			}
			if result.ToolUseID != id || (id != "before" && result.IsError) {
				t.Fatalf("round %d: %.400s", round, result.Content)
			}
		}
		round++
		return &protocol.Response{Content: []protocol.Block{calls[round-1]}}, nil
	})
	err := a.RunWithOptions(ctx, RunOptions{SessionID: sid, Checkpoint: func() {
		if round != len(calls) || checkpoint != nil {
			return
		}
		state := a.ExportStateForSession(sid)
		last := state.Messages[len(state.Messages)-1].Content[0]
		if last.ToolUseID != "fix" || last.IsError {
			return
		}
		var err error
		checkpoint, err = json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
	}})
	if !errors.Is(err, context.Canceled) || len(checkpoint) == 0 {
		t.Fatalf("round %d checkpoint=%d err=%v", round, len(checkpoint), err)
	}
	var state SessionState
	if err := json.Unmarshal(checkpoint, &state); err != nil {
		t.Fatal(err)
	}
	b := New(a.cfg)
	b.RegisterTools()
	useFreeHand(t, b)
	b.RestoreStateForSession(sid, state)
	resumed := 0
	b.client = subagentTaskCaller(func(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
		resumed++
		last := req.Messages[len(req.Messages)-1].Content[0]
		switch resumed {
		case 1:
			if last.ToolUseID != "fix" || len(req.Tools) != 5 || !strings.Contains(req.RuntimeTail, "[run] round 1 ") {
				t.Fatal("incorrect restored state")
			}
			return &protocol.Response{Content: []protocol.Block{test("after")}}, nil
		case 2:
			if last.ToolUseID != "after" || last.IsError || !strings.Contains(last.Content, "ok") {
				t.Fatalf("verification: %.400s", last.Content)
			}
			return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("verified")}}, nil
		default:
			t.Fatal("unexpected replay")
			return nil, nil
		}
	})
	if err := b.RunWithOptions(t.Context(), RunOptions{SessionID: sid}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, "tool_results.go"))
	if err != nil || string(got) != want || resumed != 2 {
		t.Fatalf("wrong final source or continuation: %v", err)
	}
	t.Logf("%d calls before interruption, verified in %d after restore", round, resumed)
}
