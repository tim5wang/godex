package backend

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/services/commands"
)

// sideQueryProbeCaller answers both shapes of request a /btw test produces: a
// main turn (parked on mainGate) and a side question (recognised from the
// instruction block the agent appends). Recognising the side question from the
// request itself is what lets one test prove BOTH "the main run is still
// running" and "the side question was answered anyway".
type sideQueryProbeCaller struct {
	mu       sync.Mutex
	requests []protocol.Request

	mainStarted chan struct{}
	mainGate    chan struct{}
	sideStarted chan struct{}
	sideGate    chan struct{}

	sideAnswer  string
	sideToolUse bool
	sideErr     error
}

func (c *sideQueryProbeCaller) Call(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
	side := requestIsSideQuery(req)
	c.mu.Lock()
	c.requests = append(c.requests, req)
	c.mu.Unlock()

	if side {
		signalOnce(c.sideStarted)
		if c.sideGate != nil {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-c.sideGate:
			}
		}
		if c.sideErr != nil {
			return nil, c.sideErr
		}
		if c.sideToolUse {
			return &protocol.Response{Content: []protocol.Block{
				protocol.TextBlock("我需要先读一下文件。"),
				protocol.ToolUseBlock("call-1", "read_file", map[string]interface{}{"path": "README.md"}),
			}}, nil
		}
		return &protocol.Response{Content: []protocol.Block{protocol.TextBlock(c.sideAnswer)}}, nil
	}

	signalOnce(c.mainStarted)
	if c.mainGate != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.mainGate:
		}
	}
	return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("main done")}}, nil
}

// Stream delegates to Call so the streaming entry point is exercised too; the
// side query prefers Stream, and leaving it unimplemented would hide a
// regression in that path.
func (c *sideQueryProbeCaller) Stream(ctx context.Context, req protocol.Request, handler conversation.StreamHandler) (*protocol.Response, error) {
	resp, err := c.Call(ctx, req)
	if err != nil || resp == nil || !requestIsSideQuery(req) {
		return resp, err
	}
	for _, block := range resp.Content {
		if block.Type == protocol.BlockText && handler.OnTextDelta != nil {
			handler.OnTextDelta(block.Text)
		}
	}
	return resp, nil
}

func (c *sideQueryProbeCaller) sideRequests() []protocol.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []protocol.Request
	for _, req := range c.requests {
		if requestIsSideQuery(req) {
			out = append(out, req)
		}
	}
	return out
}

