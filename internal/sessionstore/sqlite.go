package sessionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"modernc.org/sqlite"
)

const schemaVersion = 1

// Connection settings applied to every SQLite connection this package opens.
//
// They are passed as DSN `_pragma` parameters rather than executed once after
// opening: busy_timeout is per-connection, and database/sql may replace a
// connection after an error. Only the DSN guarantees that whichever connection
// serves a query already has the timeout configured — which is the difference
// between "wait briefly for the writer" and failing immediately with
// SQLITE_BUSY.
const (
	// busyTimeoutMS is how long a connection waits for a competing writer
	// before reporting SQLITE_BUSY. The previous default of 0 meant any overlap
	// with another connection failed instantly.
	busyTimeoutMS = 5000

	// sqliteBusy and sqliteLocked are the SQLite primary result codes
	// (https://sqlite.org/rescode.html) that mean "the file is contended",
	// as opposed to a real query error.
	sqliteBusy   = 5
	sqliteLocked = 6

	// busyRetryAttempts bounds the retry loop. With busy_timeout already in the
	// DSN this is a backstop for the remaining window, not the primary defence.
	busyRetryAttempts = 4

	// busyRetryBaseDelay is the first backoff; each attempt doubles it.
	busyRetryBaseDelay = 20 * time.Millisecond
)

// sqliteDSN builds the connection string for a database path.
//
// Two pragmas, both deliberate:
//
//   - busy_timeout is injected here rather than executed once after opening,
//     because it is per-CONNECTION and database/sql may replace the connection
//     after an error. Only the DSN guarantees that whichever connection serves a
//     query already has the timeout. Without it the default of 0 meant any
//     overlap with another writer failed instantly with SQLITE_BUSY.
//   - journal_mode=WAL lets readers proceed while a writer holds the lock, which
//     is what two concurrent conversations need. It is persistent in the file,
//     so this also migrates an existing rollback-journal database on first open.
//     WAL adds -wal/-shm sidecar files, so every store opener must Close its
//     handle — that is why the history-search pool and the process shutdown path
//     were fixed at the same time as this line was added.
func sqliteDSN(path string) string {
	return fmt.Sprintf("%s?_pragma=busy_timeout(%d)&_pragma=journal_mode(WAL)", path, busyTimeoutMS)
}

// isBusyError reports whether err is SQLite contention rather than a real
// failure. Both the typed result code and the (wrapped) message are checked so
// the retry survives errors that lost their type on the way out.
func isBusyError(err error) bool {
	if err == nil {
		return false
	}
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.Code() {
		case sqliteBusy, sqliteLocked:
			return true
		}
	}
	message := err.Error()
	return strings.Contains(message, "SQLITE_BUSY") ||
		strings.Contains(message, "SQLITE_LOCKED") ||
		strings.Contains(message, "database is locked")
}

type SQLiteStore struct {
	path string
	db   *sql.DB
}

func NewSQLiteStore(path string) (*SQLiteStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("missing sqlite path")
	}
	if strings.Contains(path, "?") {
		return nil, fmt.Errorf("sqlite path %q must not contain a query string", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		return nil, err
	}
	// A turn and its journal can persist concurrently. Share one connection
	// so writes through this local store queue instead of contending for SQLite.
	// This serialises THIS pool only; other pools (history search, the CLI
	// diagnostics path) still contend for the file lock, which busy_timeout now
	// absorbs instead of turning into an immediate failure.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	store := &SQLiteStore{path: path, db: db}
	if err := store.init(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

// Path reports the backing database file, letting callers recognise that a
// config reload still points at the same store instead of opening a second
// pool for it.
func (s *SQLiteStore) Path() string { return s.path }

func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

// withBusyRetry runs op, retrying SQLite contention with exponential backoff.
// busy_timeout already absorbs most collisions inside SQLite; this covers the
// cases it cannot, without surfacing a spurious error to the caller.
func (s *SQLiteStore) withBusyRetry(ctx context.Context, op func() error) error {
	var err error
	delay := busyRetryBaseDelay
	for attempt := 1; attempt <= busyRetryAttempts; attempt++ {
		err = op()
		if err == nil || !isBusyError(err) {
			return err
		}
		if attempt == busyRetryAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (after %d busy retries)", err, attempt)
		case <-time.After(delay):
		}
		delay *= 2
	}
	return err
}

// LoadManifest selects only the small manifest blob so session-list requests
// do not copy the potentially multi-megabyte state and timeline columns.
func (s *SQLiteStore) LoadManifest(ctx context.Context, id string) (json.RawMessage, bool, error) {
	row := s.db.QueryRowContext(ctx, `SELECT manifest FROM sessions WHERE session_id = ?`, id)
	var manifest []byte
	if err := row.Scan(&manifest); err != nil {
		if err == sql.ErrNoRows {
			return nil, false, nil
		}
		return nil, false, err
	}
	return raw(manifest), true, nil
}

// ReadSQLiteManifest reads the persisted owner binding without initializing or
// migrating the session database.
func ReadSQLiteManifest(ctx context.Context, path, id string) (json.RawMessage, bool, error) {
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, false, err
	}
	defer db.Close()
	return (&SQLiteStore{db: db}).LoadManifest(ctx, id)
}

