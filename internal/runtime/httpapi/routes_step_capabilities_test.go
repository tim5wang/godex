package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/services/commands"
	"github.com/tim5wang/godex/internal/services/usage"
)

const stepCapabilityControl = "task_capabilities"

func TestStepTaskCapabilitiesNarrowAndIsolate(t *testing.T) {
	var calls int
	projectDir := t.TempDir()
	handler, service, keys := newScopedStepHandler(t, newTestConfig(t), projectDir, func(_ context.Context, req protocol.Request) (*protocol.Response, error) {
		calls++
		switch calls {
		case 1:
			checkStepSchemas(t, req, stepCapabilityControl)
			assertScopedStepContext(t, req)
			return stepToolCall("guessed", "read_file", map[string]any{"path": "fixture.txt"}), nil
		case 2:
			checkStepResult(t, req, "guessed", true, "needs selection")
			return stepToolCall("list", stepCapabilityControl, map[string]any{"action": "list"}), nil
		case 3:
			checkStepActions(t, req, "list")
			return stepToolCall("select", stepCapabilityControl, map[string]any{"action": "select", "name": "read_file"}), nil
		case 4:
			checkStepSchemas(t, req, stepCapabilityControl, "read_file")
			return stepToolCall("read", "read_file", map[string]any{"path": "fixture.txt"}), nil
		case 5:
			checkStepResult(t, req, "read", false, "workspace witness")
			return stepToolCall("bash", "bash", map[string]any{"command": "echo should-not-run"}), nil
		case 6:
			checkStepResult(t, req, "bash", true, "")
			return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("first key result")}}, nil
		case 7:
			checkStepSchemas(t, req, stepCapabilityControl)
			return stepToolCall("reply-list", stepCapabilityControl, map[string]any{"action": "list"}), nil
		case 8:
			checkStepActions(t, req, "reply-list")
			return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("reply completed")}}, nil
		default:
			return nil, fmt.Errorf("unexpected model call %d", calls)
		}
	})
	if _, err := service.RememberMemory(t.Context(), memory.SaveInput{
		Title: "inspect", Summary: "private-service-memory-witness", Content: "private-service-memory-witness", Type: memory.TypeIdentity,
	}); err != nil {
		t.Fatal(err)
	}
	first := newScopedStepKey(t, keys, "first", projectDir)
	peer := newScopedStepKey(t, keys, "peer", projectDir)
	root := "/v1/agent-steps"
	path := root + "/shared"
	body := `{"step_id":"shared","prompt":"inspect","context":{"recall":["godex://memory"]},"tools":{"sandbox":["read_file","find","ls"]}}`
	post := scopedStepRequest(handler, first.Secret, http.MethodPost, "/v1/gateway/inspect", body)
	result := decodeScopedStep(t, post)
	if result.Text != "first key result" || result.SessionID == "" {
		t.Fatalf("first Step = %+v", result)
	}
	got := decodeScopedStep(t, scopedStepRequest(handler, first.Secret, http.MethodGet, path, ""))
	other := decodeScopedStep(t, scopedStepRequest(handler, peer.Secret, http.MethodGet, path, ""))
	if got.SessionID != result.SessionID || got.Text != result.Text || other.SessionID == result.SessionID || other.Text != "" {
		t.Fatalf("Step tracking sessions: owner=%+v, peer=%+v", got, other)
	}
	stolen := fmt.Sprintf(`{"step_id":"shared","prompt":"continue","session_id":%q}`, result.SessionID)
	if rr := scopedStepRequest(handler, peer.Secret, http.MethodPost, root, stolen); rr.Code != http.StatusBadRequest {
		t.Fatalf("using another key's session: %d %s", rr.Code, rr.Body)
	}
	waitScopedStepIdle(t, service)
	reply := scopedStepRequest(handler, first.Secret, http.MethodPost, path+"/reply", `{"text":"continue"}`)
	if reply.Code != http.StatusOK {
		t.Fatalf("Step reply: %d %s", reply.Code, reply.Body)
	}
	waitScopedStepIdle(t, service)
	got = decodeScopedStep(t, scopedStepRequest(handler, first.Secret, http.MethodGet, path, ""))
	if !strings.HasSuffix(got.Text, "\nreply completed") {
		t.Fatalf("Step reply result = %+v", got)
	}
	if err := service.SaveAgentTemplate(templates.AgentTemplate{ID: "step-reader", Name: "Step reader"}); err != nil {
		t.Fatal(err)
	}
	tracked := decodeScopedStep(t, scopedStepRequest(handler, first.Secret, http.MethodGet, path, ""))
	if tracked.SessionID != result.SessionID || tracked.Text != got.Text {
		t.Fatalf("removing template actions changed tracking: %+v", tracked)
	}
	if rr := scopedStepRequest(handler, first.Secret, http.MethodPost, root, body); rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("disabled template capability policy: %d %s", rr.Code, rr.Body)
	}
}

