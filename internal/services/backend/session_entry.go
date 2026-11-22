package backend

import (
	"context"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/services/noderegistry"
)

// OpenSessionRef reopens a named session without resolving or creating a
// locator alias. The caller must still have access to the session's owner.
func (s *Service) OpenSessionRef(ctx context.Context, ref SessionRef) (*OpenedSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ref.OwnerNodeID == "" || ref.SessionID == "" || ref.SessionID == "." ||
		ref.SessionID == ".." || strings.ContainsAny(ref.SessionID, "/\\:\x00") {
		return nil, newSessionNotFoundError(ref.SessionID)
	}
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	return s.openResolvedSession(ctx, ref, SessionLocator{})
}

// localSessionNodeID assigns legacy sessions to their current host when they
// are first opened. Existing manifests take precedence over current config.
// The caller holds the same config lock as session loading.
func (s *Service) localSessionNodeID() string {
	if s.cfg == nil {
		return ""
	}
	if configured := strings.TrimSpace(s.cfg.Control.NodeID); configured != "" {
		return configured
	}
	stateDir := strings.TrimSpace(s.cfg.StateDir)
	if stateDir == "" {
		return ""
	}
	s.sessionNodeOnce.Do(func() {
		id, err := noderegistry.EnsureNodeID(stateDir, "")
		if err != nil {
			logger.Warnf("resolve session owner node: %v", err)
			return
		}
		s.sessionNodeID = id
	})
	return s.sessionNodeID
}

func (s *Service) bindSessionOwner(session *sessionState, manifest *SessionManifest, requiredNodeID string, owners []memory.Owner) error {
	if requiredNodeID != "" && manifest == nil {
		return newSessionNotFoundError(session.id)
	}
	owner, err := resolveSessionMemoryOwner(session.id, manifest, owners)
	if err != nil {
		return err
	}
	session.memoryOwner = owner
	if manifest != nil {
		session.ownerNodeID = strings.TrimSpace(manifest.OwnerNodeID)
	}
	if session.ownerNodeID == "" {
		session.ownerNodeID = s.localSessionNodeID()
	}
	if requiredNodeID != "" && requiredNodeID != session.ownerNodeID {
		return newSessionNotFoundError(session.id)
	}
	return nil
}

func (session *sessionState) sessionRef() *SessionRef {
	if session.ownerNodeID == "" {
		return nil
	}
	return &SessionRef{OwnerNodeID: session.ownerNodeID, SessionID: session.id}
}

func (session *sessionState) matchesSessionRef(ref SessionRef) bool {
	return session.id == ref.SessionID && (ref.OwnerNodeID == "" || session.ownerNodeID == ref.OwnerNodeID)
}

func (s *Service) requireSessionRef(ctx context.Context, ref SessionRef) (*sessionState, error) {
	session, err := s.requireSessionFor(ctx, ref.SessionID)
	if err != nil {
		return nil, err
	}
	if !session.matchesSessionRef(ref) {
		return nil, newSessionNotFoundError(ref.SessionID)
	}
	return session, nil
}

type TurnEntrypoint string

const (
	TurnEntrypointHTTP TurnEntrypoint = "http"
	TurnEntrypointTUI  TurnEntrypoint = "tui"
)

// TurnOptions is set by a trusted application adapter. Entrypoint is
// independent of the session locator and the envelope's presentation fields.
type TurnOptions struct {
	Entrypoint          TurnEntrypoint
	QueueMode           QueueMode
	AllowTemplateDrafts bool
}

type templateDraftAuthorityKey struct{}

// SubmitTurn is the shared asynchronous turn entry point for HTTP and TUI.
// On older routes the transport already selects the node, so only the
// canonical session ID is needed. An explicit owner node must match.
func (s *Service) SubmitTurn(ctx context.Context, ref SessionRef, envelope message.Envelope, opts TurnOptions) (*SubmitResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	session, err := s.requireSessionRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	switch opts.Entrypoint {
	case TurnEntrypointHTTP:
		// HTTP supports the two interactive API surfaces. Agent, automation,
		// and device channels set their own source and use their own adapters.
		if envelope.Source != message.SourceWeb {
			envelope.Source = message.SourceGateway
		}
	case TurnEntrypointTUI:
		envelope.Source = message.SourceCLI
	default:
		return nil, fmt.Errorf("unsupported turn entrypoint %q", opts.Entrypoint)
	}
	actor, authenticated := memory.OwnerFromContext(ctx)
	if !authenticated {
		actor = memory.Owner{UserID: "local-operator"}
	}
	envelope.Metadata = cloneStringMap(envelope.Metadata)
	if envelope.Metadata == nil {
		envelope.Metadata = map[string]string{}
	}
	envelope.Metadata["entrypoint"] = string(opts.Entrypoint)
	envelope.Metadata["actor_user_id"] = actor.UserID
	envelope.Metadata["actor_tenant_id"] = actor.TenantID
	// Operator authority only travels with the immediately accepted turn.
	runContext := conversation.CarryGatewayRelayAuth(ctx, context.Background())
	if opts.AllowTemplateDrafts || opts.Entrypoint == TurnEntrypointTUI {
		runContext = context.WithValue(runContext, templateDraftAuthorityKey{}, true)
	}
	return s.submitAsync(runContext, session, envelope, opts.QueueMode)
}
