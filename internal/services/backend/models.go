package backend

import (
	"context"
	"fmt"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/llm"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/security"
	"sort"
	"strings"
	"time"
)

func (s *Service) Models(ctx context.Context, sessionID string) (ModelsView, error) {
	_ = ctx
	sessionProfileID := ""
	reasoningEffort := ""
	acpModel := ""
	acpReasoningEffort := ""
	if strings.TrimSpace(sessionID) != "" {
		session, err := s.requireSession(sessionID)
		if err != nil {
			return ModelsView{}, err
		}
		session.mu.RLock()
		sessionProfileID = strings.TrimSpace(session.modelProfileID)
		reasoningEffort = normalizeSessionReasoningEffort(session.reasoningEffort)
		acpModel = strings.TrimSpace(session.acpModel)
		acpReasoningEffort = strings.TrimSpace(session.acpReasoningEffort)
		session.mu.RUnlock()
	}
	return s.modelsView(sessionProfileID, reasoningEffort, acpModel, acpReasoningEffort), nil
}

// SetSessionACPAgentReasoningEffort persists the ACP reasoning-effort override
// for a session. The value is a raw ACP config value (e.g. "high") that the
// ACP harness forwards via session config "reasoning_effort". Empty clears it.
func (s *Service) SetSessionACPAgentReasoningEffort(ctx context.Context, sessionID, effort string) (ModelsView, error) {
	session, err := s.requireSession(sessionID)
	if err != nil {
		return ModelsView{}, err
	}
	release, err := session.acquire(ctx)
	if err != nil {
		return ModelsView{}, err
	}
	defer release()
	effort = strings.TrimSpace(effort)
	session.mu.Lock()
	session.acpReasoningEffort = effort
	sessionProfileID := strings.TrimSpace(session.modelProfileID)
	reasoningEffort := normalizeSessionReasoningEffort(session.reasoningEffort)
	acpModel := strings.TrimSpace(session.acpModel)
	session.mu.Unlock()
	now := s.now()
	if err := s.publishSessionConfigurationChange(session, now); err != nil {
		return ModelsView{}, err
	}
	return s.modelsView(sessionProfileID, reasoningEffort, acpModel, effort), nil
}

// SetSessionACPAgentModel persists the ACP model override for a session. The
// value is a raw ACP model id (e.g. `["ais","llm-gateway--deepseek-v4-flash"]`)
// that the ACP harness forwards via session config "model". Empty clears it.
func (s *Service) SetSessionACPAgentModel(ctx context.Context, sessionID, model string) (ModelsView, error) {
	session, err := s.requireSession(sessionID)
	if err != nil {
		return ModelsView{}, err
	}
	release, err := session.acquire(ctx)
	if err != nil {
		return ModelsView{}, err
	}
	defer release()
	model = strings.TrimSpace(model)
	session.mu.Lock()
	session.acpModel = model
	sessionProfileID := strings.TrimSpace(session.modelProfileID)
	reasoningEffort := normalizeSessionReasoningEffort(session.reasoningEffort)
	acpReasoningEffort := strings.TrimSpace(session.acpReasoningEffort)
	session.mu.Unlock()
	now := s.now()
	if err := s.publishSessionConfigurationChange(session, now); err != nil {
		return ModelsView{}, err
	}
	return s.modelsView(sessionProfileID, reasoningEffort, model, acpReasoningEffort), nil
}

// SetSessionModelProfile persists and applies a session-specific model profile.
func (s *Service) SetSessionModelProfile(ctx context.Context, sessionID, profileID string) (ModelsView, error) {
	return s.SetSessionModelProfileWithReasoning(ctx, sessionID, profileID, "")
}

// SetSessionModelProfileWithReasoning persists and applies a session-specific model profile plus optional reasoning effort override.
func (s *Service) SetSessionModelProfileWithReasoning(ctx context.Context, sessionID, profileID, reasoningEffort string) (ModelsView, error) {
	session, err := s.requireSession(sessionID)
	if err != nil {
		return ModelsView{}, err
	}
	release, err := session.acquire(ctx)
	if err != nil {
		return ModelsView{}, err
	}
	defer release()
	profile, ok := s.cfg.ModelProfileByID(profileID)
	if !ok {
		return ModelsView{}, fmt.Errorf("model profile not found: %s", profileID)
	}
	reasoningEffort = normalizeSessionReasoningEffort(reasoningEffort)
	appliedProfile := profile
	if reasoningEffort != "" {
		appliedProfile.ReasoningEffort = reasoningEffort
	}
	session.mu.Lock()
	session.modelProfileID = profile.ID
	session.reasoningEffort = reasoningEffort
	sessionProfileID := strings.TrimSpace(session.modelProfileID)
	acpModel := strings.TrimSpace(session.acpModel)
	acpReasoningEffort := strings.TrimSpace(session.acpReasoningEffort)
	session.mu.Unlock()
	session.agent.ApplyModelProfile(appliedProfile)
	now := s.now()
	if err := s.publishSessionConfigurationChange(session, now); err != nil {
		return ModelsView{}, err
	}
	s.appendSecurityEvent(security.SecurityEvent{
		At:        now,
		Category:  "capability",
		Action:    "set_session_model",
		Severity:  "info",
		SessionID: session.id,
		Summary:   "Session model profile changed to " + profile.ID,
		Metadata: map[string]string{
			"profile_id":       profile.ID,
			"provider":         profile.Provider,
			"model":            profile.Model,
			"reasoning_effort": reasoningEffort,
		},
	})
	return s.modelsView(sessionProfileID, reasoningEffort, acpModel, acpReasoningEffort), nil
}