func TestStepTaskCapabilitiesRejectBusyAndRevokedCalls(t *testing.T) {
	projected := make(chan struct{})
	proceed := make(chan struct{})
	var calls int
	projectDir := t.TempDir()
	handler, _, keys := newScopedStepHandler(t, newTestConfig(t), projectDir, func(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
		calls++
		switch calls {
		case 1:
			checkStepSchemas(t, req, stepCapabilityControl)
			return stepToolCall("select", stepCapabilityControl, map[string]any{"action": "select", "name": "read_file"}), nil
		case 2:
			checkStepSchemas(t, req, stepCapabilityControl, "read_file")
			close(projected)
			select {
			case <-proceed:
				return stepToolCall("revoked", "read_file", map[string]any{"path": "fixture.txt"}), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case 3:
			checkStepSchemas(t, req)
			checkStepResult(t, req, "revoked", true, "unavailable")
			return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("revocation observed")}}, nil
		default:
			return nil, fmt.Errorf("unexpected model call %d", calls)
		}
	})
	key := newScopedStepKey(t, keys, "revoked", projectDir)
	const path = "/v1/agent-steps"
	body := `{"step_id":"busy","prompt":"inspect","tools":{"sandbox":["read_file"]}}`
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- scopedStepRequest(handler, key.Secret, http.MethodPost, path, body) }()
	unblock := sync.OnceFunc(func() { close(proceed) })
	defer unblock()
	select {
	case <-projected:
	case rr := <-done:
		t.Fatalf("Step ended before projection: %d %s", rr.Code, rr.Body)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for action schema")
	}
	if rr := scopedStepRequest(handler, key.Secret, http.MethodPost, path, body); rr.Code != http.StatusConflict {
		t.Fatalf("overlapping Step: %d %s", rr.Code, rr.Body)
	}
	disabled := false
	if _, err := keys.UpdateBizKey(key.Key.ID, usage.BizKeyUpdateRequest{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	unblock()
	select {
	case rr := <-done:
		if got := decodeScopedStep(t, rr); got.Text != "revocation observed" {
			t.Fatalf("Step result after revocation = %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for revoked call result")
	}
}

func TestStepTaskCapabilitiesRequireSeparateProject(t *testing.T) {
	cfg := newTestConfig(t)
	handler, _, keys := newScopedStepHandler(t, cfg, t.TempDir(), func(context.Context, protocol.Request) (*protocol.Response, error) {
		t.Error("invalid project reached the model")
		return nil, fmt.Errorf("invalid project")
	})
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(cfg.WorkspaceDir, alias); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"missing": "", "overlap": cfg.WorkspaceDir, "symlink": alias} {
		t.Run(name, func(t *testing.T) {
			key := newScopedStepKey(t, keys, name, dir)
			rr := scopedStepRequest(handler, key.Secret, http.MethodPost, "/v1/agent-steps", `{"prompt":"inspect"}`)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("invalid Step project: %d %s", rr.Code, rr.Body)
			}
		})
	}
}

func assertScopedStepContext(t *testing.T, req protocol.Request) {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Error(err)
		return
	}
	for _, unwanted := range []string{"private-service-memory-witness", "# Tool Availability", "# Skill Availability"} {
		if strings.Contains(string(data)+req.RuntimeTail, unwanted) {
			t.Errorf("scoped Step received %q", unwanted)
		}
	}
}

type scopedStepCaller func(context.Context, protocol.Request) (*protocol.Response, error)

func (f scopedStepCaller) Call(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
	return f(ctx, req)
}

func newScopedStepHandler(t *testing.T, cfg *config.Config, projectDir string, caller scopedStepCaller) (http.Handler, *backend.Service, *usage.Service) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(projectDir, "fixture.txt"), []byte("workspace witness\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := usage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	keys := usage.NewService(store)
	service := backend.NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := service.CancelIdleSessions(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := service.SaveAgentTemplate(templates.AgentTemplate{
		ID: "step-reader", Name: "Step reader", Tools: []string{"find", "grep", "bash"},
		StepTaskActions: []string{"read_file", "find", "grep"},
	}); err != nil {
		t.Fatal(err)
	}
	return NewHandler(newTestManager(t, cfg), service, nil, nil, nil, nil, keys), service, keys
}

func newScopedStepKey(t *testing.T, keys *usage.Service, name, projectDir string) *usage.BizKeyCreateResponse {
	t.Helper()
	key, err := keys.CreateBizKey(usage.BizKeyCreateRequest{
		Name: name, Pin: "123456", TemplateID: "step-reader", ProjectDir: projectDir, SandboxTools: []string{"read_file", "!find", "ls"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func waitScopedStepIdle(t *testing.T, service *backend.Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := service.WaitIdleSessions(ctx); err != nil {
		t.Fatal(err)
	}
}

func scopedStepRequest(handler http.Handler, secret, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr
}

func decodeScopedStep(t *testing.T, rr *httptest.ResponseRecorder) stepResponse {
	t.Helper()
	var result stepResponse
	if rr.Code != http.StatusOK {
		t.Fatalf("Step request: %d %s", rr.Code, rr.Body)
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func stepToolCall(id, name string, args map[string]any) *protocol.Response {
	return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock(id, name, args)}}
}

func checkStepSchemas(t *testing.T, req protocol.Request, want ...string) {
	t.Helper()
	var got []string
	for _, schema := range req.Tools {
		got = append(got, schema.Name)
	}
	if !slices.Equal(got, want) {
		t.Errorf("model schemas = %v, want %v", got, want)
	}
}

func checkStepActions(t *testing.T, req protocol.Request, id string) {
	t.Helper()
	var result struct {
		Actions []struct{ Name string }
	}
	output := checkStepResult(t, req, id, false, "")
	if err := json.Unmarshal([]byte(output), &result); err != nil || len(result.Actions) != 1 || result.Actions[0].Name != "read_file" {
		t.Errorf("listed capabilities = %s (%v)", output, err)
	}
}

func checkStepResult(t *testing.T, req protocol.Request, id string, failed bool, contains string) string {
	t.Helper()
	for _, msg := range req.Messages {
		for _, block := range msg.Content {
			if block.Type == protocol.BlockToolResult && block.ToolUseID == id {
				var result struct{ Status string }
				_ = json.Unmarshal([]byte(block.Content), &result)
				if (block.IsError || result.Status == "error") != failed || !strings.Contains(block.Content, contains) {
					t.Errorf("tool result %s = %+v, want error=%v with %q", id, block, failed, contains)
				}
				return block.Content
			}
		}
	}
	t.Errorf("missing tool result %s", id)
	return ""
}
