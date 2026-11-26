// Package timelineprojection provides stable filters and compaction projections
// over persisted session timelines.
package timelineprojection

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/domain/events"
)

// PageRequest selects a durable, paged timeline slice.
type PageRequest struct {
	Limit  int
	Cursor string
	Types  []string
	Query  string
	JobID  string
	TurnID string
}

// Page is a newest-first timeline page with an offset cursor.
type Page struct {
	Items      []events.Event `json:"items"`
	NextCursor string         `json:"next_cursor,omitempty"`
	HasMore    bool           `json:"has_more"`
	Total      int            `json:"total"`
}

// PageTimeline validates and applies the public timeline page contract.
func PageTimeline(items []events.Event, request PageRequest) (Page, error) {
	limit := request.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := 0
	if strings.TrimSpace(request.Cursor) != "" {
		parsed, err := strconv.Atoi(strings.TrimSpace(request.Cursor))
		if err != nil || parsed < 0 {
			return Page{}, fmt.Errorf("invalid timeline cursor")
		}
		offset = parsed
	}
	filtered := Filter(items, request)
	reverse(filtered)
	total := len(filtered)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	page := Page{
		Items:   append([]events.Event(nil), filtered[offset:end]...),
		Total:   total,
		HasMore: end < total,
	}
	if page.HasMore {
		page.NextCursor = strconv.Itoa(end)
	}
	return page, nil
}

// Filter applies type, turn, job and full-text predicates.
func Filter(items []events.Event, request PageRequest) []events.Event {
	typeSet := make(map[string]struct{})
	for _, typ := range request.Types {
		typ = strings.TrimSpace(typ)
		if typ != "" {
			typeSet[typ] = struct{}{}
		}
	}
	query := strings.ToLower(strings.TrimSpace(request.Query))
	jobID := strings.TrimSpace(request.JobID)
	turnID := strings.TrimSpace(request.TurnID)
	out := make([]events.Event, 0, len(items))
	for _, item := range items {
		if len(typeSet) > 0 {
			if _, ok := typeSet[string(item.Type)]; !ok {
				continue
			}
		}
		if turnID != "" && item.TurnID != turnID {
			continue
		}
		if jobID != "" && payloadString(item.Payload, "job_id") != jobID {
			continue
		}
		if query != "" && !strings.Contains(searchText(item), query) {
			continue
		}
		out = append(out, item)
	}
	return out
}

// Compaction describes one context compaction in a session.
type Compaction struct {
	Timestamp     time.Time `json:"timestamp"`
	BeforeTokens  int       `json:"before_tokens,omitempty"`
	AfterTokens   int       `json:"after_tokens,omitempty"`
	Reasons       []string  `json:"reasons,omitempty"`
	Source        string    `json:"source,omitempty"`
	Mode          string    `json:"mode,omitempty"`
	LatencyMS     int64     `json:"compaction_latency_ms,omitempty"`
	TranscriptRef string    `json:"transcript_ref,omitempty"`
}

var compactionTimestampPattern = regexp.MustCompile(`(?i)compressed\s+at\s*[:：]?\s*([0-9]{4}-[0-9]{2}-[0-9]{2}[ T][0-9]{2}:[0-9]{2})`)

// Compactions merges durable compaction events with persisted summary messages,
// so early compactions survive the recorder's rolling window.
func Compactions(timeline []events.Event, messages []protocol.Message) []Compaction {
	records := make([]Compaction, 0)
	for _, event := range timeline {
		if event.Type != events.EventSnapshotReady {
			continue
		}
		payload, ok := event.Payload.(map[string]any)
		if !ok {
			continue
		}
		if compacted, _ := payload["compacted"].(bool); !compacted {
			continue
		}
		records = append(records, Compaction{
			Timestamp:     event.Timestamp,
			BeforeTokens:  intValue(payload["token_estimate_before"]),
			AfterTokens:   intValue(payload["token_estimate_after"]),
			Reasons:       stringSliceValue(payload["compression_reasons"]),
			Source:        "snapshot_ready",
			Mode:          stringValue(payload["compaction_mode"]),
			LatencyMS:     int64Value(payload["compaction_latency_ms"]),
			TranscriptRef: stringValue(payload["transcript_ref"]),
		})
	}
	for _, message := range messages {
		if message.Metadata == nil || message.Metadata.Kind != protocol.KindSummary {
			continue
		}
		records = append(records, Compaction{
			Timestamp:     parseCompactionTimestamp(protocol.MessageText(message)),
			Reasons:       []string{"summary"},
			Source:        "summary",
			TranscriptRef: strings.TrimSpace(message.Metadata.Transcript),
		})
	}
	sort.SliceStable(records, func(i, j int) bool {
		return records[i].Timestamp.After(records[j].Timestamp)
	})
	return dedupeCompactions(records)
}

