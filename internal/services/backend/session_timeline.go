package backend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/sessionstore"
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
	return nil
}

func mergeTimelineEvents(base, journal []events.Event) []events.Event {
	return sessionstore.MergeTimeline(base, journal)
}

func (s *Service) readSessionEventJournal(sessionID string) []events.Event {
	if data, ok, err := s.readSessionStoreData(context.Background(), sessionID); err == nil && ok && len(data.EventJournal) > 0 {
		return decodeSessionEventJournal(data.EventJournal)
	}
	return nil
}

func decodeSessionEventJournal(data []byte) []events.Event {
	return decodeSessionEventJournalReader(bytes.NewReader(data))
}

func decodeSessionEventJournalReader(reader io.Reader) []events.Event {
	buffered := bufio.NewReader(reader)
	var out []events.Event
	for {
		line, readErr := buffered.ReadBytes('\n')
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
	var encoded []byte
	for _, event := range batch {
		if !events.RecordableEvent(event) || event.Type == events.EventAssistantThinkingDelta {
			continue
		}
		data, err := json.Marshal(event)
		if err != nil {
			return err
		}
		encoded = append(encoded, data...)
		encoded = append(encoded, '\n')
	}
	if len(encoded) == 0 {
		return nil
	}
	if err := s.sqliteSessionStoreError(); err != nil {
		return err
	}
	store, ok := s.sqliteSessionStore().(interface {
		AppendEventJournal(context.Context, string, []byte) error
	})
	if !ok {
		return fmt.Errorf("session store does not support event journal writes")
	}
	if err := store.AppendEventJournal(context.Background(), session.id, encoded); err == nil {
		return nil
	} else if !strings.Contains(err.Error(), "not found for journal append") {
		return err
	}
	if err := s.persistSession(session, s.now()); err != nil {
		return err
	}
	return store.AppendEventJournal(context.Background(), session.id, encoded)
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
	if err := s.sqliteSessionStoreError(); err != nil {
		return err
	}
	store, ok := s.sqliteSessionStore().(interface {
		RotateEventJournal(context.Context, string) error
	})
	if !ok {
		return fmt.Errorf("session store does not support event journal rotation")
	}
	return store.RotateEventJournal(context.Background(), session.id)
}

func (s *Service) writeSessionTimeline(session *sessionState) error {
	if session == nil || session.timeline == nil {
		return nil
	}
	session.timelineMu.Lock()
	defer session.timelineMu.Unlock()
	data, err := json.MarshalIndent(session.timeline.Entries(0), "", "  ")
	if err != nil {
		return err
	}
	store, ok := s.sqliteSessionStore().(interface {
		SaveTimeline(context.Context, string, json.RawMessage) error
	})
	if !ok {
		return fmt.Errorf("session store does not support timeline updates")
	}
	if err := store.SaveTimeline(context.Background(), session.id, data); err == nil {
		return nil
	} else if !strings.Contains(err.Error(), "not found for update") {
		return err
	}
	return s.persistSession(session, s.now())
}

func (s *Service) writeSessionTurns(session *sessionState) error {
	if session == nil {
		return nil
	}
	session.turnsWriteMu.Lock()
	defer session.turnsWriteMu.Unlock()
	data, err := json.MarshalIndent(session.turnRecords(0), "", "  ")
	if err != nil {
		return err
	}
	store, ok := s.sqliteSessionStore().(interface {
		SaveTurns(context.Context, string, json.RawMessage) error
	})
	if !ok {
		return fmt.Errorf("session store does not support turn updates")
	}
	if err := store.SaveTurns(context.Background(), session.id, data); err == nil {
		return nil
	} else if !strings.Contains(err.Error(), "not found for update") {
		return err
	}
	return s.persistSession(session, s.now())
}

func (s *Service) writeSessionQueue(session *sessionState) error {
	if session == nil {
		return nil
	}
	data, err := json.MarshalIndent(session.queuedTurns(0), "", "  ")
	if err != nil {
		return err
	}
	store, ok := s.sqliteSessionStore().(interface {
		SaveQueue(context.Context, string, json.RawMessage) error
	})
	if !ok {
		return fmt.Errorf("session store does not support queue updates")
	}
	if err := store.SaveQueue(context.Background(), session.id, data); err == nil {
		return nil
	} else if !strings.Contains(err.Error(), "not found for update") {
		return err
	}
	return s.persistSession(session, s.now())
}
