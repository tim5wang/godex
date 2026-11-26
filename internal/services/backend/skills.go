package backend

import (
	"context"
	"github.com/tim5wang/godex/internal/core/skill"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/tools"
)

func (s *Service) ListSessionSkills(ctx context.Context, sessionID string) ([]skill.CatalogEntry, error) {
	_ = ctx
	session, err := s.requireSession(sessionID)
	if err != nil {
		return nil, err
	}
	return session.agent.ListSkills()
}

// ListGlobalSkillCatalog returns installed/discoverable skill metadata
// independent of any session. Skills install globally, so the same catalog
// backs every session; this is used by session-creation UI to let the user
// pick which installed skills a new session should start with.
func (s *Service) ListGlobalSkillCatalog(ctx context.Context) ([]skill.CatalogEntry, error) {
	_ = ctx
	if s.cfg == nil {
		return nil, nil
	}
	return skill.NewLoader(s.cfg.SkillsDir).Catalog(s.cfg.WorkspaceDir)
}

// ListSessionSkillSources returns curated install sources for the session workspace.
func (s *Service) ListSessionSkillSources(ctx context.Context, sessionID string) ([]tools.SkillSourceEntry, error) {
	_ = ctx
	session, err := s.requireSession(sessionID)
	if err != nil {
		return nil, err
	}
	return session.agent.ListSkillSources()
}

// SearchSessionSkillSources returns curated install sources plus search-backed marketplace results.
func (s *Service) SearchSessionSkillSources(ctx context.Context, sessionID, query string) ([]tools.SkillSourceEntry, error) {
	_ = ctx
	session, err := s.requireSession(sessionID)
	if err != nil {
		return nil, err
	}
	return session.agent.SearchSkillSources(query)
}

// ListTrendingSessionSkillSources returns popular skills.sh entries for the session workspace.
func (s *Service) ListTrendingSessionSkillSources(ctx context.Context, sessionID string) ([]tools.SkillSourceEntry, error) {
	_ = ctx
	if _, err := s.requireSession(sessionID); err != nil {
		return nil, err
	}
	items, err := skill.TrendingSourceCatalog(s.cfg.WorkspaceDir, s.cfg.SkillsDir)
	if err != nil {
		return nil, err
	}
	result := make([]tools.SkillSourceEntry, 0, len(items))
	for _, item := range items {
		result = append(result, skillSourceEntry(&item))
	}
	return result, nil
}

func skillSourceEntry(item *skill.SourceEntry) tools.SkillSourceEntry {
	out := tools.SkillSourceEntry{
		ID: item.ID, Name: item.Name, Summary: item.Summary, Source: item.Source,
		SkillName: item.SkillName, Version: item.Version, Trust: item.Trust, Origin: item.Origin,
		Installs: item.Installs, InstallSupported: item.InstallSupported,
		InstallSource: item.InstallSource, InstallName: item.InstallName,
		InstallReason: item.InstallReason, Installed: item.Installed, InstalledPath: item.InstalledPath,
	}
	out.Tags = append([]string{}, item.Tags...)
	out.Categories = append([]string{}, item.Categories...)
	out.Warnings = append([]string{}, item.Warnings...)
	if item.InstallMemory != nil {
		cloned := *item.InstallMemory
		cloned.Categories = append([]string{}, item.InstallMemory.Categories...)
		out.InstallMemory = &cloned
	}
	return out
}

// GetSessionSkill returns one discoverable skill's lightweight metadata.
func (s *Service) GetSessionSkill(ctx context.Context, sessionID, name string) (skill.CatalogEntry, error) {
	_ = ctx
	session, err := s.requireSession(sessionID)
	if err != nil {
		return skill.CatalogEntry{}, err
	}
	return session.agent.GetSkill(name)
}

// ActiveSessionSkills returns the currently active skills for a session.
func (s *Service) ActiveSessionSkills(ctx context.Context, sessionID string) ([]tools.SkillActivation, error) {
	_ = ctx
	session, err := s.requireSession(sessionID)
	if err != nil {
		return nil, err
	}
	return session.agent.ActiveSkills()
}

// InstallSessionSkill installs a new skill source into the session workspace skills directory.
func (s *Service) InstallSessionSkill(ctx context.Context, sessionID, source, name string) (tools.SkillInstallResult, error) {
	var result tools.SkillInstallResult
	_, err := s.mutateSessionSkill(ctx, sessionID, false, func(session *sessionState) (events.SkillPayload, error) {
		var err error
		result, err = session.agent.InstallSkillContext(ctx, source, name)
		return events.SkillPayload{
			Action:             "installed",
			ID:                 result.ID,
			Name:               result.Name,
			Source:             result.Source,
			Sections:           append([]string{}, result.Sections...),
			RecommendedBundles: append([]string{}, result.RecommendedBundles...),
		}, err
	})
	return result, err
}

