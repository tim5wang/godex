//go:build gmem_probe

package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tim5wang/gmem/sqlite"
	"github.com/tim5wang/gmem/store"
)

const durableCatalogID = "godex-durable-catalog"

type gmemDurable struct {
	path, namespace string
	scope           store.Scope
	marker          durableMarker
}

type durableCatalogEntry struct {
	Entry Entry  `json:"entry"`
	Body  string `json:"body_id"`
}

func durableDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func newGmemDurable(dir string, marker durableMarker) gmemDurable {
	s := store.ScopeUser
	if strings.HasPrefix(marker.Partition, "session:") {
		s = store.ScopeAgent
	} else if marker.Partition == "root" {
		s = store.ScopeGlobal
	}
	return gmemDurable{
		path:      filepath.Join(dir, ".gmem-"+marker.Operation.String()+".sqlite"),
		namespace: "godex:durable:" + durableDigest([]byte(marker.Partition+"\x00"+marker.Operation.String()+"\x00"+marker.SourceHash)),
		scope:     s,
		marker:    marker,
	}
}

func openDurableAuthority(dir string, marker durableMarker) (durableAuthority, error) {
	target := newGmemDurable(dir, marker)
	info, err := os.Lstat(target.path)
	if err != nil {
		return nil, fmt.Errorf("open active gmem durable store: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("memory: active gmem database must be a private regular file")
	}
	return target, nil
}

func (a gmemDurable) tx(use func(context.Context, store.Store) error) error {
	ctx := context.Background()
	path, err := filepath.Abs(a.path)
	if err != nil {
		return err
	}
	db, err := sqlite.Open(ctx, sqlite.Config{Path: (&url.URL{Path: path}).EscapedPath()})
	if err != nil {
		return err
	}
	defer db.Close()
	return db.Ports().Store.Tx(ctx, use)
}

func (a gmemDurable) catalog(ctx context.Context, tx store.Store) ([]durableCatalogEntry, string, error) {
	e, err := tx.GetEpisode(ctx, durableCatalogID)
	if err != nil {
		return nil, "", err
	}
	if e.Namespace != a.namespace || e.Scope != a.scope || e.Role != "durable_catalog" || e.ContentHash != durableDigest([]byte(e.Content)) {
		return nil, "", errors.New("memory: gmem durable catalogue does not match its partition")
	}
	var entries []durableCatalogEntry
	if err := json.Unmarshal([]byte(e.Content), &entries); err != nil {
		return nil, "", err
	}
	return entries, a.marker.Operation.String() + ":" + e.ContentHash, nil
}

func (a gmemDurable) entries() ([]Entry, string, error) {
	var entries []Entry
	var revision string
	err := a.tx(func(ctx context.Context, tx store.Store) error {
		rows, rev, err := a.catalog(ctx, tx)
		if err != nil {
			return err
		}
		revision = rev
		entries = make([]Entry, 0, len(rows))
		for _, row := range rows {
			row.Entry.durableBody = row.Body
			entries = append(entries, row.Entry)
		}
		return nil
	})
	return entries, revision, err
}

func (a gmemDurable) body(entry Entry) (string, error) {
	var body string
	err := a.tx(func(ctx context.Context, tx store.Store) error {
		var err error
		body, err = a.readBody(ctx, tx, entry.ID, entry.durableBody)
		return err
	})
	return body, err
}

func (a gmemDurable) readBody(ctx context.Context, tx store.Store, entryID, memoryID string) (string, error) {
	row, err := tx.GetMemory(ctx, memoryID)
	if err != nil {
		return "", err
	}
	return a.bodyContent(entryID, memoryID, row)
}

func (a gmemDurable) bodyContent(entryID, memoryID string, row store.Memory) (string, error) {
	content := row.Content
	if content == "\n" {
		content = ""
	}
	if row.ID != memoryID || row.Scope != a.scope || row.SourceEpisode != durableCatalogID || a.bodyID(entryID, content) != memoryID {
		return "", errors.New("memory: gmem durable body does not match its record")
	}
	return content, nil
}

func (a gmemDurable) records() ([]StoredMemory, error) {
	var records []StoredMemory
	err := a.tx(func(ctx context.Context, tx store.Store) error {
		rows, _, err := a.catalog(ctx, tx)
		if err != nil {
			return err
		}
		bodies, err := a.loadBodies(ctx, tx, rows)
		if err != nil {
			return err
		}
		records = make([]StoredMemory, 0, len(rows))
		for _, row := range rows {
			body, err := a.bodyContent(row.Entry.ID, row.Body, bodies[row.Body])
			if err != nil {
				return err
			}
			records = append(records, StoredMemory{Entry: row.Entry, Content: body})
		}
		return nil
	})
	return records, err
}

func (a gmemDurable) loadBodies(ctx context.Context, tx store.Store, entries []durableCatalogEntry) (map[string]store.Memory, error) {
	keys := make([]string, 0, len(entries))
	for _, entry := range entries {
		keys = append(keys, entry.Body)
	}
	query := store.MemoryQuery{Scope: a.scope, IncludeInvalid: true}
	var rows []store.Memory
	var err error
	if lookup, ok := tx.(store.MemoryLookup); ok {
		rows, err = lookup.ListMemoriesByID(ctx, query, keys)
	} else {
		rows, err = tx.ListMemories(ctx, query)
	}
	if err != nil {
		return nil, err
	}
	bodies := make(map[string]store.Memory, len(rows))
	for _, row := range rows {
		bodies[row.ID] = row
	}
	return bodies, nil
}

func (a gmemDurable) bodyID(id, body string) string {
	return durableDigest([]byte(a.namespace + "\x00" + id + "\x00" + body))
}

func (a gmemDurable) apply(entries []Entry, records []StoredMemory) error {
	if a.marker.RollingBack {
		return errDurableRollback
	}
	return a.tx(func(ctx context.Context, tx store.Store) error {
		current, _, err := a.catalog(ctx, tx)
		if err != nil {
			return err
		}
		return a.write(ctx, tx, entries, records, current)
	})
}

func (a gmemDurable) write(ctx context.Context, tx store.Store, entries []Entry, records []StoredMemory, current []durableCatalogEntry) error {
	sortEntries(entries)
	if err := validateDurableEntries(entries); err != nil {
		return err
	}
	bodies := make(map[string]string, len(current))
	for _, entry := range current {
		bodies[entry.Entry.ID] = entry.Body
	}
	now := time.Now().Unix()
	for _, record := range records {
		id := a.bodyID(record.ID, record.Content)
		if bodies[record.ID] != id {
			// Bodies are immutable. The catalogue controls which are visible
			// and carries the original GoDex lifecycle and origin metadata.
			_, err := a.readBody(ctx, tx, record.ID, id)
			if errors.Is(err, store.ErrNotFound) {
				content := record.Content
				// Legacy files can have an empty body. gmem rows require content.
				if content == "" {
					content = "\n"
				}
				err = tx.PutMemory(ctx, store.Memory{ID: id, Scope: a.scope, Kind: store.KindSemantic,
					Content: content, TCreated: now, TValid: now, SourceEpisode: durableCatalogID})
			}
			if err != nil {
				return err
			}
		}
		bodies[record.ID] = id
	}
	catalogue := make([]durableCatalogEntry, 0, len(entries))
	for _, entry := range entries {
		id := bodies[entry.ID]
		if id == "" {
			return fmt.Errorf("memory: missing gmem body for %q", entry.ID)
		}
		catalogue = append(catalogue, durableCatalogEntry{Entry: entry, Body: id})
	}
	return a.putCatalog(ctx, tx, catalogue, now)
}

func (a gmemDurable) putCatalog(ctx context.Context, tx store.Store, catalogue []durableCatalogEntry, now int64) error {
	data, err := json.Marshal(catalogue)
	if err != nil {
		return err
	}
	return tx.PutEpisode(ctx, store.Episode{ID: durableCatalogID, Namespace: a.namespace,
		Scope: a.scope, Role: "durable_catalog", Content: string(data), ContentHash: durableDigest(data), At: now})
}

func validateDurableEntries(entries []Entry) error {
	ids, paths := make(map[string]bool, len(entries)), make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.ID == "" || ids[entry.ID] || paths[entry.File] || !filepath.IsLocal(entry.File) ||
			filepath.Base(entry.File) != entry.File || filepath.Ext(entry.File) != ".md" || strings.EqualFold(entry.File, EntrypointName) {
			return fmt.Errorf("memory: invalid or duplicate durable record %q", entry.ID)
		}
		ids[entry.ID], paths[entry.File] = true, true
	}
	return nil
}