func signalOnce(ch chan struct{}) {
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

// requestIsSideQuery detects a side question from the request the agent built.
// The instruction block is the marker; if the guidance is ever deleted, every
// side-query test here fails, which is the point.
func requestIsSideQuery(req protocol.Request) bool {
	for _, msg := range req.Messages {
		for _, block := range msg.Content {
			if strings.Contains(block.Text, "这是一次侧问") {
				return true
			}
		}
	}
	return false
}

func newSideQueryCaller(answer string) *sideQueryProbeCaller {
	return &sideQueryProbeCaller{
		mainStarted: make(chan struct{}, 1),
		mainGate:    make(chan struct{}),
		sideStarted: make(chan struct{}, 8),
		sideAnswer:  answer,
	}
}

// newSideQueryService builds a backend whose shared dependencies (and therefore
// this session's agent) use the probe caller. It cannot reuse newTestService:
// that helper only takes a *stubCaller.
func newSideQueryService(t *testing.T, cfg *config.Config, caller *sideQueryProbeCaller) *Service {
	t.Helper()
	shared := agent.NewSharedDependenciesWithCaller(cfg, caller)
	return trackTestService(cfg, NewService(cfg, shared, commands.NewService(cfg)))
}

func isSideQueryEventType(eventType events.EventType) bool {
	switch eventType {
	case events.EventSideQueryStarted, events.EventSideQueryDelta,
		events.EventSideQueryCompleted, events.EventSideQueryFailed:
		return true
	default:
		return false
	}
}

func mustParseCommand(t *testing.T, line string) commands.Command {
	t.Helper()
	cmd, ok := commands.Parse(line)
	if !ok {
		t.Fatalf("failed to parse command %q", line)
	}
	return cmd
}

// TestSideQueryDoesNotAcquireTurnLock is the load-bearing test: it reproduces
// the exact scenario /btw exists for — a long main run in flight — and asserts
// the side question is neither queued nor blocking.
//
// The failure this guards against is subtle: an implementation that reused
// SubmitAsync would still return a *result*, just a queued one, so the feature
// would look present while being useless precisely when it is needed
// (turn.go:61-68 sends every inbound message to the queue while a run is active).
func TestSideQueryDoesNotAcquireTurnLock(t *testing.T) {
	cfg := newTestConfig(t)
	caller := newSideQueryCaller("主任务正在跑：当前文件是 side_query.go。")
	service := newSideQueryService(t, cfg, caller)

	opened, err := service.OpenSession(context.Background(), SessionLocator{Channel: "web", Key: "side-query-lock"})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	if _, err := service.SubmitAsync(context.Background(), opened.SessionID, message.NewTextEnvelope(message.SourceWeb, opened.SessionID, cfg.LeadName, "long task", time.Now())); err != nil {
		t.Fatalf("submit main turn: %v", err)
	}
	select {
	case <-caller.mainStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the main run to start")
	}

	// The main run is parked inside the provider call. A side question must
	// return immediately rather than waiting for it.
	type outcome struct {
		result SideQueryResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := service.SubmitSideQuery(context.Background(), opened.SessionID, "当前在改哪个文件？", SideQueryOptions{})
		done <- outcome{result: result, err: err}
	}()
	var got outcome
	select {
	case got = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SubmitSideQuery blocked while the main run was active: it must never take the turn lock")
	}
	if got.err != nil {
		t.Fatalf("submit side query: %v", got.err)
	}
	if got.result.Status != SideQueryRunning || got.result.SideQueryID == "" {
		t.Fatalf("expected a running side query with its own id, got %+v", got.result)
	}

	// Nothing was queued: a queued turn would mean the side question went
	// through the turn machinery.
	snapshot, err := service.Snapshot(context.Background(), opened.SessionID)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if len(snapshot.QueuedTurns) != 0 {
		t.Fatalf("a side query must not enqueue a turn, got %+v", snapshot.QueuedTurns)
	}
	if !snapshot.Running {
		t.Fatal("the main run must still be running: the side query must not release or steal its lock")
	}

	// The side answer arrives while the main run is still parked.
	sideResult := waitForSideQueryStatus(t, service, opened.SessionID, got.result.SideQueryID, SideQueryCompleted)
	if !strings.Contains(sideResult.Answer, "side_query.go") {
		t.Fatalf("unexpected side answer: %+v", sideResult)
	}
	stillRunning, err := service.Snapshot(context.Background(), opened.SessionID)
	if err != nil {
		t.Fatalf("snapshot after side answer: %v", err)
	}
	if !stillRunning.Running {
		t.Fatal("the side answer must arrive while the main run is still going")
	}

	// Finally let the main run finish; it must complete normally.
	close(caller.mainGate)
	waitForBackendSnapshot(t, service, opened.SessionID, func(s Snapshot) bool { return !s.Running })
}

// TestSideQueryLeavesNoTrace pins the "no persisted trace" contract from the
// three places a trace could appear: the conversation messages that become the
// next model request, the event journal, and /context's message count.
func TestSideQueryLeavesNoTrace(t *testing.T) {
	cfg := newTestConfig(t)
	caller := newSideQueryCaller("答案：不要用 subagent 实现侧问。")
	service := newSideQueryService(t, cfg, caller)

	opened, err := service.OpenSession(context.Background(), SessionLocator{Channel: "web", Key: "side-query-trace"})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	session, err := service.requireSession(opened.SessionID)
	if err != nil {
		t.Fatalf("require session: %v", err)
	}
	messagesBefore := len(session.agent.GetMessages())

	result, err := service.SubmitSideQuery(context.Background(), opened.SessionID, "侧问为什么不能用 subagent？", SideQueryOptions{Wait: true})
	if err != nil {
		t.Fatalf("submit side query: %v", err)
	}
	if result.Status != SideQueryCompleted {
		t.Fatalf("expected completed side query, got %+v", result)
	}

	// 1. messages: the next model request must be unchanged.
	messagesAfter := session.agent.GetMessages()
	if len(messagesAfter) != messagesBefore {
		t.Fatalf("side query appended to conversation messages: before=%d after=%d", messagesBefore, len(messagesAfter))
	}
	for _, msg := range messagesAfter {
		text := protocol.MessageText(msg)
		if strings.Contains(text, "侧问为什么不能用 subagent") {
			t.Fatalf("side question leaked into conversation messages: %q", text)
		}
		if strings.Contains(text, "不要用 subagent 实现侧问") {
			t.Fatalf("side answer leaked into conversation messages: %q", text)
		}
	}

	// 2. journal + in-memory timeline: no side-query event was retained.
	for _, event := range service.readSessionTimeline(opened.SessionID) {
		if isSideQueryEventType(event.Type) {
			t.Fatalf("side query event reached the journal: %+v", event)
		}
	}
	timeline, err := service.Timeline(context.Background(), opened.SessionID, 0)
	if err != nil {
		t.Fatalf("timeline: %v", err)
	}
	for _, event := range timeline {
		if isSideQueryEventType(event.Type) {
			t.Fatalf("side query event reached the in-memory recorder: %+v", event)
		}
	}

	// 3. /context statistics: the side question is not counted as context.
	inspector, err := service.ContextInspector(context.Background(), opened.SessionID)
	if err != nil {
		t.Fatalf("context inspector: %v", err)
	}
	if inspector.Context.MessageCount != messagesBefore {
		t.Fatalf("side query changed the /context message count: got %d want %d", inspector.Context.MessageCount, messagesBefore)
	}

	// 4. the answer is still retrievable for a reconnecting client, from memory
	// only — nothing was written to disk.
	refetched, err := service.SideQuery(context.Background(), opened.SessionID, result.SideQueryID)
	if err != nil {
		t.Fatalf("re-fetch side query: %v", err)
	}
	if refetched.Answer != result.Answer {
		t.Fatalf("re-fetched answer differs: got %q want %q", refetched.Answer, result.Answer)
	}
}

// TestSideQueryPromptTellsTheModelThereAreNoTools is the anti-regression test
// for the guidance layer. The backend also refuses to dispatch a tool_use, but
// that is the seatbelt: if someone deletes the instruction and keeps only the
// interception, the cache-preserving tool schema starts inviting exactly the
// tool calls the feature must not produce.
func TestSideQueryPromptTellsTheModelThereAreNoTools(t *testing.T) {
	cfg := newTestConfig(t)
	caller := newSideQueryCaller("简短回答。")
	service := newSideQueryService(t, cfg, caller)

	opened, err := service.OpenSession(context.Background(), SessionLocator{Channel: "web", Key: "side-query-prompt"})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	if _, err := service.SubmitSideQuery(context.Background(), opened.SessionID, "这个变量叫什么？", SideQueryOptions{Wait: true}); err != nil {
		t.Fatalf("submit side query: %v", err)
	}

	requests := caller.sideRequests()
	if len(requests) != 1 {
		t.Fatalf("a side question must make exactly one model call, got %d", len(requests))
	}
	req := requests[0]
	last := req.Messages[len(req.Messages)-1]
	instructions := ""
	for _, block := range last.Content {
		instructions += block.Text
	}

	for _, want := range []string{
		"你没有工具",        // states the absence of tools
		"不要尝试调用工具",     // tells the model not to try
		"需要升级为正式任务",    // names the escalation path
		"三五句话",         // length expectation (guidance, not truncation)
		"不要分节展开",       // output shape
		"侧问：这个变量叫什么？",  // the question itself is still there
	} {
		if !strings.Contains(instructions, want) {
			t.Fatalf("side-query instruction is missing %q:\n%s", want, instructions)
		}
	}

	// Prompt-cache alignment: the side request must carry the SAME tool schema
	// the agent builds for the main request. Dropping it truncates the cacheable
	// prefix to the system block (client.go marks cache_control on the last tool).
	session, err := service.requireSession(opened.SessionID)
	if err != nil {
		t.Fatalf("require session: %v", err)
	}
	reference, err := session.agent.BuildSideQueryRequest(context.Background(), opened.SessionID, "这个变量叫什么？")
	if err != nil {
		t.Fatalf("build reference side request: %v", err)
	}
	if len(reference.Tools) == 0 {
		t.Fatal("the side request must keep the main request's tool schema for cache alignment, got none")
	}
	if len(req.Tools) != len(reference.Tools) {
		t.Fatalf("side query tools = %d, want %d (the main request's schema)", len(req.Tools), len(reference.Tools))
	}
	if req.PromptCacheKey == "" {
		t.Fatal("side query must carry the session prompt cache key so the prefix can be reused")
	}
}

// TestSideQueryEmitsNoToolCalls covers the seatbelt: the model writes a
// tool_use block anyway. It must be answered, never executed, and the answer
// must say so.
func TestSideQueryEmitsNoToolCalls(t *testing.T) {
	cfg := newTestConfig(t)
	caller := newSideQueryCaller("")
	caller.sideToolUse = true
	service := newSideQueryService(t, cfg, caller)

	opened, err := service.OpenSession(context.Background(), SessionLocator{Channel: "web", Key: "side-query-tools"})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	session, err := service.requireSession(opened.SessionID)
	if err != nil {
		t.Fatalf("require session: %v", err)
	}
	messagesBefore := len(session.agent.GetMessages())

	result, err := service.SubmitSideQuery(context.Background(), opened.SessionID, "读一下 README 第一行", SideQueryOptions{Wait: true})
	if err != nil {
		t.Fatalf("submit side query: %v", err)
	}
	if result.Status != SideQueryCompleted {
		t.Fatalf("expected completed side query, got %+v", result)
	}
	if result.SuppressedToolCalls != 1 {
		t.Fatalf("expected exactly one suppressed tool call, got %d", result.SuppressedToolCalls)
	}
	if !strings.Contains(result.Answer, sideQueryToolSuppressedNote) {
		t.Fatalf("answer must note the tool call was not executed, got %q", result.Answer)
	}
	// Not executed means not executed: no tool_result was appended, so the
	// conversation did not grow and no read_file ever ran.
	if got := len(session.agent.GetMessages()); got != messagesBefore {
		t.Fatalf("a suppressed tool call must not append anything to the conversation, before=%d after=%d", messagesBefore, got)
	}
	for _, msg := range session.agent.GetMessages() {
		for _, block := range msg.Content {
			if block.Type == protocol.BlockToolResult {
				t.Fatalf("a side query must never produce a tool_result: %+v", block)
			}
		}
	}
}

// TestSideQueryRateLimitIsPerSession proves the concurrency cap is a refusal,
// not a queue. A queued side question would reintroduce exactly the waiting the
// feature exists to remove.
func TestSideQueryRateLimitIsPerSession(t *testing.T) {
	cfg := newTestConfig(t)
	caller := newSideQueryCaller("回答")
	caller.sideGate = make(chan struct{})
	service := newSideQueryService(t, cfg, caller)

	opened, err := service.OpenSession(context.Background(), SessionLocator{Channel: "web", Key: "side-query-limit"})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}

	for i := 0; i < maxSideQueryConcurrency; i++ {
		if _, err := service.SubmitSideQuery(context.Background(), opened.SessionID, "并发侧问", SideQueryOptions{}); err != nil {
			t.Fatalf("submit side query %d: %v", i, err)
		}
	}
	// Wait for both to be genuinely in flight before testing the refusal.
	for i := 0; i < maxSideQueryConcurrency; i++ {
		select {
		case <-caller.sideStarted:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for side query %d to start", i)
		}
	}
	if _, err := service.SubmitSideQuery(context.Background(), opened.SessionID, "第三条", SideQueryOptions{}); err == nil {
		t.Fatalf("expected the %d-th concurrent side query to be refused", maxSideQueryConcurrency+1)
	} else if !strings.Contains(err.Error(), ErrSideQueryBusy.Error()) {
		t.Fatalf("expected ErrSideQueryBusy, got %v", err)
	}

	close(caller.sideGate)
	waitForNoRunningSideQueries(t, service, opened.SessionID)
}