func (s *SQLiteStore) LoadQueue(ctx context.Context, id string) (json.RawMessage, bool, error) {
	var queue []byte
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(queue, checkpoint_queue) FROM sessions WHERE session_id = ?`, id).Scan(&queue)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	return raw(queue), err == nil, err
}

func (s *SQLiteStore) LoadEventJournal(ctx context.Context, id string) (json.RawMessage, bool, error) {
	var journal []byte
	err := s.db.QueryRowContext(ctx, `SELECT event_journal FROM sessions WHERE session_id = ?`, id).Scan(&journal)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	return raw(journal), err == nil, err
}

func (s *SQLiteStore) AppendEventJournal(ctx context.Context, id string, batch []byte) error {
	if len(batch) == 0 {
		return nil
	}
	return s.withBusyRetry(ctx, func() error {
		result, err := s.db.ExecContext(ctx,
			`UPDATE sessions SET event_journal = CAST(COALESCE(event_journal, X'') AS TEXT) || ? WHERE session_id = ?`,
			batch, id)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("session %q not found for journal append", id)
		}
		return nil
	})
}

func (s *SQLiteStore) RotateEventJournal(ctx context.Context, id string) error {
	return s.withBusyRetry(ctx, func() error {
		_, err := s.db.ExecContext(ctx, `UPDATE sessions SET event_journal = NULL WHERE session_id = ?`, id)
		return err
	})
}

func (s *SQLiteStore) SaveManifest(ctx context.Context, id string, manifest json.RawMessage) error {
	return s.updateColumn(ctx, id, `manifest = ?`, []byte(manifest))
}

func (s *SQLiteStore) SaveTimeline(ctx context.Context, id string, timeline json.RawMessage) error {
	return s.updateColumn(ctx, id, `timeline = ?`, nullableBytes(timeline))
}

func (s *SQLiteStore) SaveTurns(ctx context.Context, id string, turns json.RawMessage) error {
	return s.updateColumn(ctx, id, `turns = ?`, nullableBytes(turns))
}

func (s *SQLiteStore) SaveQueue(ctx context.Context, id string, queue json.RawMessage) error {
	return s.updateColumn(ctx, id, `queue = ?`, nullableBytes(queue))
}

// updateColumn backs the single-column writes. Each is retried on SQLite
// contention so a column update behaves like Save instead of failing on the
// first overlap with another connection.
func (s *SQLiteStore) updateColumn(ctx context.Context, id, assignment string, value any) error {
	return s.withBusyRetry(ctx, func() error {
		result, err := s.db.ExecContext(ctx, `UPDATE sessions SET `+assignment+` WHERE session_id = ?`, value, id)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("session %q not found for update", id)
		}
		return nil
	})
}

// LoadGraph selects only the session graph. Graph updates happen independently
// of the conversation snapshot and must not require reading multi-megabyte
// state and timeline columns.
func (s *SQLiteStore) LoadGraph(ctx context.Context, id string) (json.RawMessage, bool, error) {
	var graph []byte
	err := s.db.QueryRowContext(ctx, `SELECT graph FROM sessions WHERE session_id = ?`, id).Scan(&graph)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	return raw(graph), err == nil, err
}

// SaveGraph replaces only the graph column while preserving the rest of the
// current row.
func (s *SQLiteStore) SaveGraph(ctx context.Context, id string, graph json.RawMessage) error {
	return s.updateColumn(ctx, id, `graph = ?`, nullableBytes(graph))
}

func (s *SQLiteStore) Load(ctx context.Context, id string) (SessionData, bool, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT session_id, manifest, state, timeline, turns, queue, event_journal, graph,
       checkpoint_id, checkpoint_pointer, checkpoint_manifest, checkpoint_state,
       checkpoint_timeline, checkpoint_turns, checkpoint_queue
FROM sessions WHERE session_id = ?`, id)
	var data SessionData
	var checkpointID sql.NullString
	var manifest, state, timeline, turns, queue, eventJournal, graph []byte
	var cpPointer, cpManifest, cpState, cpTimeline, cpTurns, cpQueue []byte
	err := row.Scan(
		&data.SessionID,
		&manifest,
		&state,
		&timeline,
		&turns,
		&queue,
		&eventJournal,
		&graph,
		&checkpointID,
		&cpPointer,
		&cpManifest,
		&cpState,
		&cpTimeline,
		&cpTurns,
		&cpQueue,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return SessionData{}, false, nil
		}
		return SessionData{}, false, err
	}
	data.Manifest = raw(manifest)
	data.State = raw(state)
	data.Timeline = raw(timeline)
	data.Turns = raw(turns)
	data.Queue = raw(queue)
	data.EventJournal = raw(eventJournal)
	data.Graph = raw(graph)
	if checkpointID.Valid || len(cpPointer) > 0 {
		data.Checkpoint = &CheckpointData{
			ID:       checkpointID.String,
			Pointer:  raw(cpPointer),
			Manifest: raw(cpManifest),
			State:    raw(cpState),
			Timeline: raw(cpTimeline),
			Turns:    raw(cpTurns),
			Queue:    raw(cpQueue),
		}
	}
	return data, true, nil
}

