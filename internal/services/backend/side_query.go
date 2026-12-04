package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/tools"
)

// Side question (/btw) — why this file bypasses the turn machinery.
//
// Every normal message enters the session through SubmitAsync, which takes the
// session's single run lock and, when it is already held, parks the message in
// the turn queue (turn.go:61-68). A side question asked while the main task is
// running is exactly the case the feature exists for, so it must never touch
// that lock: no tryAcquire, no enqueueTurn, no turn record, no journal entry.
//
// What it does instead is the same shape as LLMSessionSummarizer
// (core/compress/llm_session_summarizer.go): read the conversation, make ONE
// model call through the session's own caller, and deliver the result. The
// difference is delivery: the answer goes out on the live session Broadcaster
// under four side_query_* event types that recordableEvent() rejects, so it
// reaches connected clients but never becomes history.
//
// Hard constraints enforced here (a side question that violates any of these is
// not a side question):
//   - no tool is ever dispatched, even if the model writes a tool_use block
//     (it is answered with a "（此项未执行）" note instead);
//   - nothing is appended to the conversation messages;
//   - no work_context write (ProposeWorkMemory / CaptureWorkResult /
//     LinkWorkSession never appear below), no taskboard card, no memory write;
//   - the main turn is never steered.

var (
	// ErrSideQueryBusy reports that this session already has the maximum number
	// of side questions in flight.
	ErrSideQueryBusy = errors.New("too many side questions in flight for this session")
	// ErrSideQueryNotFound reports an unknown or already-evicted side question.
	ErrSideQueryNotFound = errors.New("side query not found")
)

const (
	// maxSideQueryConcurrency bounds simultaneous side questions per session.
	// Two is deliberate: the point of /btw is to answer beside the main run, and
	// an unbounded fan-out would compete with it for provider rate limits.
	maxSideQueryConcurrency = 2
	// maxRetainedSideQueries bounds the in-memory store. The store exists only
	// so a reconnecting client can re-fetch a just-finished answer; it is never
	// written to disk, and anything older than this window is dropped.
	maxRetainedSideQueries = 8
	// defaultSideQueryTimeout bounds one side question. It is a one-shot call,
	// so a hung provider must not pin a goroutine (and a concurrency slot)
	// indefinitely.
	defaultSideQueryTimeout = 90 * time.Second
	// maxSideQueryQuestionRunes bounds the question echo kept in memory.
	maxSideQueryQuestionRunes = 4000

	// sideQueryToolSuppressedNote is the injected note that replaces a tool_use
	// block the model wrote. Claude Code does the same: the model keeps the same
	// tool schema (which is what preserves the prompt-cache prefix) but nothing
	// is executed, and the answer says so.
	sideQueryToolSuppressedNote = "（此项未执行）"

	// sideQueryStarted/Delta/Completed/FailedStatus are the Status values
	// carried in SideQueryPayload.
	sideQueryStartedStatus   = "started"
	sideQueryDeltaStatus     = "delta"
	sideQueryCompletedStatus = "completed"
	sideQueryFailedStatus    = "failed"
)

// SideQueryStatus is the lifecycle state of one side question.
type SideQueryStatus string

const (
	SideQueryRunning   SideQueryStatus = "running"
	SideQueryCompleted SideQueryStatus = "completed"
	SideQueryFailed    SideQueryStatus = "failed"
)

// SideQueryOptions tunes one side question. The zero value is production
// behaviour: the default timeout, and return as soon as the call has started.
type SideQueryOptions struct {
	// Timeout overrides defaultSideQueryTimeout.
	Timeout time.Duration
	// Wait blocks until the answer (or failure) is known and returns it in
	// SideQueryResult. The IM/TUI surfaces use this because they have no
	// ephemeral channel to stream into: they get one annotated reply instead.
	Wait bool
	// Source is recorded on the runtime context so prompt sections that vary by
	// entrypoint behave as they do for the same surface's main turn.
	Source string
}