// NormalizeSessionSkill explicitly runs LLM-backed normalization for one installed skill.
func (s *Service) NormalizeSessionSkill(ctx context.Context, sessionID, name string) (skill.CatalogEntry, error) {
	var item skill.CatalogEntry
	_, err := s.mutateSessionSkill(ctx, sessionID, false, func(session *sessionState) (events.SkillPayload, error) {
		var err error
		item, err = session.agent.NormalizeSkill(ctx, name)
		return events.SkillPayload{
			Action:             "normalized",
			ID:                 item.ID,
			Name:               item.Name,
			Sections:           append([]string{}, item.Sections...),
			RecommendedBundles: append([]string{}, item.RecommendedBundles...),
		}, err
	})
	return item, err
}

// RemoveSessionSkill deletes an installed skill source and persists the updated active stack.
func (s *Service) RemoveSessionSkill(ctx context.Context, sessionID, name string) (tools.SkillRemoveResult, error) {
	var result tools.SkillRemoveResult
	_, err := s.mutateSessionSkill(ctx, sessionID, true, func(session *sessionState) (events.SkillPayload, error) {
		var err error
		result, err = session.agent.RemoveSkill(name)
		return events.SkillPayload{
			Action: "removed",
			ID:     result.ID,
			Name:   result.Name,
		}, err
	})
	return result, err
}

// ActivateSessionSkill loads a skill core into the session and persists the updated state.
func (s *Service) ActivateSessionSkill(ctx context.Context, sessionID, name string) (tools.SkillActivation, error) {
	var result tools.SkillActivation
	_, err := s.mutateSessionSkill(ctx, sessionID, true, func(session *sessionState) (events.SkillPayload, error) {
		var err error
		result, err = session.agent.ActivateSkill(name)
		return events.SkillPayload{
			Action:             "activated",
			ID:                 result.ID,
			Name:               result.Name,
			Sections:           append([]string{}, result.LoadedSections...),
			RecommendedBundles: append([]string{}, result.RecommendedBundles...),
		}, err
	})
	return result, err
}

// ExpandSessionSkill loads additional skill sections into the session and persists the updated state.
func (s *Service) ExpandSessionSkill(ctx context.Context, sessionID, name string, sections []string) (tools.SkillExpansion, error) {
	var result tools.SkillExpansion
	_, err := s.mutateSessionSkill(ctx, sessionID, true, func(session *sessionState) (events.SkillPayload, error) {
		var err error
		result, err = session.agent.ExpandSkill(name, sections)
		return events.SkillPayload{
			Action:             "expanded",
			ID:                 result.ID,
			Name:               result.Name,
			Sections:           append([]string{}, result.ExpandedSections...),
			RecommendedBundles: append([]string{}, result.RecommendedBundles...),
		}, err
	})
	return result, err
}

// UnloadSessionSkill removes an active skill from the session and persists the updated state.
func (s *Service) UnloadSessionSkill(ctx context.Context, sessionID, name string) (tools.SkillActivation, error) {
	var result tools.SkillActivation
	_, err := s.mutateSessionSkill(ctx, sessionID, true, func(session *sessionState) (events.SkillPayload, error) {
		var err error
		result, err = session.agent.UnloadSkill(name)
		return events.SkillPayload{
			Action:             "unloaded",
			ID:                 result.ID,
			Name:               result.Name,
			Sections:           append([]string{}, result.LoadedSections...),
			RecommendedBundles: append([]string{}, result.RecommendedBundles...),
		}, err
	})
	return result, err
}

// mutateSessionSkill owns the session gate, optional persistence, audit event
// and snapshot refresh shared by all mutable Skill operations. Mutations run
// under the gate. Events are emitted only after the gate is released, matching
// the turn runtime's event ordering.
func (s *Service) mutateSessionSkill(
	ctx context.Context,
	sessionID string,
	persist bool,
	mutate func(*sessionState) (events.SkillPayload, error),
) (events.SkillPayload, error) {
	session, err := s.requireSession(sessionID)
	if err != nil {
		return events.SkillPayload{}, err
	}
	release, err := session.acquire(ctx)
	if err != nil {
		return events.SkillPayload{}, err
	}
	released := false
	defer func() {
		if !released {
			release()
		}
	}()

	payload, err := mutate(session)
	updatedAt := s.now()
	var persistErr error
	if persist {
		persistErr = s.persistSession(session, updatedAt)
	}
	release()
	released = true
	if persistErr != nil && err == nil {
		err = persistErr
	}
	if err != nil {
		return payload, err
	}
	session.events.Emit(events.Event{
		SessionID: session.id,
		Type:      events.EventSkillStateChanged,
		Timestamp: updatedAt,
		Payload:   payload,
	})
	s.emitSkillRefresh(session, updatedAt)
	return payload, nil
}

// wireSlashCommandHandlers installs session management slash-command handlers
// so the commands service can delegate /new and /resume to the backend.