func dedupeCompactions(records []Compaction) []Compaction {
	seen := make(map[string]int, len(records))
	out := make([]Compaction, 0, len(records))
	for _, record := range records {
		key := record.Source + "|" + record.Timestamp.Truncate(time.Minute).Format(time.RFC3339)
		if ref := strings.TrimSpace(record.TranscriptRef); ref != "" {
			key = "transcript|" + ref
		}
		index, ok := seen[key]
		if !ok {
			seen[key] = len(out)
			out = append(out, record)
			continue
		}
		existing := &out[index]
		if existing.BeforeTokens == 0 {
			existing.BeforeTokens = record.BeforeTokens
		}
		if existing.AfterTokens == 0 {
			existing.AfterTokens = record.AfterTokens
		}
		if len(existing.Reasons) == 1 && existing.Reasons[0] == "summary" {
			existing.Reasons = append([]string{}, record.Reasons...)
		}
		if existing.Source == "summary" && record.Source != "" && record.Source != "summary" {
			existing.Source = record.Source
		}
		if existing.Mode == "" {
			existing.Mode = record.Mode
		}
		if existing.LatencyMS == 0 {
			existing.LatencyMS = record.LatencyMS
		}
	}
	return out
}

func parseCompactionTimestamp(text string) time.Time {
	if match := compactionTimestampPattern.FindStringSubmatch(text); len(match) > 1 {
		for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04"} {
			if timestamp, err := time.ParseInLocation(layout, match[1], time.Local); err == nil {
				return timestamp
			}
		}
	}
	return time.Time{}
}

func reverse(items []events.Event) {
	for left, right := 0, len(items)-1; left < right; left, right = left+1, right-1 {
		items[left], items[right] = items[right], items[left]
	}
}

func searchText(item events.Event) string {
	parts := []string{
		string(item.Type),
		item.SessionID,
		item.TurnID,
		item.Timestamp.Format(time.RFC3339Nano),
	}
	if data, err := json.Marshal(item.Payload); err == nil {
		parts = append(parts, string(data))
	}
	return strings.ToLower(strings.Join(parts, " "))
}

func payloadString(payload any, key string) string {
	if payload == nil || key == "" {
		return ""
	}
	if values, ok := payload.(map[string]any); ok {
		if value, ok := values[key]; ok {
			return strings.TrimSpace(fmt.Sprint(value))
		}
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	var values map[string]any
	if err := json.Unmarshal(data, &values); err != nil {
		return ""
	}
	if value, ok := values[key]; ok {
		return strings.TrimSpace(fmt.Sprint(value))
	}
	return ""
}

func stringValue(value any) string {
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func int64Value(value any) int64 {
	switch number := value.(type) {
	case int:
		return int64(number)
	case int64:
		return number
	case float64:
		return int64(number)
	case json.Number:
		value, _ := number.Int64()
		return value
	default:
		return 0
	}
}

func intValue(value any) int {
	switch number := value.(type) {
	case int:
		return number
	case int64:
		return int(number)
	case float64:
		return int(number)
	case json.Number:
		value, _ := number.Int64()
		return int(value)
	default:
		return 0
	}
}

func stringSliceValue(value any) []string {
	raw, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if text := strings.TrimSpace(fmt.Sprint(item)); text != "" {
			out = append(out, text)
		}
	}
	return out
}