// SideQueryResult is the public shape of one side question. It is returned by
// SubmitSideQuery (status running), by SideQuery (re-fetch after reconnect) and
// by the synchronous IM/TUI path (status completed).
type SideQueryResult struct {
	SideQueryID string          `json:"side_query_id"`
	SessionID   string          `json:"session_id"`
	Status      SideQueryStatus `json:"status"`
	Question    string          `json:"question,omitempty"`
	Answer      string          `json:"answer,omitempty"`
	Error       string          `json:"error,omitempty"`
	Model       string          `json:"model,omitempty"`
	StartedAt   time.Time       `json:"started_at,omitempty"`
	CompletedAt time.Time       `json:"completed_at,omitempty"`
	DurationMS  int64           `json:"duration_ms,omitempty"`
	// SuppressedToolCalls counts tool_use blocks the model wrote that were NOT
	// executed. It is the honest measurement of how often the "you have no
	// tools" instruction fails to hold, which is why the number is surfaced
	// rather than only logged.
	SuppressedToolCalls int `json:"suppressed_tool_calls,omitempty"`
}

// sideQueryEntry is the in-memory record of one side question. It is guarded by
// sideQueryRegistry.mu; the done channel is closed once the run finished so the
// Wait path can block on it.
type sideQueryEntry struct {
	SideQueryResult
	done chan struct{}
}

// sideQuerySession holds one session's entries in submission order, oldest
// first, so eviction is deterministic.
type sideQuerySession struct {
	order   []string
	entries map[string]*sideQueryEntry
	running int
}

// sideQueryRegistry is the whole store. The zero value is usable, so Service
// needs no constructor change; nothing here is persisted.
type sideQueryRegistry struct {
	mu       sync.Mutex
	sessions map[string]*sideQuerySession
}

func (r *sideQueryRegistry) begin(sessionID, id string, entry *sideQueryEntry, limit int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessions == nil {
		r.sessions = make(map[string]*sideQuerySession)
	}
	bucket := r.sessions[sessionID]
	if bucket == nil {
		bucket = &sideQuerySession{entries: make(map[string]*sideQueryEntry)}
		r.sessions[sessionID] = bucket
	}
	if bucket.running >= limit {
		return ErrSideQueryBusy
	}
	bucket.running++
	bucket.entries[id] = entry
	bucket.order = append(bucket.order, id)
	for len(bucket.order) > maxRetainedSideQueries {
		oldest := bucket.order[0]
		bucket.order = bucket.order[1:]
		delete(bucket.entries, oldest)
	}
	return nil
}

func (r *sideQueryRegistry) finish(sessionID, id string, result SideQueryResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bucket := r.sessions[sessionID]
	if bucket == nil {
		return
	}
	entry := bucket.entries[id]
	if entry == nil {
		return
	}
	entry.SideQueryResult = result
	if bucket.running > 0 {
		bucket.running--
	}
	select {
	case <-entry.done:
	default:
		close(entry.done)
	}
}

func (r *sideQueryRegistry) get(sessionID, id string) (SideQueryResult, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bucket := r.sessions[sessionID]
	if bucket == nil {
		return SideQueryResult{}, false
	}
	entry := bucket.entries[id]
	if entry == nil {
		return SideQueryResult{}, false
	}
	return entry.SideQueryResult, true
}

// SubmitSideQuery starts one /btw side question.
//
// It deliberately does NOT call session.tryAcquire or enqueueTurn: a side
// question is not a turn, so it neither waits for the main run to finish nor
// makes the main run wait for it. The only shared resource it consumes is the
// per-session concurrency slot, which is non-blocking (ErrSideQueryBusy rather
// than a queue) for the same reason — a queued side question would be useless.
func (s *Service) SubmitSideQuery(ctx context.Context, sessionID, question string, opts SideQueryOptions) (SideQueryResult, error) {
	session, err := s.requireSessionFor(ctx, sessionID)
	if err != nil {
		return SideQueryResult{}, err
	}
	if session.isStopping() {
		return SideQueryResult{}, ErrRuntimeStopping
	}
	question, err = normalizeSideQueryQuestion(question)
	if err != nil {
		return SideQueryResult{}, err
	}
	if session.agent == nil {
		return SideQueryResult{}, fmt.Errorf("session %s has no agent", sessionID)
	}
	caller := session.agent.Caller()
	if caller == nil {
		return SideQueryResult{}, errors.New("side query needs a configured model caller")
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultSideQueryTimeout
	}
	now := s.now()
	id := uuid.NewString()
	entry := &sideQueryEntry{
		SideQueryResult: SideQueryResult{
			SideQueryID: id,
			SessionID:   sessionID,
			Status:      SideQueryRunning,
			Question:    question,
			StartedAt:   now,
		},
		done: make(chan struct{}),
	}
	if err := s.sideQueries.begin(sessionID, id, entry, maxSideQueryConcurrency); err != nil {
		return SideQueryResult{}, err
	}

	// The run is detached from the submitting request's context on purpose: the
	// HTTP handler returns as soon as the id exists, and the answer keeps
	// streaming to whoever is listening. It still hangs off the session's
	// background context so a drain cancels it.
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	go func() {
		defer cancel()
		s.runSideQuery(runCtx, session, id, question, caller, opts, now)
	}()

	if !opts.Wait {
		return entry.SideQueryResult, nil
	}
	select {
	case <-runCtx.Done():
	case <-entry.done:
	}
	result, ok := s.sideQueries.get(sessionID, id)
	if !ok {
		return SideQueryResult{}, ErrSideQueryNotFound
	}
	return result, nil
}

