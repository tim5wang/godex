// Package contextinspection projects session events into read-only UI summaries.
package contextinspection

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/domain/events"
)

// HistoryRecallDecision is the latest history-search gate that affected a
// session.
type HistoryRecallDecision struct {
	AllowTool        bool      `json:"allow_tool"`
	Automatic        bool      `json:"automatic"`
	ExplicitRequest  bool      `json:"explicit_request"`
	RecommendedScope string    `json:"recommended_scope,omitempty"`
	Score            int       `json:"score"`
	Reasons          []string  `json:"reasons,omitempty"`
	Timestamp        time.Time `json:"timestamp,omitempty"`
}

// LatestHistoryRecall returns the newest recordable recall decision.
func LatestHistoryRecall(items []events.Event) *HistoryRecallDecision {
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		if item.Type != events.EventHistoryRecallDecision {
			continue
		}
		payload, ok := decodeHistoryRecallPayload(item.Payload)
		if !ok {
			continue
		}
		return &HistoryRecallDecision{
			AllowTool:        payload.AllowTool,
			Automatic:        payload.Automatic,
			ExplicitRequest:  payload.ExplicitRequest,
			RecommendedScope: strings.TrimSpace(payload.RecommendedScope),
			Score:            payload.Score,
			Reasons:          append([]string{}, payload.Reasons...),
			Timestamp:        item.Timestamp,
		}
	}
	return nil
}

// UniqueTranscriptRefs trims, orders and deduplicates session transcript refs.
func UniqueTranscriptRefs(refs []string) []string {
	if len(refs) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(refs))
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		if _, ok := seen[ref]; ok {
			continue
		}
		seen[ref] = struct{}{}
		out = append(out, ref)
	}
	return out
}

// Recent returns the newest refs without mutating the input.
func Recent(refs []string, limit int) []string {
	if len(refs) == 0 {
		return nil
	}
	if limit <= 0 || len(refs) <= limit {
		return append([]string{}, refs...)
	}
	return append([]string{}, refs[len(refs)-limit:]...)
}

// Summarize collapses whitespace and truncates to a rune budget.
func Summarize(value string, limit int) string {
	value = strings.TrimSpace(strings.Join(strings.Fields(value), " "))
	if value == "" || limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return strings.TrimSpace(string(runes[:limit-1])) + "…"
}

func decodeHistoryRecallPayload(value any) (events.HistoryRecallPayload, bool) {
	switch payload := value.(type) {
	case events.HistoryRecallPayload:
		return payload, true
	case *events.HistoryRecallPayload:
		if payload == nil {
			return events.HistoryRecallPayload{}, false
		}
		return *payload, true
	case map[string]any:
		return decodeHistoryRecallPayloadFromMap(payload)
	default:
		data, err := json.Marshal(value)
		if err != nil {
			return events.HistoryRecallPayload{}, false
		}
		var decoded events.HistoryRecallPayload
		if err := json.Unmarshal(data, &decoded); err != nil {
			return events.HistoryRecallPayload{}, false
		}
		return decoded, true
	}
}

func decodeHistoryRecallPayloadFromMap(value map[string]any) (events.HistoryRecallPayload, bool) {
	var payload events.HistoryRecallPayload
	if raw, ok := value["allow_tool"].(bool); ok {
		payload.AllowTool = raw
	}
	if raw, ok := value["automatic"].(bool); ok {
		payload.Automatic = raw
	}
	if raw, ok := value["explicit_request"].(bool); ok {
		payload.ExplicitRequest = raw
	}
	if raw, ok := value["recommended_scope"].(string); ok {
		payload.RecommendedScope = raw
	}
	switch raw := value["score"].(type) {
	case float64:
		payload.Score = int(raw)
	case int:
		payload.Score = raw
	}
	if items, ok := value["reasons"].([]any); ok {
		payload.Reasons = make([]string, 0, len(items))
		for _, item := range items {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				payload.Reasons = append(payload.Reasons, text)
			}
		}
	}
	return payload, true
}
