package backend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/platform/fsutil"
)

func (s *Service) readSessionTimeline(sessionID string) []events.Event {
	return mergeTimelineEvents(s.readBaseSessionTimeline(sessionID), s.readSessionEventJournal(sessionID))
}

func (s *Service) readBaseSessionTimeline(sessionID string) []events.Event {
	if data, ok, err := s.readSessionStoreData(context.Background(), sessionID); err == nil && ok && len(data.Timeline) > 0 {
		var decoded []events.Event
		if json.Unmarshal(data.Timeline, &decoded) == nil {
			return decoded
		}
	}
	if checkpoint, ok, err := s.readSessionCheckpoint(sessionID); ok && err == nil && checkpoint != nil {
		if s.legacyFileNewerThanCheckpoint(sessionID, timelineFileName) {
			return s.readRootSessionTimeline(sessionID)
		}
		return checkpoint.Timeline
	}
	return s.readRootSessionTimeline(sessionID)
}

func mergeTimelineEvents(base, journal []events.Event) []events.Event {
	if len(journal) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base))
	for _, event := range base {
		seen[timelineEventKey(event)] = struct{}{}
	}
	merged := append([]events.Event{}, base...)
	for _, event := range journal {
		if !events.RecordableEvent(event) {
			continue
		}
		key := timelineEventKey(event)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		merged = append(merged, event)
	}
	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].Timestamp.Before(merged[j].Timestamp)
	})
	return merged
}

func timelineEventKey(event events.Event) string {
	payload := ""
	if data, err := json.Marshal(event.Payload); err == nil {
		payload = string(data)
	}
	return event.SessionID + "|" + event.TurnID + "|" + string(event.Type) + "|" +
		event.Timestamp.UTC().Format(time.RFC3339Nano) + "|" + payload
}

func (s *Service) readRootSessionTimeline(sessionID string) []events.Event {
	data, exists, err := readOptionalFile(filepath.Join(s.sessionDir(sessionID), timelineFileName))
	if err != nil || !exists {
		return nil
	}
	var decoded []events.Event
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil
	}
	return decoded
}

func (s *Service) readSessionEventJournal(sessionID string) []events.Event {
	if data, ok, err := s.readSessionStoreData(context.Background(), sessionID); err == nil && ok && len(data.EventJournal) > 0 {
		return decodeSessionEventJournal(data.EventJournal)
	}
	file, err := os.Open(filepath.Join(s.sessionDir(sessionID), eventJournalFileName))
	if err != nil {
		return nil
	}
	defer file.Close()
	return decodeSessionEventJournalReader(bufio.NewReader(file))
}

func decodeSessionEventJournal(data []byte) []events.Event {
	return decodeSessionEventJournalReader(bufio.NewReader(bytes.NewReader(data)))
}

func decodeSessionEventJournalReader(reader *bufio.Reader) []events.Event {
	var out []events.Event
	for {
		line, readErr := reader.ReadBytes('\n')
		line = bytes.TrimSpace(line)
		if len(line) > 0 {
			var event events.Event
			if err := json.Unmarshal(line, &event); err == nil && events.RecordableEvent(event) {
				out = append(out, event)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return out
		}
	}
	return out
}

func (s *Service) appendSessionEventJournal(session *sessionState, event events.Event) error {
	return s.appendSessionEventJournalBatch(session, []events.Event{event})
}

func (s *Service) appendSessionEventJournalBatch(session *sessionState, batch []events.Event) error {
	if session == nil || len(batch) == 0 {
		return nil
	}
	session.timelineMu.Lock()
	defer session.timelineMu.Unlock()
	dir := s.sessionDir(session.id)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(dir, eventJournalFileName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return err
	}
	for _, event := range batch {
		if !events.RecordableEvent(event) || event.Type == events.EventAssistantThinkingDelta {
			continue
		}
		data, err := json.Marshal(event)
		if err != nil {
			_ = file.Close()
			return err
		}
		data = append(data, '\n')
		if _, err := file.Write(data); err != nil {
			_ = file.Close()
			return err
		}
	}
	if err := file.Close(); err != nil {
		return err
	}
	return s.syncSessionStoreFromJSON(context.Background(), session)
}

func (s *Service) rotateSessionEventJournal(session *sessionState) error {
	if session == nil {
		return nil
	}
	if session.journal != nil {
		session.journal.FlushSync()
	}
	session.timelineMu.Lock()
	defer session.timelineMu.Unlock()
	if err := os.Truncate(filepath.Join(s.sessionDir(session.id), eventJournalFileName), 0); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return s.syncSessionStoreFromJSON(context.Background(), session)
}

func (s *Service) writeSessionTimeline(session *sessionState) error {
	if session == nil || session.timeline == nil {
		return nil
	}
	session.timelineMu.Lock()
	defer session.timelineMu.Unlock()
	if err := fsutil.WriteJSONAtomic(filepath.Join(s.sessionDir(session.id), timelineFileName), session.timeline.Entries(0), 0644); err != nil {
		return err
	}
	return s.syncSessionStoreFromJSON(context.Background(), session)
}

func (s *Service) writeSessionTurns(session *sessionState) error {
	if session == nil {
		return nil
	}
	session.turnsWriteMu.Lock()
	defer session.turnsWriteMu.Unlock()
	if err := fsutil.WriteJSONAtomic(filepath.Join(s.sessionDir(session.id), turnsFileName), session.turnRecords(0), 0644); err != nil {
		return err
	}
	return s.syncSessionStoreFromJSON(context.Background(), session)
}

func (s *Service) writeSessionQueue(session *sessionState) error {
	if session == nil {
		return nil
	}
	if err := fsutil.WriteJSONAtomic(filepath.Join(s.sessionDir(session.id), turnQueueFileName), session.queuedTurns(0), 0644); err != nil {
		return err
	}
	return s.syncSessionStoreFromJSON(context.Background(), session)
}