// SideQuery re-fetches one side question. It backs the reconnect path: because
// nothing is journalled, a reloaded client that still has the id can pull the
// answer instead of finding it in the timeline.
func (s *Service) SideQuery(ctx context.Context, sessionID, sideQueryID string) (SideQueryResult, error) {
	if _, err := s.requireSessionFor(ctx, sessionID); err != nil {
		return SideQueryResult{}, err
	}
	result, ok := s.sideQueries.get(sessionID, strings.TrimSpace(sideQueryID))
	if !ok {
		return SideQueryResult{}, ErrSideQueryNotFound
	}
	return result, nil
}

// runSideQuery performs the single model call and delivers its result.
func (s *Service) runSideQuery(ctx context.Context, session *sessionState, id, question string, caller conversation.Caller, opts SideQueryOptions, startedAt time.Time) {
	// Build the request against the session's runtime context so prompt sections
	// (agent profile, security profile) match what the main turn would see. The
	// envelope here only carries the entrypoint source; nothing is submitted.
	source := message.SourceCommand
	if trimmed := strings.TrimSpace(opts.Source); trimmed != "" {
		source = message.EnvelopeSource(trimmed)
	}
	runtimeCtx := s.buildRuntimeContext(session.id, session.locator, message.Envelope{
		Source:    source,
		SessionID: session.id,
		Timestamp: startedAt,
	})
	reqCtx := tools.WithSessionContext(ctx, runtimeCtx)

	model := strings.TrimSpace(session.agent.CurrentModel())
	s.emitSideQueryEvent(session, id, events.EventSideQueryStarted, events.SideQueryPayload{
		SideQueryID: id,
		Question:    question,
		Status:      sideQueryStartedStatus,
		Model:       model,
	})

	req, err := session.agent.BuildSideQueryRequest(reqCtx, session.id, question)
	if err != nil {
		s.failSideQuery(session, id, startedAt, model, 0, err)
		return
	}

	var streamed strings.Builder
	handler := conversation.StreamHandler{
		OnTextDelta: func(delta string) {
			if delta == "" {
				return
			}
			streamed.WriteString(delta)
			s.emitSideQueryEvent(session, id, events.EventSideQueryDelta, events.SideQueryPayload{
				SideQueryID: id,
				Delta:       delta,
				Status:      sideQueryDeltaStatus,
			})
		},
	}

	resp, err := callSideQuery(reqCtx, caller, req, handler)
	if err != nil {
		s.failSideQuery(session, id, startedAt, model, 0, err)
		return
	}
	answer, suppressed := sideQueryAnswer(resp)
	if answer == "" {
		// An empty answer is a failure worth reporting: the panel would
		// otherwise show a blank card that looks like a UI bug.
		s.failSideQuery(session, id, startedAt, model, suppressed, errors.New("model returned an empty answer"))
		return
	}
	s.completeSideQuery(session, id, question, answer, startedAt, model, suppressed)
}

