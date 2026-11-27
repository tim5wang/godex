package backend

import (
	"context"
	"encoding/json"

	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/sessiongraph"
)

type sessionOpenSnapshot struct {
	sessionCheckpointSnapshot
	Graph          *sessiongraph.SessionGraph
	QueueRecovered bool
}

// readSessionForOpen keeps the checkpoint and store snapshot local to one
// load. It must not be a long-lived cache: new opens need fresh durable state.
func (s *Service) readSessionForOpen(id string) (*sessionOpenSnapshot, error) {
	data, stored, err := s.readSessionStoreData(context.Background(), id)
	if err != nil {
		return nil, err
	}
	var cp *sessionCheckpointSnapshot
	var cpErr error
	if stored {
		if data.Checkpoint != nil && len(data.Checkpoint.Manifest) > 0 && len(data.Checkpoint.State) > 0 {
			cp, _, cpErr = decodeSessionCheckpoint(id, data.Checkpoint, false)
		}
	}
	if cpErr != nil {
		cp = nil
	}
	out := &sessionOpenSnapshot{}
	if stored {
		out.Manifest, out.State, err = s.decodeStoredSessionFiles(id, data)
	}
	if err != nil {
		return nil, err
	}
	if cp != nil {
		out.Timeline, out.Turns, out.Queue = cp.Timeline, cp.Turns, cp.Queue
	}
	if stored && len(data.Timeline) > 0 && json.Unmarshal(data.Timeline, &out.Timeline) == nil {
		// The store's root snapshot is authoritative.
	}
	if stored && len(data.Turns) > 0 {
		_ = json.Unmarshal(data.Turns, &out.Turns)
	}
	if stored && len(data.Queue) > 0 {
		_ = json.Unmarshal(data.Queue, &out.Queue)
	}
	out.Turns = normalizeTurnRecords(out.Turns)
	out.Queue = normalizeQueuedTurns(out.Queue)
	if s.cfg != nil && s.cfg.Runtime.Recovery.AutoRepairSessions {
		for i := range out.Queue {
			if out.Queue[i].Status == "injected" {
				out.Queue[i].Status = "queued"
				out.Queue[i].Mode = QueueModeFollowUp
				out.Queue[i].UpdatedAt = s.now()
				if out.Queue[i].Envelope.Metadata == nil {
					out.Queue[i].Envelope.Metadata = make(map[string]string)
				}
				out.Queue[i].Envelope.Metadata["queue_mode"] = string(QueueModeFollowUp)
				out.QueueRecovered = true
			}
		}
	}
	var journal []events.Event
	if stored && len(data.EventJournal) > 0 {
		journal = decodeSessionEventJournal(data.EventJournal)
	}
	out.Timeline = mergeTimelineEvents(out.Timeline, journal)
	out.Graph, err = s.decodeSessionGraph(id, data.Graph)
	if err != nil {
		return nil, err
	}
	return out, nil
}
