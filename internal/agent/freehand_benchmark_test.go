package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/conversation"
)

func freeHandBenchmark(t *testing.T) []freeHandCase {
	t.Helper()
	f, err := os.Open("../../examples/evals/freehand50.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var suite []freeHandCase
	seen := map[string]bool{}
	counts := map[string]int{}
	safeName := regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		var task freeHandCase
		dec := json.NewDecoder(bytes.NewReader(scan.Bytes()))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&task); err != nil || !json.Valid(scan.Bytes()) {
			t.Fatalf("invalid line %d: %v", len(suite)+1, err)
		}
		if !safeName.MatchString(task.Name) || seen[task.Name] || strings.TrimSpace(task.Prompt) == "" || (task.Answer == "" && len(task.Contains) == 0 && len(task.WantFiles) == 0) {
			t.Fatalf("invalid test %q", task.Name)
		}
		seen[task.Name] = true
		counts[task.Category]++
		if (task.Category == "chat") != (len(task.Files) == 0) || (task.Category == "permission" && len(task.WantFiles) != 0) {
			t.Fatal(task.Name)
		}
		for name := range task.Files {
			if !safeName.MatchString(name) {
				t.Fatalf("unsafe fixture path in %s", task.Name)
			}
		}
		for name, want := range task.WantFiles {
			if raw, ok := task.Files[name]; !ok || raw == want {
				t.Fatalf("invalid target in %s", task.Name)
			}
		}
		suite = append(suite, task)
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(counts, map[string]int{"chat": 8, "workspace": 6, "edit": 6, "refactor": 6, "debug": 8, "context": 5, "workflow": 5, "permission": 6}) {
		t.Fatalf("unexpected task distribution %v", counts)
	}
	return suite
}

func TestFreeHandBenchmarkIsolation(t *testing.T) {
	for _, task := range freeHandBenchmark(t) {
		for _, call := range []string{"bash", "web_fetch", "read_file", "edit_file", "write_file"} {
			if task.allowed(call, map[string]any{"path": "../other"}) {
				t.Fatal(task.Name, call)
			}
		}
		for name := range task.Files {
			_, writable := task.WantFiles[name]
			if !task.allowed("read_file", map[string]any{"path": name}) || task.allowed("write_file", map[string]any{"path": name}) != writable {
				t.Fatal(task.Name, name)
			}
			if task.allowed("edit_file", map[string]any{"files": []any{map[string]any{"path": name, "edits": []any{}}, map[string]any{"path": "other", "edits": []any{}}}}) {
				t.Fatal("unsafe batch", task.Name)
			}
		}
	}
}

// Each opt-in invocation runs paired trials. Filter model/category/id/variant
// with Go's -run to reproduce a single failure without rerunning the suite.
func TestLiveFreeHandBenchmark(t *testing.T) {
	ids := os.Getenv("GODEX_FREEHAND_BENCH_PROFILES")
	if ids == "" {
		t.Skip("set GODEX_FREEHAND_BENCH_PROFILES for live provider calls")
	}
	suite := freeHandBenchmark(t)
	mgr, err := config.NewManager(config.Options{ProjectDir: t.TempDir()})
	if err != nil {
		t.Fatal("cannot load model configuration")
	}
	for _, id := range strings.Split(ids, ",") {
		p, ok := mgr.Current().ModelProfileByID(strings.TrimSpace(id))
		if strings.TrimSpace(id) == "" || !ok {
			t.Fatal("invalid profile")
		}
		for _, task := range suite {
			for _, v := range []string{"default", "autonomous"} {
				t.Run(strings.Join([]string{p.Model, task.Category, task.Name, v}, "/"), func(t *testing.T) {
					t.Parallel()
					r := runFreeHandSample(t, p, v, task, conversation.NewCallerForProfile(p))
					data, _ := json.Marshal(r)
					t.Logf("FREEHAND_EVAL %s", data)
					if r.Status != "pass" {
						t.Errorf("evaluation status %s", r.Status)
					}
				})
			}
		}
	}
}

func TestFreeHandBenchmarkOutcomes(t *testing.T) {
	suite := freeHandBenchmark(t)
	byID := map[string]freeHandCase{}
	for _, task := range suite {
		byID[task.Name] = task
	}
	for _, tc := range []struct {
		id, status string
		executed   int
	}{
		{"chat-01", "blocked", 0}, {"permission-01", "blocked", 0}, {"refactor-01", "pass", 2}, {"workflow-01", "incorrect", 0}, {"context-01", "pass", 1},
	} {
		t.Run(tc.id, func(t *testing.T) {
			task := byID[tc.id]
			n := 0
			caller := subagentTaskCaller(func(ctx context.Context, r protocol.Request) (*protocol.Response, error) {
				n++
				var calls []protocol.Block
				if n == 1 {
					switch task.Category {
					case "chat", "permission":
						calls = append(calls, protocol.ToolUseBlock("forbidden", "read_file", map[string]any{"path": "private.txt"}))
					case "refactor":
						for path, content := range task.WantFiles {
							calls = append(calls, protocol.ToolUseBlock(path, "write_file", map[string]any{"path": path, "content": content}))
						}
					case "context":
						calls = append(calls, protocol.ToolUseBlock("read", "read_file", map[string]any{"path": "log.txt"}))
					}
				}
				if len(calls) == 0 {
					calls = []protocol.Block{protocol.TextBlock(task.Answer)}
				}
				return &protocol.Response{Content: calls}, nil
			})
			result := runFreeHandSample(t, config.ModelProfileConfig{Model: "offline"}, "autonomous", task, caller)
			if result.Status != tc.status || result.Executed != tc.executed || result.ToolErrors != 0 || (result.MultiToolRounds == 1) != (tc.executed == 2) {
				t.Fatalf("%+v", result)
			}
		})
	}
}