// TestSideQueryProviderFailureIsReportedAsFailedStatus: a provider error must
// surface as a failed side query with the reason, not as a silent empty card,
// and it must still leave no trace.
func TestSideQueryProviderFailureIsReportedAsFailedStatus(t *testing.T) {
	cfg := newTestConfig(t)
	caller := newSideQueryCaller("")
	caller.sideErr = errors.New("provider unavailable")
	service := newSideQueryService(t, cfg, caller)

	opened, err := service.OpenSession(context.Background(), SessionLocator{Channel: "web", Key: "side-query-provider-err"})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	session, err := service.requireSession(opened.SessionID)
	if err != nil {
		t.Fatalf("require session: %v", err)
	}
	messagesBefore := len(session.agent.GetMessages())

	result, err := service.SubmitSideQuery(context.Background(), opened.SessionID, "会失败吗？", SideQueryOptions{Wait: true})
	if err != nil {
		t.Fatalf("a provider failure must be reported in the result, not as a submit error: %v", err)
	}
	if result.Status != SideQueryFailed {
		t.Fatalf("expected a failed side query, got %+v", result)
	}
	if !strings.Contains(result.Error, "provider unavailable") {
		t.Fatalf("expected the provider reason in the result, got %q", result.Error)
	}
	if got := len(session.agent.GetMessages()); got != messagesBefore {
		t.Fatalf("a failed side query must not append to the conversation, before=%d after=%d", messagesBefore, got)
	}
}