// SaveRawTestFixture stores malformed row data for tests. Production callers
// use Save, which validates required blobs before writing.
func (s *SQLiteStore) SaveRawTestFixture(ctx context.Context, id string, manifest, state []byte) error {
	if len(manifest) == 0 {
		manifest = []byte("{}")
	}
	if len(state) == 0 {
		state = []byte("{}")
	}
	return s.withBusyRetry(ctx, func() error {
		_, err := s.db.ExecContext(ctx, `INSERT INTO sessions(session_id,manifest,state) VALUES(?,?,?)
ON CONFLICT(session_id) DO UPDATE SET manifest=excluded.manifest,state=excluded.state`, id, manifest, state)
		return err
	})
}

func (s *SQLiteStore) Save(ctx context.Context, data SessionData) error {
	if strings.TrimSpace(data.SessionID) == "" {
		return fmt.Errorf("missing session id")
	}
	if len(data.Manifest) == 0 || len(data.State) == 0 {
		return fmt.Errorf("missing required manifest/state")
	}
	// The whole transaction is retried, not a single statement: SQLite can
	// report contention on BEGIN or COMMIT, and a partially executed
	// transaction must be replayed from the start.
	return s.withBusyRetry(ctx, func() error {
		return s.saveRow(ctx, data)
	})
}

