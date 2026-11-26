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

func newSessionStore(cfg *config.Config) (sessionstore.Store, error) {
	if cfg == nil {
		return nil, fmt.Errorf("missing config")
	}
	backend := strings.ToLower(strings.TrimSpace(cfg.Storage.SessionBackend))
	if backend == "sqlite" {
		path := strings.TrimSpace(cfg.Storage.SQLitePath)
		if path == "" {
			path = filepath.Join(cfg.StateDir, "session-store.sqlite")
		}
		return sessionstore.NewSQLiteStore(path)
	}
	return sessionstore.NewJSONStore(cfg.SessionsDir), nil
}

func (s *Service) sqliteSessionStore() sessionstore.Store {
	if s == nil || s.store == nil || s.cfg == nil {
		return nil
	}
	if strings.ToLower(strings.TrimSpace(s.cfg.Storage.SessionBackend)) != "sqlite" {
		return nil
	}
	return s.store
}

func (s *Service) sqliteSessionStoreError() error {
	if s == nil || s.cfg == nil || strings.ToLower(strings.TrimSpace(s.cfg.Storage.SessionBackend)) != "sqlite" {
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
			backend = strings.ToLower(strings.TrimSpace(s.cfg.Storage.SessionBackend))
			sqlitePath = strings.TrimSpace(s.cfg.Storage.SQLitePath)
			if backend == "sqlite" && sqlitePath == "" {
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
	_ = ctx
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
	_ = ctx
	if strings.TrimSpace(req.SessionsDir) == "" && s != nil && s.cfg != nil {
		req.SessionsDir = s.cfg.SessionsDir
	}
	if req.Now.IsZero() && s != nil {
		req.Now = s.now()
	}
	return sessionrepair.Repair(req)
}