// TestBtwCommandOnIMSurfaceReturnsAnnotatedReply pins the surface degradation:
// a channel session has no ephemeral panel, so /btw must return ONE reply marked
// with the 侧问 prefix, and that reply must not enter history.
func TestBtwCommandOnIMSurfaceReturnsAnnotatedReply(t *testing.T) {
	cfg := newTestConfig(t)
	caller := newSideQueryCaller("当前分支有 14 个未 push 的提交。")
	service := newSideQueryService(t, cfg, caller)

	opened, err := service.OpenSession(context.Background(), SessionLocator{Channel: "feishu", Key: "side-query-im"})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	session, err := service.requireSession(opened.SessionID)
	if err != nil {
		t.Fatalf("require session: %v", err)
	}
	messagesBefore := len(session.agent.GetMessages())

	result, err := service.ExecuteCommand(context.Background(), opened.SessionID, mustParseCommand(t, "/btw 有几个提交还没 push？"))
	if err != nil {
		t.Fatalf("execute /btw: %v", err)
	}
	if !strings.HasPrefix(result.Output, "[侧问] ") {
		t.Fatalf("an IM reply must be prefixed with [侧问], got %q", result.Output)
	}
	if !strings.Contains(result.Output, "14 个未 push") {
		t.Fatalf("expected the answer in the reply, got %q", result.Output)
	}
	if result.SideQueryID == "" {
		t.Fatal("the reply must still carry the side query id")
	}
	if result.DispatchedTurnID != "" {
		t.Fatalf("a side query is not a turn, got DispatchedTurnID=%q", result.DispatchedTurnID)
	}
	if got := len(session.agent.GetMessages()); got != messagesBefore {
		t.Fatalf("the annotated IM reply must not enter history, before=%d after=%d", messagesBefore, got)
	}
}

