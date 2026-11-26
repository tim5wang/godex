package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/platform/fsutil"
)

type DurableCutoverReceipt struct {
	Operation  uuid.UUID `json:"operation_id"`
	SourceHash string    `json:"source_hash"`
	Phase      string    `json:"phase"`
	Records    int       `json:"records"`
}

// CutoverDurable seeds one host-bound partition from Markdown, verifies the
// projection, then publishes the marker while still holding the write fence.
func (m *Manager) CutoverDurable(ctx context.Context, operation uuid.UUID) (DurableCutoverReceipt, error) {
	if operation == uuid.Nil || m.durablePartition == "" {
		return DurableCutoverReceipt{}, errors.New("memory: cutover requires a bound partition and operation UUID")
	}
	unlock, err := m.lockMutation()
	if err != nil {
		return DurableCutoverReceipt{}, err
	}
	defer unlock()
	return m.cutoverDurableLocked(ctx, operation)
}

func (m *Manager) cutoverDurableLocked(ctx context.Context, operation uuid.UUID) (DurableCutoverReceipt, error) {
	marker, err := m.durableMarker()
	if err != nil {
		return DurableCutoverReceipt{}, err
	}
	if marker.Operation == operation && !marker.RollingBack {
		return m.durableReceipt(marker, "gmem")
	}
	if marker.Operation != uuid.Nil {
		return DurableCutoverReceipt{}, errors.New("memory: another cutover is active")
	}
	previous, err := m.readDurableMarker(durableRollbackFile(operation))
	if err != nil {
		return DurableCutoverReceipt{}, err
	}
	if previous.Operation != uuid.Nil {
		return DurableCutoverReceipt{}, errors.New("memory: this cutover has already been rolled back")
	}
	if err := m.ensureStore(); err != nil {
		return DurableCutoverReceipt{}, err
	}
	entries, records, digest, err := m.markdownSnapshot()
	if err != nil {
		return DurableCutoverReceipt{}, err
	}
	marker = durableMarker{Partition: m.durablePartition, Operation: operation, SourceHash: digest, SourceCount: len(records)}
	target := newGmemDurable(m.dir, marker)
	if err := target.seed(ctx, entries, records); err != nil {
		return DurableCutoverReceipt{}, err
	}
	projected, err := target.records()
	if err != nil {
		return DurableCutoverReceipt{}, err
	}
	if actual, err := digestDurableSnapshot(projected); err != nil || actual != digest {
		return DurableCutoverReceipt{}, errors.New("memory: gmem projection differs from the Markdown snapshot")
	}
	if err := m.publishDurableMarker(marker); err != nil {
		return DurableCutoverReceipt{}, err
	}
	return DurableCutoverReceipt{operation, digest, "gmem", len(records)}, nil
}

// EnsureDurable is idempotent for an already migrated partition.
func (m *Manager) EnsureDurable(ctx context.Context) (DurableCutoverReceipt, error) {
	if m.durablePartition == "" {
		return DurableCutoverReceipt{}, errors.New("memory: cutover requires a bound partition")
	}
	unlock, err := m.lockMutation()
	if err != nil {
		return DurableCutoverReceipt{}, err
	}
	defer unlock()
	marker, err := m.durableMarker()
	if err != nil {
		return DurableCutoverReceipt{}, err
	}
	op := marker.Operation
	if op == uuid.Nil {
		op = uuid.New()
	}
	return m.cutoverDurableLocked(ctx, op)
}

