package backend

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/services/sessionrepair"
	"github.com/tim5wang/godex/internal/sessionstore"
)

// sessionStorePath resolves the database file a config points at. It is the
// single place the default path is decided, so comparing "same store or not"
// cannot drift from where the store is actually opened.
func sessionStorePath(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	if path := strings.TrimSpace(cfg.Storage.SQLitePath); path != "" {
		return path
	}
	return filepath.Join(cfg.StateDir, "session-store.sqlite")
}

func newSessionStore(cfg *config.Config) (sessionstore.Store, error) {
	if cfg == nil {
		return nil, fmt.Errorf("missing config")
	}
	return sessionstore.NewSQLiteStore(sessionStorePath(cfg))
}

// sameFile reports whether two paths name the same database file, tolerating
// relative vs absolute spellings of the same location.
func sameFile(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	leftAbs, leftErr := filepath.Abs(left)
	rightAbs, rightErr := filepath.Abs(right)
	if leftErr != nil || rightErr != nil {
		return left == right
	}
	return leftAbs == rightAbs
}

func (s *Service) sqliteSessionStore() sessionstore.Store {
	if s == nil || s.store == nil || s.cfg == nil {
		return nil
	}
	return s.store
}

func (s *Service) sqliteSessionStoreError() error {
	if s == nil || s.cfg == nil {
		return nil
	}
	if s.storeErr != nil {
		return s.storeErr
	}
	if s.store == nil {
		return fmt.Errorf("sqlite session store unavailable")
	}
	return nil
}

func (s *Service) SessionStoreDiagnostics(ctx context.Context) sessionstore.Diagnostics {
	if s == nil {
		return sessionstore.Diagnostics{Healthy: false, Error: "session store unavailable"}
	}
	if s.storeErr != nil {
		backend := ""
		sqlitePath := ""
		if s.cfg != nil {
			backend = "sqlite"
			sqlitePath = strings.TrimSpace(s.cfg.Storage.SQLitePath)
			if sqlitePath == "" {
				sqlitePath = filepath.Join(s.cfg.StateDir, "session-store.sqlite")
			}
		}
		return sessionstore.Diagnostics{Backend: backend, SQLitePath: sqlitePath, Healthy: false, Error: s.storeErr.Error()}
	}
	if s.store == nil {
		return sessionstore.Diagnostics{Healthy: false, Error: "session store unavailable"}
	}
	return s.store.Diagnostics(ctx)
}

func (s *Service) ExportSessionToStore(ctx context.Context, sessionID string, dst sessionstore.Store) error {
	if s == nil || s.store == nil {
		return fmt.Errorf("session store unavailable")
	}
	if s.storeErr != nil {
		return s.storeErr
	}
	return sessionstore.CopySession(ctx, dst, s.store, sessionID)
}

func (s *Service) ImportSessionFromStore(ctx context.Context, sessionID string, src sessionstore.Store) error {
	if s == nil || s.store == nil {
		return fmt.Errorf("session store unavailable")
	}
	if s.storeErr != nil {
		return s.storeErr
	}
	if err := sessionstore.CopySession(ctx, s.store, src, sessionID); err != nil {
		return err
	}
	if s.cfg != nil {
		return sessionstore.CopySession(ctx, sessionstore.NewJSONStore(s.cfg.SessionsDir), s.store, sessionID)
	}
	return nil
}

func (s *Service) DiagnoseSessions(ctx context.Context, req sessionrepair.Request) (sessionrepair.Report, error) {
	if req.SessionsDir == "" && singleSessionRequest(req) {
		sessions, err := s.sqliteRepairInputs(ctx, req.SessionID)
		if err != nil {
			return sessionrepair.Report{}, err
		}
		req.Sessions = sessions
		req.SessionsDir = filepath.Join(s.cfg.StateDir, "session-repair")
	}
	if strings.TrimSpace(req.SessionsDir) == "" && s != nil && s.cfg != nil {
		req.SessionsDir = s.cfg.SessionsDir
	}
	req.DryRun = true
	if req.Now.IsZero() && s != nil {
		req.Now = s.now()
	}
	return sessionrepair.Diagnose(req)
}

func (s *Service) RepairSessions(ctx context.Context, req sessionrepair.Request) (sessionrepair.Report, error) {
	if req.SessionsDir == "" && singleSessionRequest(req) {
		sessions, err := s.sqliteRepairInputs(ctx, req.SessionID)
		if err != nil {
			return sessionrepair.Report{}, err
		}
		req.Sessions = sessions
		req.SessionsDir = filepath.Join(s.cfg.StateDir, "session-repair")
	}
	if strings.TrimSpace(req.SessionsDir) == "" && s != nil && s.cfg != nil {
		req.SessionsDir = s.cfg.SessionsDir
	}
	if req.Now.IsZero() && s != nil {
		req.Now = s.now()
	}
	return sessionrepair.Repair(req)
}

func singleSessionRequest(req sessionrepair.Request) bool {
	return strings.TrimSpace(req.SessionID) != "" && len(req.Sessions) == 0 && strings.TrimSpace(req.SessionsDir) == ""
}

func (s *Service) sqliteRepairInputs(ctx context.Context, sessionID string) ([]sessionrepair.SessionInput, error) {
	data, exists, err := s.readSessionStoreData(ctx, sessionID)
	if err != nil || !exists {
		return nil, err
	}
	return []sessionrepair.SessionInput{{
		SessionID: sessionID,
		Manifest:  data.Manifest,
		State:     data.State,
		Turns:     data.Turns,
		Queue:     data.Queue,
		Timeline:  data.Timeline,
	}}, nil
}
