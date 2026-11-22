package events

import (
	"encoding/json"
	"strings"
	"sync"
	"unicode/utf8"
)

// ReplyTextAssembler chooses the answer a turn delivers.
//
// Two naive options are both wrong:
//   - concatenating every streamed delta ships the whole "let me check…" narration
//     as the delivered message (the repeated-progress noise users complained about);
//   - taking only the last message loses the report when a turn ends with a ledger
//     recording call plus a one-line wrap-up ("已记录").
//
// So the substantive answer wins, the wrap-up is kept below it, and the raw stream
// remains the fallback for backends that never complete a message.
type ReplyTextAssembler struct {
	mu       sync.Mutex
	streamed strings.Builder
	answer   string
	wrapUp   string
	// recording is set when a recording call lands between messages, which is
	// what makes a following short line a closing note rather than the answer.
	recording  bool
	continuing bool
	delivery   *TurnDelivery
}

// Observe consumes the runtime events that affect the delivered text.
func (a *ReplyTextAssembler) Observe(event Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch event.Type {
	case EventAssistantTextDelta:
		a.delivery = nil
		a.streamed.WriteString(replyEventPayload[TextPayload](event).Text)
	case EventAssistantStreamReset:
		a.delivery = nil
		a.streamed.Reset()
	case EventAssistantMessageComplete:
		a.delivery = nil
		a.completed(replyEventPayload[TextPayload](event).Text)
	case EventRunnerPhaseChanged:
		if replyEventPayload[RunnerPhasePayload](event).ContinueAnswer {
			a.continuing = true
		}
	case EventToolCallFinished:
		payload := replyEventPayload[ToolCallPayload](event)
		if strings.TrimSpace(payload.Error) == "" && IsLedgerRecordingTool(payload.Name, payload.Input) {
			a.recording = true
		}
	case EventTurnCompleted:
		payload := replyEventPayload[TurnPayload](event)
		if payload.Delivery != nil && payload.Delivery.ID != "" {
			a.delivery = payload.Delivery
		}
	}
}

func replyEventPayload[T any](event Event) T {
	if payload, ok := event.Payload.(T); ok {
		return payload
	}
	var payload T
	if raw, err := json.Marshal(event.Payload); err == nil {
		_ = json.Unmarshal(raw, &payload)
	}
	return payload
}

// completed records one complete assistant message.
//
// After a recording call, a line less than half the length of the report is a
// closing note: it is appended below the report instead of replacing it. The
// comparison counts characters, not bytes — byte length made Chinese wrap-ups look
// long enough to win the answer slot.
func (a *ReplyTextAssembler) completed(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if a.continuing {
		a.continuing = false
		if a.answer != "" {
			a.answer += "\n\n" + text
			a.recording = false
			return
		}
	}
	if a.recording && a.answer != "" && utf8.RuneCountInString(text)*2 <= utf8.RuneCountInString(a.answer) {
		a.wrapUp = text
		a.recording = false
		return
	}
	a.answer, a.wrapUp, a.recording = text, "", false
}

// Text returns what should be delivered.
func (a *ReplyTextAssembler) Text() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.delivery != nil {
		return a.delivery.ReplyText()
	}
	if a.answer == "" {
		return strings.TrimSpace(a.streamed.String())
	}
	if a.wrapUp == "" {
		return a.answer
	}
	return a.answer + "\n\n" + a.wrapUp
}

// IsLedgerRecordingTool reports whether a tool call only records work already
// reported (checkpoint / ack / propose_fact / todo_patch on work_context).
func IsLedgerRecordingTool(name string, input map[string]interface{}) bool {
	if name != "work_context" {
		return false
	}
	action, _ := input["action"].(string)
	switch action {
	case "checkpoint", "ack", "propose_fact", "todo_patch":
		return true
	}
	return false
}

// ReplyText returns text that remains useful in clients without a card renderer.
func (d TurnDelivery) ReplyText() string {
	if d.Text != "" {
		return d.Text
	}
	if d.Failure != "" {
		return d.Failure
	}
	for _, ref := range d.References {
		switch ref.Kind {
		case "architecture_preview":
			return "Architecture draft saved for review in Work Desktop."
		case "flow_run":
			return "Flow run recorded. Open the conversation to review its status."
		}
	}
	return ""
}
