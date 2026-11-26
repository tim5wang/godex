package sessionstore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"

	"github.com/tim5wang/godex/internal/domain/events"
)

// EventKey is the persisted identity used to deduplicate replay and journal
// entries. The payload is included because two different events may share a
// coarse timestamp and turn id.
func EventKey(event events.Event) string {
	payload := ""
	if data, err := json.Marshal(event.Payload); err == nil {
		payload = string(data)
	}
	return event.SessionID + "|" + event.TurnID + "|" + string(event.Type) + "|" +
		event.Timestamp.UTC().Format(time.RFC3339Nano) + "|" + payload
}

// ReplayKey preserves the public reconnect-cursor identity. Unlike EventKey it
// excludes session and payload fields because cursors are already bound to the
// owning node and session in EventCursor.
func ReplayKey(event events.Event) string {
	return string(event.Type) + "|" + event.TurnID + "|" + event.Timestamp.Format(time.RFC3339Nano)
}

// StateDigest is the durable checkpoint integrity digest.
func StateDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// MergeTimeline returns base plus journal entries not already present, ordered
// by timestamp. Persisted journal lines can be replayed after checkpointing;
// identity-based deduplication keeps replay idempotent.
func MergeTimeline(base, journal []events.Event) []events.Event {
	if len(journal) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base))
	for _, event := range base {
		seen[EventKey(event)] = struct{}{}
	}
	merged := append([]events.Event{}, base...)
	for _, event := range journal {
		if !events.RecordableEvent(event) {
			continue
		}
		key := EventKey(event)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		merged = append(merged, event)
	}
	sortEvents(merged)
	return merged
}

func sortEvents(items []events.Event) {
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].Timestamp.Before(items[j].Timestamp)
	})
}
