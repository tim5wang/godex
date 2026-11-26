package memory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tim5wang/godex/internal/core/scope"
	"github.com/tim5wang/godex/internal/platform/fsutil"
	"github.com/tim5wang/godex/internal/platform/processlock"
)

var storeMutations sync.Map

// MigrateLegacyCandidates merges the old temporary inbox into the instance inbox.
// Call it with the server stopped. Archive the source only after the merge is saved.
func (m *Manager) MigrateLegacyCandidates(tempDir string) error {
	if strings.TrimSpace(tempDir) == "" {
		return nil
	}
	if m.durablePartition != "root" {
		return fmt.Errorf("memory: the temporary inbox belongs to the instance")
	}
	unlock := m.lockCandidates()
	defer unlock()
	source := filepath.Join(tempDir, "memory_candidates.json")
	if _, err := os.Stat(source); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	archive := source + ".migrated"
	if _, err := os.Lstat(archive); err == nil {
		archive = fmt.Sprintf("%s.%d", archive, time.Now().UnixNano())
	} else if !os.IsNotExist(err) {
		return err
	}
	legacy, err := LoadCandidates(source)
	if err != nil {
		return err
	}
	if len(legacy) != 0 {
		current, err := m.ListCandidates()
		if err != nil {
			return err
		}
		if err := m.writeCandidates(append(current, legacy...)); err != nil {
			return err
		}
	}
	return os.Rename(source, archive)
}

func (m *Manager) lockMutation() (func(), error) {
	lock, _ := storeMutations.LoadOrStore(m.dir, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	kind, _, _ := scope.Parse(m.scope)
	if kind != scope.KindPersonal && kind != scope.KindSession && m.durablePartition != "root" {
		return mu.Unlock, nil
	}
	fence, err := processlock.Acquire(filepath.Join(m.dir, ".durable-write.lock"))
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	return func() {
		_ = fence.Close()
		mu.Unlock()
	}, nil
}

// ImportLegacyPreferences copies only explicit user preferences for the local
// operator. Original IDs, evidence files and all legacy work records remain.
// Other users/tenants must never inherit this instance-wide compatibility data.
func ImportLegacyPreferences(base string, owner Owner, target *Manager) error {
	if owner.TenantID != "" || owner.UserID != "local-operator" {
		return nil
	}
	unlock, err := target.lockMutation()
	if err != nil {
		return err
	}
	defer unlock()
	marker := filepath.Join(target.dir, "legacy-preferences-imported.json")
	if _, err := os.Stat(marker); err == nil {
		return nil
	}
	if err := target.ensureStore(); err != nil {
		return err
	}
	original := NewLegacyManager(base)
	rows, err := original.Search(SearchOptions{Type: TypeUser, Status: StatusAll})
	if err != nil {
		return err
	}
	entries, err := target.readEntries()
	if err != nil {
		return err
	}
	var ids []string
	var changed []StoredMemory
	for _, row := range rows {
		found := false
		for _, entry := range entries {
			if entry.ID == row.ID || entry.Title == row.Title {
				found = true
				break
			}
		}
		if found {
			continue
		}
		row.File = uniqueFileName(entries, slugify(row.Title))
		entries = append(entries, row.Entry)
		ids = append(ids, row.ID)
		changed = append(changed, row)
	}
	if err = target.persistDurable(entries, changed, nil); err != nil {
		return err
	}
	for _, row := range changed {
		if err = target.appendAudit(AuditLogEntry{Action: AuditRestore, MemoryID: row.ID, After: &row, Source: "legacy-preference-migration", Message: "Copied explicit local-operator preference; original retained."}); err != nil {
			return err
		}
	}
	raw, _ := json.Marshal(map[string]any{"imported_ids": ids, "source": base})
	return fsutil.WriteFileAtomic(marker, raw, 0600)
}

func (m *Manager) lockCandidates() func() {
	lock, _ := storeMutations.LoadOrStore(m.dir+"/candidates", &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (m *Manager) lockInitialization() func() {
	lock, _ := storeMutations.LoadOrStore(m.dir+"/initialization", &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}
