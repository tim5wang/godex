package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

const durableMarkerFile = ".gmem-active.json"

var errDurableRollback = errors.New("memory: durable rollback is in progress")

type durableMarker struct {
	Partition   string    `json:"partition"`
	Operation   uuid.UUID `json:"operation_id"`
	SourceHash  string    `json:"source_hash"`
	SourceCount int       `json:"source_records"`
	RollingBack bool      `json:"rolling_back,omitempty"`
}

type durableAuthority interface {
	entries() ([]Entry, string, error)
	body(Entry) (string, error)
	records() ([]StoredMemory, error)
	apply([]Entry, []StoredMemory) error
}

func (m *Manager) durableMarker() (durableMarker, error) {
	return m.readDurableMarker(durableMarkerFile)
}

func (m *Manager) readDurableMarker(name string) (durableMarker, error) {
	var marker durableMarker
	raw, err := os.ReadFile(filepath.Join(m.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return marker, nil
	}
	if err != nil {
		return marker, err
	}
	if err := json.Unmarshal(raw, &marker); err != nil {
		return marker, err
	}
	if marker.Operation == uuid.Nil || marker.SourceHash == "" || marker.SourceCount < 0 ||
		m.durablePartition == "" || marker.Partition != m.durablePartition {
		return marker, fmt.Errorf("memory: durable cutover partition does not match")
	}
	return marker, nil
}

func (m *Manager) durableAuthority() (durableAuthority, error) {
	marker, err := m.durableMarker()
	if err != nil || marker.Operation == uuid.Nil {
		return nil, err
	}
	return openDurableAuthority(m.dir, marker)
}