func (s *SQLiteStore) saveRow(ctx context.Context, data SessionData) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var checkpointID *string
	var cpPointer, cpManifest, cpState, cpTimeline, cpTurns, cpQueue []byte
	if data.Checkpoint != nil {
		checkpointID = nullableString(data.Checkpoint.ID)
		cpPointer = nullableBytes(data.Checkpoint.Pointer)
		cpManifest = nullableBytes(data.Checkpoint.Manifest)
		cpState = nullableBytes(data.Checkpoint.State)
		cpTimeline = nullableBytes(data.Checkpoint.Timeline)
		cpTurns = nullableBytes(data.Checkpoint.Turns)
		cpQueue = nullableBytes(data.Checkpoint.Queue)
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO sessions (
  session_id, manifest, state, timeline, turns, queue, event_journal, graph,
  checkpoint_id, checkpoint_pointer, checkpoint_manifest, checkpoint_state,
  checkpoint_timeline, checkpoint_turns, checkpoint_queue
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET
  manifest = excluded.manifest,
  state = excluded.state,
  timeline = excluded.timeline,
  turns = excluded.turns,
  queue = excluded.queue,
  event_journal = excluded.event_journal,
  graph = excluded.graph,
  checkpoint_id = excluded.checkpoint_id,
  checkpoint_pointer = excluded.checkpoint_pointer,
  checkpoint_manifest = excluded.checkpoint_manifest,
  checkpoint_state = excluded.checkpoint_state,
  checkpoint_timeline = excluded.checkpoint_timeline,
  checkpoint_turns = excluded.checkpoint_turns,
  checkpoint_queue = excluded.checkpoint_queue`,
		data.SessionID,
		[]byte(data.Manifest),
		[]byte(data.State),
		nullableBytes(data.Timeline),
		nullableBytes(data.Turns),
		nullableBytes(data.Queue),
		nullableBytes(data.EventJournal),
		nullableBytes(data.Graph),
		checkpointID,
		cpPointer,
		cpManifest,
		cpState,
		cpTimeline,
		cpTurns,
		cpQueue,
	)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// Ensure materializes a new session row without overwriting a row another
// writer may already have populated.
func (s *SQLiteStore) Ensure(ctx context.Context, data SessionData) error {
	if strings.TrimSpace(data.SessionID) == "" {
		return fmt.Errorf("missing session id")
	}
	if len(data.Manifest) == 0 || len(data.State) == 0 {
		return fmt.Errorf("missing required manifest/state")
	}
	// The whole transaction is retried, not a single statement: SQLite can
	// report contention on BEGIN or COMMIT, and a partially executed
	// transaction must be replayed from the start.
	return s.withBusyRetry(ctx, func() error {
		return s.ensureRow(ctx, data)
	})
}

func (s *SQLiteStore) ensureRow(ctx context.Context, data SessionData) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var checkpointID *string
	var cpPointer, cpManifest, cpState, cpTimeline, cpTurns, cpQueue []byte
	if data.Checkpoint != nil {
		checkpointID = nullableString(data.Checkpoint.ID)
		cpPointer = nullableBytes(data.Checkpoint.Pointer)
		cpManifest = nullableBytes(data.Checkpoint.Manifest)
		cpState = nullableBytes(data.Checkpoint.State)
		cpTimeline = nullableBytes(data.Checkpoint.Timeline)
		cpTurns = nullableBytes(data.Checkpoint.Turns)
		cpQueue = nullableBytes(data.Checkpoint.Queue)
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO sessions (
  session_id, manifest, state, timeline, turns, queue, event_journal, graph,
  checkpoint_id, checkpoint_pointer, checkpoint_manifest, checkpoint_state,
  checkpoint_timeline, checkpoint_turns, checkpoint_queue
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(session_id) DO NOTHING`,
		data.SessionID,
		[]byte(data.Manifest),
		[]byte(data.State),
		nullableBytes(data.Timeline),
		nullableBytes(data.Turns),
		nullableBytes(data.Queue),
		nullableBytes(data.EventJournal),
		nullableBytes(data.Graph),
		checkpointID,
		cpPointer,
		cpManifest,
		cpState,
		cpTimeline,
		cpTurns,
		cpQueue,
	)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLiteStore) List(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT session_id FROM sessions ORDER BY session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Strings(ids)
	return ids, nil
}

func (s *SQLiteStore) Delete(ctx context.Context, id string) error {
	return s.withBusyRetry(ctx, func() error {
		_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE session_id = ?`, id)
		return err
	})
}

func (s *SQLiteStore) Diagnostics(ctx context.Context) Diagnostics {
	diag := Diagnostics{Backend: string(BackendSQLite), SQLitePath: s.path}
	if err := s.db.PingContext(ctx); err != nil {
		diag.Error = err.Error()
		return diag
	}
	row := s.db.QueryRowContext(ctx, `SELECT value FROM schema_meta WHERE key = 'version'`)
	if err := row.Scan(&diag.SchemaVersion); err != nil {
		diag.Error = err.Error()
		return diag
	}
	diag.Healthy = true
	return diag
}

func (s *SQLiteStore) init(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS schema_meta (
			key TEXT PRIMARY KEY,
			value INTEGER NOT NULL
		)`,
		`INSERT INTO schema_meta(key, value) VALUES ('version', 1)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		`CREATE TABLE IF NOT EXISTS sessions (
			session_id TEXT PRIMARY KEY,
			manifest BLOB NOT NULL,
			state BLOB NOT NULL,
			timeline BLOB,
			turns BLOB,
			queue BLOB,
			event_journal BLOB,
			graph BLOB,
			checkpoint_id TEXT,
			checkpoint_pointer BLOB,
			checkpoint_manifest BLOB,
			checkpoint_state BLOB,
			checkpoint_timeline BLOB,
			checkpoint_turns BLOB,
			checkpoint_queue BLOB
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func raw(data []byte) []byte {
	if len(data) == 0 {
		return nil
	}
	return data
}

func nullableBytes(data []byte) []byte {
	if len(data) == 0 {
		return nil
	}
	return data
}

func nullableString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