// publishSessionConfigurationChange commits a session-level configuration
// mutation and then publishes the same idle snapshot to both live clients and
// the replayable session timeline.
func (s *Service) publishSessionConfigurationChange(session *sessionState, updatedAt time.Time) error {
	if err := s.persistSession(session, updatedAt); err != nil {
		return err
	}
	session.events.Emit(events.Event{
		SessionID: session.id,
		Type:      events.EventSnapshotReady,
		Timestamp: updatedAt,
		Payload: events.SnapshotPayload{
			UpdatedAt: updatedAt,
			Running:   false,
		},
	})
	_ = s.writeSessionTimeline(session)
	return nil
}

func (s *Service) modelsView(sessionProfileID, reasoningEffort, acpModel, acpReasoningEffort string) ModelsView {
	cfg := s.cfg
	if cfg == nil {
		return ModelsView{}
	}
	defaultID := strings.TrimSpace(cfg.DefaultProfileID)
	reasoningEffort = normalizeSessionReasoningEffort(reasoningEffort)
	acpModel = strings.TrimSpace(acpModel)
	acpReasoningEffort = strings.TrimSpace(acpReasoningEffort)
	profiles := make([]ModelProfile, 0, len(cfg.ModelProfiles))
	for id := range cfg.ModelProfiles {
		profile, ok := cfg.ModelProfileByID(id)
		if !ok {
			continue
		}
		profiles = append(profiles, ModelProfile{
			ID:                profile.ID,
			Name:              profile.Name,
			Provider:          profile.Provider,
			ProviderName:      providerDisplayName(cfg, profile.ID, profile.Provider),
			Model:             profile.Model,
			BaseURL:           profile.BaseURL,
			MaxTokens:         profile.MaxTokens,
			TimeoutSeconds:    profile.TimeoutSeconds,
			SupportsStreaming: profile.SupportsStreaming,
			SupportsVision:    profile.SupportsVision,
			ReasoningEffort:   profile.ReasoningEffort,
			Default:           profile.ID == defaultID,
			Selected:          strings.TrimSpace(sessionProfileID) != "" && profile.ID == strings.TrimSpace(sessionProfileID),
		})
	}
	sort.Slice(profiles, func(i, j int) bool {
		if profiles[i].Default != profiles[j].Default {
			return profiles[i].Default
		}
		return profiles[i].ID < profiles[j].ID
	})
	return ModelsView{
		DefaultProfileID:   defaultID,
		SessionProfileID:   strings.TrimSpace(sessionProfileID),
		ReasoningEffort:    reasoningEffort,
		AcpModel:           acpModel,
		AcpReasoningEffort: acpReasoningEffort,
		Profiles:           profiles,
	}
}

func normalizeSessionReasoningEffort(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "none", "minimal", "low", "medium", "high", "xhigh":
		return strings.ToLower(strings.TrimSpace(effort))
	default:
		return ""
	}
}

// providerDisplayName resolves the human-readable provider label for a model
// profile so UI model pickers can group profiles by provider. The profile ID
// is "<provider>.<model>"; we resolve the provider part against the configured
// LLM providers (which carry a display Name) and fall back to the provider ID
// and then the protocol type.
func providerDisplayName(cfg *config.Config, profileID, providerType string) string {
	if ref, ok := llm.ParseProfileID(profileID); ok && cfg != nil {
		if provider, found := cfg.LLMProviders[ref.Provider]; found {
			if name := strings.TrimSpace(provider.Name); name != "" {
				return name
			}
			return strings.TrimSpace(ref.Provider)
		}
		return strings.TrimSpace(ref.Provider)
	}
	if strings.TrimSpace(providerType) != "" {
		return strings.TrimSpace(providerType)
	}
	return strings.TrimSpace(profileID)
}

// SecuritySummary returns a lightweight Capability/Identity/Knowledge risk view.
