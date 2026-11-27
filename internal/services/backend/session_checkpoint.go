package backend

import (
	"encoding/json"
	"strings"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/sessionstore"
)

func decodeSessionCheckpoint(sessionID string, data *sessionstore.CheckpointData, fromFiles bool) (*sessionCheckpointSnapshot, bool, error) {
	var manifest SessionManifest
	if err := json.Unmarshal(data.Manifest, &manifest); err != nil {
		return nil, true, newSessionCorruptError(sessionID, "decode checkpoint %s: %v", manifestFileName, err)
	}
	expected := strings.TrimSpace(manifest.StateDigest)
	if fromFiles && expected == "" {
		return nil, true, newSessionCorruptError(sessionID, "missing state_digest in checkpoint %s", manifestFileName)
	}
	if expected != "" && stateDigest(data.State) != expected {
		return nil, true, newSessionCorruptError(sessionID, "checkpoint state digest mismatch")
	}
	var state agent.SessionState
	if err := json.Unmarshal(data.State, &state); err != nil {
		return nil, true, newSessionCorruptError(sessionID, "decode checkpoint %s: %v", stateFileName, err)
	}
	snapshot := &sessionCheckpointSnapshot{Manifest: &manifest, State: &state}
	for _, file := range []struct {
		name   string
		raw    json.RawMessage
		target any
	}{
		{timelineFileName, data.Timeline, &snapshot.Timeline},
		{turnsFileName, data.Turns, &snapshot.Turns},
		{turnQueueFileName, data.Queue, &snapshot.Queue},
	} {
		if file.raw == nil || (!fromFiles && len(file.raw) == 0) {
			continue
		}
		if err := json.Unmarshal(file.raw, file.target); err != nil {
			return nil, true, newSessionCorruptError(sessionID, "decode checkpoint %s: %v", file.name, err)
		}
	}
	if len(data.Turns) > 0 {
		snapshot.Turns = normalizeTurnRecords(snapshot.Turns)
	}
	if len(data.Queue) > 0 {
		snapshot.Queue = normalizeQueuedTurns(snapshot.Queue)
	}
	return snapshot, true, nil
}
