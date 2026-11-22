//go:build gmem_probe

package backend

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/tim5wang/gmem/extract"
	gmem "github.com/tim5wang/gmem/memory"
	"github.com/tim5wang/gmem/ops"
	"github.com/tim5wang/gmem/recall"
	"github.com/tim5wang/gmem/sqlite"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

// GmemProbe is an isolated adapter for the G01 feasibility test.
type GmemProbe struct {
	db        *sqlite.DB
	service   *gmem.Service
	owner     memory.Owner
	scope     store.Scope
	namespace string
}

// OpenGmemProbe uses the authenticated GoDex owner and, for desktop memory,
// verifies access to the desktop before opening its database.
func (s *Service) OpenGmemProbe(ctx context.Context, dir, desktopID string, model extract.LLMClient) (*GmemProbe, error) {
	owner, ok := memory.OwnerFromContext(ctx)
	if !ok {
		return nil, workcontext.ErrNotFound
	}
	scope := store.ScopeUser
	if desktopID != "" {
		contexts, err := s.WorkContexts()
		if err != nil {
			return nil, err
		}
		if _, err := contexts.PromptState(ctx, workcontext.Scope{TenantID: owner.TenantID, OwnerID: owner.UserID}, desktopID); err != nil {
			return nil, err
		}
		scope = store.ScopeProject
	}
	if dir == "" {
		return nil, errors.New("gmem probe requires a separate database directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	partition, _ := json.Marshal([3]string{owner.TenantID, owner.UserID, desktopID})
	key := fmt.Sprintf("%x", sha256.Sum256(partition))
	db, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(dir, key+".sqlite")})
	if err != nil {
		return nil, err
	}
	ports := db.Ports()
	runner, err := ops.NewRunner(ports, db.OpsBackend())
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	cfg := gmem.Config{Ports: ports, Recaller: recall.New(ports, recall.Config{}, nil), Maintainer: ops.NewMaintainer(runner), History: db.OpsBackend()}
	if model != nil {
		cfg.Extractor = extract.NewLLMExtractor(model, ports, extract.Config{})
	}
	service, err := gmem.New(cfg)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return &GmemProbe{db: db, service: service, owner: owner, scope: scope, namespace: "godex:" + key}, nil
}

func (p *GmemProbe) Close() error { return p.db.Close() }

// Remember maps a GoDex memory type to gmem. An empty type exercises raw
// episode ingestion through the injected model.
func (p *GmemProbe) Remember(ctx context.Context, typ memory.Type, content string, at time.Time) (gmem.RememberResult, error) {
	if owner, ok := memory.OwnerFromContext(ctx); !ok || owner != p.owner {
		return gmem.RememberResult{}, workcontext.ErrNotFound
	}
	var kind store.MemoryKind
	switch typ {
	case memory.TypeIdentity, memory.TypeUser, memory.TypeWorkFact:
		kind = store.KindSemantic
	case memory.TypeWorkflow, memory.TypeWarning, memory.TypeWorkMethod:
		kind = store.KindProcedural
	case memory.TypeProject:
		kind = store.KindEpisodic
	case "":
	default:
		return gmem.RememberResult{}, fmt.Errorf("unsupported memory type %q", typ)
	}
	if at.IsZero() || at.Unix() == 0 {
		return gmem.RememberResult{}, errors.New("gmem probe requires a fixed memory timestamp")
	}
	return p.service.Remember(ctx, gmem.RememberRequest{
		Content: content, Kind: kind, Scope: p.scope, Namespace: p.namespace, Role: "user", At: at.Unix(),
	})
}

func (p *GmemProbe) Recall(ctx context.Context, query string, at *int64) (recall.RecallResult, error) {
	if owner, ok := memory.OwnerFromContext(ctx); !ok || owner != p.owner {
		return recall.RecallResult{}, workcontext.ErrNotFound
	}
	// The pinned facade's default recall can return invalidated records.
	// Explicit as-of uses the validity filters. Its full partition read
	// is acceptable for the disposable probe and needs a production gate.
	if at == nil {
		now := time.Now().Unix()
		at = &now
	}
	return p.service.Recall(ctx, gmem.RecallRequest{Scope: p.scope, Query: query, AsOf: at, NoTouching: true})
}
