package backend

import (
	"context"

	pkgregistry "github.com/tim5wang/godex/internal/core/packages"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/security"
	"github.com/tim5wang/godex/internal/services/packagequality"
	"github.com/tim5wang/godex/internal/services/securityaudit"
	"github.com/tim5wang/godex/internal/tools"
)

const architectureAuditCategory = securityaudit.ArchitectureCategory

func (s *Service) securityAuditStore() securityaudit.Store {
	return securityaudit.New(s.cfg.StateDir, s.now)
}

func (s *Service) SecuritySummary(ctx context.Context) (security.CIKSummary, error) {
	recent, _ := s.SecurityAudit(ctx, 10)
	return securityaudit.Summary(s.cfg, recent, s.now())
}

func (s *Service) SecurityAudit(ctx context.Context, limit int) ([]security.SecurityEvent, error) {
	return s.securityAuditStore().Read(ctx, limit)
}

func (s *Service) appendSecurityEvent(event security.SecurityEvent) {
	if s == nil || s.cfg == nil {
		return
	}
	s.securityAuditStore().Append(event)
}

func (s *Service) appendPermissionAuditEvent(action, severity, sessionID string, resolution tools.PermissionResolution) {
	if s == nil {
		return
	}
	s.appendSecurityEvent(securityaudit.PermissionEvent(action, severity, sessionID, resolution))
}

func (s *Service) AppendSecurityEvent(event security.SecurityEvent) {
	s.appendSecurityEvent(event)
}

func (s *Service) packageToolHealth() (pkgregistry.ToolHealthSummary, error) {
	sessions, err := s.ListSessions(context.Background(), SessionListFilter{})
	if err != nil {
		return pkgregistry.ToolHealthSummary{}, err
	}
	if len(sessions) > 30 {
		sessions = sessions[:30]
	}
	timelines := make([][]events.Event, 0, len(sessions))
	for _, session := range sessions {
		timelines = append(timelines, s.readSessionTimeline(session.SessionID))
	}
	return packagequality.ToolHealth(len(sessions), timelines), nil
}

func knownToolBundles() []string {
	return append([]string{}, packagequality.KnownBundles...)
}
