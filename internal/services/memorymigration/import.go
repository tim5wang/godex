//go:build gmem_probe

package memorymigration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tim5wang/gmem/recall"
	"github.com/tim5wang/gmem/sqlite"
	"github.com/tim5wang/gmem/store"
)

const receiptID = "godex-g02-import"

func Import(ctx context.Context, source, output string, plan Plan) error {
	for _, part := range plan.Partitions {
		if len(part.Report.Missing) > 0 || len(part.Report.Conflicts) > 0 {
			return fmt.Errorf("partition %s has missing or conflicting source records", part.Report.Key)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := importDirectory(source, output, plan.Report.MappingHash)
	if err != nil {
		return err
	}
	for _, part := range plan.Partitions {
		if err := ctx.Err(); err != nil {
			return err
		}
		if part.Spec.Excluded {
			continue
		}
		if err := importPartition(ctx, dir, plan.Report, part); err != nil {
			return fmt.Errorf("import partition %s: %w", part.Report.Key, err)
		}
	}
	return nil
}

func importDirectory(source, output, digest string) (string, error) {
	output, err := filepath.Abs(output)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(output))
	if err != nil {
		return "", err
	}
	output = filepath.Join(parent, filepath.Base(output))
	source, err = filepath.Abs(source)
	if err != nil {
		return "", err
	}
	source, err = filepath.EvalSymlinks(source)
	if err != nil {
		return "", err
	}
	if within(source, output) || within(output, source) {
		return "", errors.New("import output and frozen source directories must be disjoint")
	}
	dir := filepath.Join(output, digest)
	for _, name := range []string{output, dir} {
		if err := ensurePrivateDir(name); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func ensurePrivateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return checkPrivateDir(dir)
}

func checkPrivateDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("directory %q must be private and must not be a symlink", dir)
	}
	return nil
}

func within(base, name string) bool {
	rel, err := filepath.Rel(base, name)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func importPartition(ctx context.Context, dir string, report migrationReport, part migrationPartition) error {
	target := filepath.Join(dir, part.Report.Key+".sqlite")
	proof := report.MappingHash + ":" + part.Report.Key
	if err := checkReceipt(ctx, target, proof); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	staging, err := os.MkdirTemp(dir, ".partition-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	temp := filepath.Join(staging, "memory.sqlite")
	f, err := os.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := writePartition(ctx, temp, report.FrozenAt, part, proof); err != nil {
		return err
	}
	// Verify the closed database itself contains the receipt before publishing.
	// An immutable connection reads only the main file, without any WAL sidecar.
	if err := checkReceipt(ctx, temp, proof); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Link(temp, target); errors.Is(err, os.ErrExist) {
		return checkReceipt(ctx, target, proof)
	} else if err != nil {
		return err
	}
	return nil
}

func checkReceipt(ctx context.Context, path, proof string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("output %q is not a private regular file", path)
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer db.Close()
	var content string
	if err := db.QueryRowContext(ctx, "SELECT content FROM episodes WHERE id = ?", receiptID).Scan(&content); err != nil {
		return fmt.Errorf("read import receipt: %w", err)
	}
	if content != proof {
		return errors.New("import receipt does not match this snapshot")
	}
	return nil
}

func writePartition(ctx context.Context, file string, at time.Time, part migrationPartition, proof string) error {
	escaped := (&url.URL{Path: file}).EscapedPath()
	db, err := sqlite.Open(ctx, sqlite.Config{Path: escaped})
	if err != nil {
		return err
	}
	return errors.Join(writeProjection(ctx, db, at, part, proof), db.Close())
}

func writeProjection(ctx context.Context, db *sqlite.DB, at time.Time, part migrationPartition, proof string) error {
	ports := db.Ports()
	writer := recall.NewWriter(ports)
	namespace := "godex:" + part.Report.Key
	return ports.Store.Tx(ctx, func(txCtx context.Context, tx store.Store) error {
		for _, record := range part.Records {
			if err := txCtx.Err(); err != nil {
				return err
			}
			payload, err := json.Marshal(struct {
				Status  string          `json:"status"`
				Source  json.RawMessage `json:"source"`
				Body    string          `json:"body"`
				Aliases []indexedAlias  `json:"search_aliases,omitempty"`
			}{record.State, record.Source, record.Body, record.Aliases})
			if err != nil {
				return err
			}
			id := MemoryID(part.Report.Key, record.ID)
			payloadHash := hash(payload)
			episode := store.Episode{
				ID: "source:" + id + ":" + payloadHash, Scope: part.Report.Scope,
				Namespace: namespace, Role: "migration", At: at.Unix(),
				Content: string(payload), ContentHash: payloadHash,
			}
			if err := tx.PutEpisode(txCtx, episode); err != nil {
				return err
			}
			if record.State != "current" {
				continue
			}
			written, err := writer.PutMemory(txCtx, store.Memory{
				ID: id, Scope: part.Report.Scope, Kind: record.Kind, Content: record.Body,
				TValid: at.Unix(), TCreated: at.Unix(), TInvalid: expirySecond(record.ValidUntil), SourceEpisode: episode.ID,
			})
			if err != nil {
				return err
			}
			if record.Title != "" || len(record.Aliases) > 0 {
				text := []string{record.Title, record.Body}
				for _, alias := range record.Aliases {
					text = append(text, alias.Name)
				}
				document := store.Document{
					ID: written.ID, Version: written.Version, Scope: part.Report.Scope, Text: strings.Join(text, "\n"),
				}
				if err := ports.Lexical.Index(txCtx, []store.Document{document}); err != nil {
					return err
				}
			}
		}
		if part.Catalog != nil {
			content, err := json.Marshal(part.Catalog)
			if err != nil {
				return err
			}
			if err := tx.PutEpisode(txCtx, store.Episode{
				ID: catalogEpisodeID, Scope: part.Report.Scope, Namespace: namespace, Role: "catalog",
				At: at.Unix(), Content: string(content), ContentHash: hash(content),
			}); err != nil {
				return err
			}
		}
		return tx.PutEpisode(txCtx, store.Episode{
			ID: receiptID, Scope: part.Report.Scope, Namespace: namespace, Role: "migration",
			At: at.Unix(), Content: proof, ContentHash: hash([]byte(proof)),
		})
	})
}

func MemoryID(partition, sourceID string) string {
	return "godex:" + hash([]byte(partition+":"+sourceID))
}
