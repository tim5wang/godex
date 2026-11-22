package memory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// MigrationSnapshot is an inventory of one frozen legacy directory. Cleanup
// and review files contribute counts and digests, with their bodies retained
// in the source snapshot.
type MigrationSnapshot struct {
	Records      []StoredMemory
	Missing      []string
	Unsafe       []string
	Pending      int
	Suppressions int
	Audit        int
	Files        map[string]string
}

// ReadMigrationSnapshot reads the old index and referenced bodies without
// initializing the store or performing any maintenance.
func ReadMigrationSnapshot(ctx context.Context, root *os.Root) (MigrationSnapshot, error) {
	snapshot := MigrationSnapshot{Files: map[string]string{}}
	read := func(name string) ([]byte, fs.FileInfo, error) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		info, err := root.Lstat(name)
		if err != nil {
			return nil, nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("snapshot file %q is not regular", name)
		}
		data, err := root.ReadFile(name)
		if err == nil {
			snapshot.Files[name] = fmt.Sprintf("%x", sha256.Sum256(data))
		}
		return data, info, err
	}
	data, _, err := read(IndexFileName)
	var entries []Entry
	switch {
	case err == nil:
		entries, err = decodeEntries(data)
	case errors.Is(err, fs.ErrNotExist):
		data, _, err = read(EntrypointName)
		if err == nil {
			entries = parseIndex(string(data))
		} else if errors.Is(err, fs.ErrNotExist) {
			snapshot.Missing = append(snapshot.Missing, IndexFileName+" or "+EntrypointName)
			err = nil
		}
	}
	if err != nil {
		return MigrationSnapshot{}, err
	}
	for _, entry := range entries {
		name := entry.File
		if !filepath.IsLocal(name) || filepath.Base(name) != name || filepath.Ext(name) != ".md" || name == EntrypointName {
			snapshot.Unsafe = append(snapshot.Unsafe, name)
			continue
		}
		data, info, err := read(name)
		if errors.Is(err, fs.ErrNotExist) {
			snapshot.Missing = append(snapshot.Missing, name)
			continue
		}
		if err != nil {
			return MigrationSnapshot{}, err
		}
		record := parseMemoryRecord(name, data, info.ModTime().UTC())
		record.Entry = mergeEntryMetadata(entry, record.Entry)
		snapshot.Records = append(snapshot.Records, record)
	}

	for _, file := range []struct {
		name  string
		count *int
	}{
		{CandidatesFileName, &snapshot.Pending},
		{suppressionsFileName, &snapshot.Suppressions},
		{AuditLogFileName, &snapshot.Audit},
	} {
		data, _, err := read(file.name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return MigrationSnapshot{}, err
		}
		if file.name == AuditLogFileName {
			for line := range bytes.SplitSeq(data, []byte("\n")) {
				if len(bytes.TrimSpace(line)) > 0 {
					(*file.count)++
				}
			}
		} else if len(bytes.TrimSpace(data)) > 0 {
			var rows []json.RawMessage
			if err := json.Unmarshal(data, &rows); err != nil {
				return MigrationSnapshot{}, fmt.Errorf("snapshot %s: %w", file.name, err)
			}
			*file.count = len(rows)
		}
	}
	return snapshot, nil
}
