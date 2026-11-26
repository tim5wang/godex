package backend

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/sessionstore"
)

// ReplayCursor identifies a retained event in one session's timeline. It uses
// the persisted event identity so it can be matched again after reloading.
type ReplayCursor string

// EventCursor returns a cursor for an event that can anchor a replay. Streaming
// fragments have no cursor because the recorder may merge or discard them.
func EventCursor(ref SessionRef, event events.Event) ReplayCursor {
	if !events.RecordableEvent(event) || event.Type == events.EventAssistantTextDelta || event.Type == events.EventAssistantThinkingDelta {
		return ""
	}
	digest := sha256.Sum256([]byte(ref.OwnerNodeID + "\x00" + ref.SessionID + "\x00" + sessionstore.ReplayKey(event)))
	return ReplayCursor(hex.EncodeToString(digest[:]))
}

func replayStart(ref SessionRef, entries []events.Event, after ReplayCursor) (int, error) {
	if after == "" {
		return 0, nil
	}
	if len(after) != hex.EncodedLen(sha256.Size) {
		return 0, ErrInvalidReplayCursor
	}
	decoded, err := hex.DecodeString(string(after))
	if err != nil {
		return 0, ErrInvalidReplayCursor
	}
	after = ReplayCursor(hex.EncodeToString(decoded))
	start := 0
	for i, entry := range entries {
		if EventCursor(ref, entry) == after {
			if start != 0 {
				return 0, ErrReplayCursorExpired
			}
			start = i + 1
		}
	}
	if start == 0 {
		return 0, ErrReplayCursorExpired
	}
	return start, nil
}