// Bound partitions start in gmem. Existing Markdown requires a migrated root
// before automatic conversion. An explicit rollback takes priority over both.
func (m *Manager) provisionDurableWrite() (*gmemDurable, error) {
	if m.durablePartition == "" || m.durablePartition == "root" {
		return nil, nil
	}
	root, err := NewManager(filepath.Dir(m.dir)).durableMarker()
	if err != nil || root.RollingBack {
		return nil, err
	}
	if root.Operation == uuid.Nil {
		entries, err := m.readMarkdownEntries()
		if err != nil || len(entries) > 0 {
			return nil, err
		}
	}
	files, err := os.ReadDir(m.dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, file := range files {
		if strings.HasPrefix(file.Name(), ".gmem-") && strings.HasSuffix(file.Name(), ".rolled-back.json") {
			return nil, nil
		}
	}
	if _, err := m.cutoverDurableLocked(context.Background(), uuid.New()); err != nil {
		return nil, err
	}
	return m.durableAuthority()
}

func (a gmemDurable) seed(ctx context.Context, entries []Entry, records []StoredMemory) error {
	f, err := os.OpenFile(a.path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err == nil {
		if err := f.Close(); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	if _, err := openDurableAuthority(filepath.Dir(a.path), a.marker); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.tx(func(ctx context.Context, tx store.Store) error {
		_, _, err := a.catalog(ctx, tx)
		if errors.Is(err, store.ErrNotFound) {
			if err := a.putCatalog(ctx, tx, []durableCatalogEntry{}, time.Now().Unix()); err != nil {
				return err
			}
			return a.write(ctx, tx, entries, records, nil)
		}
		return err
	})
}

// RollbackDurable restores the same GoDex IDs and paths from a stable target
// snapshot. If publishing Markdown is interrupted, a retry finishes it before
// admitting legacy writes again.
func (m *Manager) RollbackDurable(operation uuid.UUID) (DurableCutoverReceipt, error) {
	if operation == uuid.Nil {
		return DurableCutoverReceipt{}, errors.New("memory: rollback requires an operation UUID")
	}
	unlock, err := m.lockMutation()
	if err != nil {
		return DurableCutoverReceipt{}, err
	}
	defer unlock()
	marker, err := m.durableMarker()
	if err != nil {
		return DurableCutoverReceipt{}, err
	}
	if marker.Operation != operation {
		closed, err := m.readDurableMarker(durableRollbackFile(operation))
		if err != nil {
			return DurableCutoverReceipt{}, err
		}
		if closed.Operation != operation || !closed.RollingBack {
			return DurableCutoverReceipt{}, errors.New("memory: requested cutover is not active")
		}
		return m.durableReceipt(closed, "legacy")
	}
	target, err := openDurableAuthority(m.dir, marker)
	if err != nil {
		return DurableCutoverReceipt{}, err
	}
	records, err := target.records()
	if err != nil {
		return DurableCutoverReceipt{}, err
	}
	if !marker.RollingBack {
		_, _, source, err := m.markdownSnapshot()
		if err != nil {
			return DurableCutoverReceipt{}, err
		}
		if source != marker.SourceHash {
			return DurableCutoverReceipt{}, errors.New("memory: frozen Markdown changed during cutover")
		}
		marker.RollingBack = true
		if err := m.publishDurableMarker(marker); err != nil {
			return DurableCutoverReceipt{}, err
		}
	}
	if err := m.projectMarkdown(records); err != nil {
		return DurableCutoverReceipt{}, err
	}
	if err := os.Rename(filepath.Join(m.dir, durableMarkerFile), filepath.Join(m.dir, durableRollbackFile(operation))); err != nil {
		return DurableCutoverReceipt{}, err
	}
	return DurableCutoverReceipt{operation, marker.SourceHash, "legacy", len(records)}, nil
}

func durableRollbackFile(operation uuid.UUID) string {
	return ".gmem-" + operation.String() + ".rolled-back.json"
}

func (m *Manager) projectMarkdown(records []StoredMemory) error {
	old, err := m.readMarkdownEntries()
	if err != nil {
		return err
	}
	entries := make([]Entry, 0, len(records))
	files := make(map[string]bool, len(records))
	for _, record := range records {
		entries = append(entries, record.Entry)
		files[record.File] = true
	}
	if err := validateDurableEntries(entries); err != nil {
		return err
	}
	if err := validateDurableEntries(old); err != nil {
		return err
	}
	var removed []Entry
	for _, entry := range old {
		if !files[entry.File] {
			removed = append(removed, entry)
		}
	}
	return m.persistMarkdown(entries, records, removed)
}

func (m *Manager) publishDurableMarker(marker durableMarker) error {
	raw, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(filepath.Join(m.dir, durableMarkerFile), raw, 0600)
}

func (m *Manager) markdownSnapshot() ([]Entry, []StoredMemory, string, error) {
	entries, err := m.readMarkdownEntries()
	if err != nil {
		return nil, nil, "", err
	}
	if err := validateDurableEntries(entries); err != nil {
		return nil, nil, "", err
	}
	records := make([]StoredMemory, 0, len(entries))
	for i, entry := range entries {
		info, err := os.Lstat(filepath.Join(m.dir, entry.File))
		if err != nil {
			return nil, nil, "", err
		}
		if !info.Mode().IsRegular() {
			return nil, nil, "", fmt.Errorf("memory: %q is not a regular Markdown file", entry.File)
		}
		raw, err := os.ReadFile(filepath.Join(m.dir, entry.File))
		if err != nil {
			return nil, nil, "", err
		}
		record := parseMemoryRecord(entry.File, raw, info.ModTime().UTC())
		record.Entry = mergeEntryMetadata(entry, record.Entry)
		entries[i] = record.Entry
		records = append(records, record)
	}
	digest, err := digestDurableSnapshot(records)
	return entries, records, digest, err
}

func digestDurableSnapshot(records []StoredMemory) (string, error) {
	records = slices.Clone(records)
	slices.SortFunc(records, func(a, b StoredMemory) int { return strings.Compare(a.ID, b.ID) })
	raw, err := json.Marshal(records)
	if err != nil {
		return "", err
	}
	return durableDigest(raw), nil
}

func (m *Manager) durableReceipt(marker durableMarker, phase string) (DurableCutoverReceipt, error) {
	target, err := openDurableAuthority(m.dir, marker)
	if err != nil {
		return DurableCutoverReceipt{}, err
	}
	entries, _, err := target.entries()
	count := len(entries)
	if phase == "gmem" {
		count = marker.SourceCount
	}
	return DurableCutoverReceipt{marker.Operation, marker.SourceHash, phase, count}, err
}
