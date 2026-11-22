package httpapi

import (
	"encoding/json"
	"errors"

	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/services/backend"
)

func projectSessionTurn(turn backend.TurnRecord) backend.TurnRecord {
	if turn.Status == "error" {
		if turn.Delivery != nil && turn.Delivery.Failure != "" {
			turn.Error = turn.Delivery.Failure
		} else if turn.Error != "" {
			turn.Error = conversation.TurnFailureMessage(errors.New(turn.Error))
		}
	}
	return turn
}

func projectSessionEvents(items []events.Event) {
	for i, event := range items {
		items[i] = projectSessionEvent(event)
	}
}

// Metrics retain timing and usage. Detailed provider errors are available in
// the separately authorized capture and operator logs.
func projectSessionEvent(event events.Event) events.Event {
	if event.Type != events.EventModelRequestCompleted {
		return event
	}
	payload, ok := event.Payload.(events.ModelRequestPayload)
	if !ok {
		raw, err := json.Marshal(event.Payload)
		if err != nil || json.Unmarshal(raw, &payload) != nil {
			event.Payload = nil
			return event
		}
	}
	if payload.Error != "" {
		payload.Error = conversation.TurnFailureMessage(errors.New(payload.Error))
	}
	event.Payload = payload
	return event
}
