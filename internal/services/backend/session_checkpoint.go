package backend

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/sessionstore"
)

func (s *Service) readSessionCheckpoint(sessionID string) (*sessionCheckpointSnapshot, bool, error) {
	if data, ok, err := s.readSessionStoreData(context.Background(), sessionID); err != nil {
		return nil, false, err
	} else if ok && data.Checkpoint != nil && len(data.Checkpoint.Manifest) > 0 && len(data.Checkpoint.State) > 0 {
		return decodeSessionCheckpoint(sessionID, data.Checkpoint, false)
	}
	return s.readFileSessionCheckpoint(sessionID)
}

func (s *Service) readFileSessionCheckpoint(sessionID string) (*sessionCheckpointSnapshot, bool, error) {
	dir := s.sessionDir(sessionID)
	pointerData, exists, err := readOptionalFile(filepath.Join(dir, checkpointPointerName))
	if err != nil || !exists {
		return nil, exists, err
	}
	var pointer sessionCheckpointPointer
	if err := json.Unmarshal(pointerData, &pointer); err != nil {
		return nil, true, newSessionCorruptError(sessionID, "decode %s: %v", checkpointPointerName, err)
	}
	current := strings.TrimSpace(pointer.Current)
	if current == "" || current == "." || current == ".." || current != filepath.Base(current) {
		return nil, true, newSessionCorruptError(sessionID, "invalid checkpoint pointer")
	}
	checkpointDir := filepath.Join(dir, checkpointsDirName, current)
	var data sessionstore.CheckpointData
	for _, file := range []struct {
		name     string
		raw      *json.RawMessage
		required bool
	}{
		{manifestFileName, &data.Manifest, true},
		{stateFileName, &data.State, true},
		{timelineFileName, &data.Timeline, false},
		{turnsFileName, &data.Turns, false},
		{turnQueueFileName, &data.Queue, false},
	} {
		raw, exists, err := readOptionalFile(filepath.Join(checkpointDir, file.name))
		if err != nil {
			return nil, true, err
		}
		if file.required && !exists {
			return nil, true, newSessionCorruptError(sessionID, "checkpoint missing %s", file.name)
		}
		*file.raw = raw
	}
	return decodeSessionCheckpoint(sessionID, &data, true)
}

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

func (s *Service) legacyFileNewerThanCheckpoint(sessionID string, names ...string) bool {
	dir := s.sessionDir(sessionID)
	pointerInfo, err := os.Stat(filepath.Join(dir, checkpointPointerName))
	if err != nil {
		return false
	}
	for _, name := range names {
		info, err := os.Stat(filepath.Join(dir, name))
		if err == nil && info.ModTime().After(pointerInfo.ModTime()) {
			return true
		}
	}
	return false
}
