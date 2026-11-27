package sessionstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// MigrationReport records a complete, idempotent JSON-to-SQLite copy.
type MigrationReport struct {
	StartedAt  time.Time          `json:"started_at"`
	FinishedAt time.Time          `json:"finished_at"`
	Source     string             `json:"source"`
	Target     string             `json:"target"`
	Total      int                `json:"total"`
	Copied     int                `json:"copied"`
	Skipped    int                `json:"skipped"`
	Failed     int                `json:"failed"`
	Sessions   []MigrationSession `json:"sessions"`
}

type MigrationSession struct {
	SessionID    string `json:"session_id"`
	Status       string `json:"status"`
	SourceDigest string `json:"source_digest"`
	TargetDigest string `json:"target_digest,omitempty"`
	Error        string `json:"error,omitempty"`
}

// MigrateJSONToSQLite copies every persisted JSON session into SQLite and reads
// each row back. Existing equal rows are skipped, making an interrupted import
// safe to rerun.
func MigrateJSONToSQLite(ctx context.Context, sourceDir, sqlitePath string) (MigrationReport, error) {
	report := MigrationReport{
		StartedAt: time.Now().UTC(),
		Source:    sourceDir,
		Target:    sqlitePath,
	}
	if strings.TrimSpace(sourceDir) == "" || strings.TrimSpace(sqlitePath) == "" {
		return report, fmt.Errorf("source and target paths are required")
	}
	ids, err := JSONSessionIDs(sourceDir)
	if err != nil {
		return report, err
	}
	report.Total = len(ids)
	var skipped []MigrationSession
	for _, id := range ids {
		sessionPath := filepath.Join(sourceDir, id)
		manifest, err := os.Stat(filepath.Join(sessionPath, manifestFile))
		if err != nil || !manifest.Mode().IsRegular() {
			skipped = append(skipped, MigrationSession{SessionID: id, Status: "skipped", Error: "missing manifest"})
			continue
		}
		state, err := os.Stat(filepath.Join(sessionPath, stateFile))
		if err != nil || !state.Mode().IsRegular() {
			skipped = append(skipped, MigrationSession{SessionID: id, Status: "skipped", Error: "missing state"})
			continue
		}
	}
	source := NewJSONStore(sourceDir)
	target, err := NewSQLiteStore(sqlitePath)
	if err != nil {
		return report, err
	}
	defer target.Close()
	external := sourceDir
	if resolved, err := filepath.EvalSymlinks(sourceDir); err == nil {
		external = resolved
	}
	if internalState := filepath.Join(sqlitePath, "internal-state"); external == internalState {
		return report, fmt.Errorf("source directory must not be the target internal-state directory")
	}

	for _, id := range ids {
		if slices.ContainsFunc(skipped, func(item MigrationSession) bool { return item.SessionID == id }) {
			continue
		}
		item, itemErr := migrateSession(ctx, source, target, id)
		report.Sessions = append(report.Sessions, item)
		switch {
		case itemErr != nil:
			report.Failed++
		case item.Status == "skipped":
			report.Skipped++
		default:
			report.Copied++
		}
	}
	report.FinishedAt = time.Now().UTC()
	report.Sessions = append(report.Sessions, skipped...)
	sort.Slice(report.Sessions, func(i, j int) bool { return report.Sessions[i].SessionID < report.Sessions[j].SessionID })
	if report.Failed > 0 {
		return report, fmt.Errorf("%d session(s) failed migration", report.Failed)
	}
	return report, nil
}

func migrateSession(ctx context.Context, source, target Store, id string) (MigrationSession, error) {
	item := MigrationSession{SessionID: id}
	if err := ctx.Err(); err != nil {
		return item, err
	}
	data, ok, err := source.Load(ctx, id)
	if err != nil {
		item.Status, item.Error = "failed", err.Error()
		return item, err
	}
	if !ok {
		err = fmt.Errorf("session %q disappeared during migration", id)
		item.Status, item.Error = "failed", err.Error()
		return item, err
	}
	item.SourceDigest, err = sessionDataDigest(data)
	if err != nil {
		item.Status, item.Error = "failed", err.Error()
		return item, err
	}
	existing, exists, err := target.Load(ctx, id)
	if err != nil {
		item.Status, item.Error = "failed", err.Error()
		return item, err
	}
	if exists {
		item.TargetDigest, err = sessionDataDigest(existing)
		if err != nil {
			item.Status, item.Error = "failed", err.Error()
			return item, err
		}
		if item.TargetDigest == item.SourceDigest {
			item.Status = "skipped"
			return item, nil
		}
	}
	if err := target.Save(ctx, data); err != nil {
		item.Status, item.Error = "failed", err.Error()
		return item, err
	}
	loaded, exists, err := target.Load(ctx, id)
	if err != nil {
		item.Status, item.Error = "failed", err.Error()
		return item, err
	}
	if !exists {
		err = fmt.Errorf("session %q missing after migration", id)
		item.Status, item.Error = "failed", err.Error()
		return item, err
	}
	item.TargetDigest, err = sessionDataDigest(loaded)
	if err != nil {
		item.Status, item.Error = "failed", err.Error()
		return item, err
	}
	if item.SourceDigest != item.TargetDigest {
		err = fmt.Errorf("session %q digest mismatch", id)
		item.Status, item.Error = "failed", err.Error()
		return item, err
	}
	item.Status = "copied"
	return item, nil
}

// JSONSessionIDs lists complete legacy session directories only. Repair
// backups and hidden directories are intentionally excluded.
func JSONSessionIDs(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		manifest, err := os.Stat(filepath.Join(root, entry.Name(), manifestFile))
		if err != nil || !manifest.Mode().IsRegular() {
			continue
		}
		state, err := os.Stat(filepath.Join(root, entry.Name(), stateFile))
		if err != nil || !state.Mode().IsRegular() {
			continue
		}
		ids = append(ids, entry.Name())
	}
	sort.Strings(ids)
	return ids, nil
}

func sessionDataDigest(data SessionData) (string, error) {
	hash := sha256.New()
	writeField := func(value []byte) {
		_, _ = hash.Write([]byte(fmt.Sprintf("%d:", len(value))))
		_, _ = hash.Write(value)
	}
	writeField([]byte(data.SessionID))
	writeField(data.Manifest)
	writeField(data.State)
	writeField(data.Timeline)
	writeField(data.Turns)
	writeField(data.Queue)
	writeField(data.EventJournal)
	writeField(data.Graph)
	if data.Checkpoint == nil {
		writeField(nil)
		return hex.EncodeToString(hash.Sum(nil)), nil
	}
	writeField([]byte(data.Checkpoint.ID))
	writeField(data.Checkpoint.Pointer)
	writeField(data.Checkpoint.Manifest)
	writeField(data.Checkpoint.State)
	writeField(data.Checkpoint.Timeline)
	writeField(data.Checkpoint.Turns)
	writeField(data.Checkpoint.Queue)
	return hex.EncodeToString(hash.Sum(nil)), nil
}