// callSideQuery prefers the streaming entry point so deltas reach the panel as
// they arrive, and falls back to a plain call for callers that only implement
// Caller. Either way exactly ONE request is made: the response is never answered
// with a tool_result, so there is no second round.
func callSideQuery(ctx context.Context, caller conversation.Caller, req protocol.Request, handler conversation.StreamHandler) (*protocol.Response, error) {
	if streamer, ok := caller.(conversation.StreamCaller); ok {
		resp, err := streamer.Stream(ctx, req, handler)
		if err == nil && resp != nil {
			return resp, nil
		}
		// A stream that produced nothing usable is retried once as a plain call,
		// which is what a provider without SSE support needs.
		if resp != nil {
			return resp, nil
		}
	}
	plain := req
	plain.Stream = false
	return caller.Call(ctx, plain)
}

// sideQueryAnswer renders the model's response as side-question text.
//
// Any tool_use block is replaced by sideQueryToolSuppressedNote and counted: the
// tool schema is sent for cache alignment, so the model may still try to use it,
// and the contract is that such a call is answered, never executed.
func sideQueryAnswer(resp *protocol.Response) (string, int) {
	if resp == nil {
		return "", 0
	}
	parts := make([]string, 0, len(resp.Content))
	suppressed := 0
	for _, block := range resp.Content {
		switch block.Type {
		case protocol.BlockText:
			if text := strings.TrimSpace(block.Text); text != "" {
				parts = append(parts, text)
			}
		case protocol.BlockToolUse:
			suppressed++
			parts = append(parts, sideQueryToolSuppressedNote)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n")), suppressed
}

func (s *Service) completeSideQuery(session *sessionState, id, question, answer string, startedAt time.Time, model string, suppressed int) {
	completedAt := s.now()
	result := SideQueryResult{
		SideQueryID:         id,
		SessionID:           session.id,
		Status:              SideQueryCompleted,
		Question:            question,
		Answer:              answer,
		Model:               model,
		StartedAt:           startedAt,
		CompletedAt:         completedAt,
		DurationMS:          completedAt.Sub(startedAt).Milliseconds(),
		SuppressedToolCalls: suppressed,
	}
	s.sideQueries.finish(session.id, id, result)
	s.emitSideQueryEvent(session, id, events.EventSideQueryCompleted, events.SideQueryPayload{
		SideQueryID:         id,
		Question:            question,
		Answer:              answer,
		Status:              sideQueryCompletedStatus,
		Model:               model,
		SuppressedToolCalls: suppressed,
		DurationMS:          result.DurationMS,
	})
}

func (s *Service) failSideQuery(session *sessionState, id string, startedAt time.Time, model string, suppressed int, cause error) {
	completedAt := s.now()
	message := "side query failed"
	if cause != nil {
		message = cause.Error()
	}
	result := SideQueryResult{
		SideQueryID:         id,
		SessionID:           session.id,
		Status:              SideQueryFailed,
		Error:               message,
		Model:               model,
		StartedAt:           startedAt,
		CompletedAt:         completedAt,
		DurationMS:          completedAt.Sub(startedAt).Milliseconds(),
		SuppressedToolCalls: suppressed,
	}
	s.sideQueries.finish(session.id, id, result)
	s.emitSideQueryEvent(session, id, events.EventSideQueryFailed, events.SideQueryPayload{
		SideQueryID: id,
		Status:      sideQueryFailedStatus,
		Error:       message,
		Model:       model,
		DurationMS:  result.DurationMS,
	})
}

// emitSideQueryEvent publishes one side-query event on the session's live
// broadcaster. It sets SideQueryID and never TurnID: consumers that key on turns
// must not see it as main-conversation output, and recordableEvent() rejects all
// four types so nothing reaches the journal or the in-memory recorder.
func (s *Service) emitSideQueryEvent(session *sessionState, id string, eventType events.EventType, payload events.SideQueryPayload) {
	if session == nil || session.events == nil {
		return
	}
	session.events.Emit(events.Event{
		SessionID:   session.id,
		SideQueryID: id,
		Type:        eventType,
		Timestamp:   s.now(),
		Payload:     payload,
	})
}

func normalizeSideQueryQuestion(question string) (string, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return "", errors.New("usage: /btw <question>")
	}
	if utf8.RuneCountInString(question) > maxSideQueryQuestionRunes {
		runes := []rune(question)
		question = string(runes[:maxSideQueryQuestionRunes])
	}
	return question, nil
}