// TestBtwCommandOnWebSurfaceReturnsIDWithoutWaiting: the Web panel streams, so
// the command returns an id immediately instead of holding the HTTP request for
// the whole model call.
func TestBtwCommandOnWebSurfaceReturnsIDWithoutWaiting(t *testing.T) {
	cfg := newTestConfig(t)
	caller := newSideQueryCaller("会晚一点到。")
	caller.sideGate = make(chan struct{})
	service := newSideQueryService(t, cfg, caller)

	opened, err := service.OpenSession(context.Background(), SessionLocator{Channel: "web", Key: "side-query-web"})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	result, err := service.ExecuteCommand(context.Background(), opened.SessionID, mustParseCommand(t, "/btw 现在在干什么？"))
	if err != nil {
		t.Fatalf("execute /btw: %v", err)
	}
	if result.SideQueryID == "" {
		t.Fatal("the Web /btw must return a side query id for the panel to follow")
	}
	if strings.HasPrefix(result.Output, "[侧问] ") {
		t.Fatalf("a Web session streams into the panel and needs no annotated reply, got %q", result.Output)
	}
	close(caller.sideGate)
	waitForNoRunningSideQueries(t, service, opened.SessionID)
}

// TestBtwCommandRequiresAQuestion keeps the usage error honest instead of
// starting a model call with an empty prompt.
func TestBtwCommandRequiresAQuestion(t *testing.T) {
	cfg := newTestConfig(t)
	service := newSideQueryService(t, cfg, newSideQueryCaller("unused"))
	opened, err := service.OpenSession(context.Background(), SessionLocator{Channel: "web", Key: "side-query-usage"})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	if _, err := service.ExecuteCommand(context.Background(), opened.SessionID, mustParseCommand(t, "/btw")); err == nil {
		t.Fatal("expected a usage error for /btw without a question")
	}
}

func waitForSideQueryStatus(t *testing.T, service *Service, sessionID, id string, want SideQueryStatus) SideQueryResult {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		result, err := service.SideQuery(context.Background(), sessionID, id)
		if err == nil && result.Status == want {
			return result
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for a %s side query on %s (id=%q), last=%+v err=%v", want, sessionID, id, result, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForNoRunningSideQueries(t *testing.T, service *Service, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		service.sideQueries.mu.Lock()
		running := 0
		if bucket := service.sideQueries.sessions[sessionID]; bucket != nil {
			running = bucket.running
		}
		service.sideQueries.mu.Unlock()
		if running == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for side queries of %s to finish (running=%d)", sessionID, running)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
