package backend

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/tools"
)

// GetACPAgent returns one configured ACP agent by id.
func (s *Service) GetACPAgent(id string) (config.ACPAgentConfig, error) {
	if s.cfg == nil || s.cfg.ACP.Agents == nil {
		return config.ACPAgentConfig{}, fmt.Errorf("unknown ACP agent %q", id)
	}
	agent, ok := s.cfg.ACP.Agents[id]
	if !ok {
		return config.ACPAgentConfig{}, fmt.Errorf("unknown ACP agent %q", id)
	}
	return agent, nil
}

// DiscoverACPAgentModels connects to a configured ACP agent and returns its
// advertised model options (from the agent's session configOptions). It is
// used by the settings ACP agent editor's model dropdown.
func (s *Service) DiscoverACPAgentModels(ctx context.Context, agent config.ACPAgentConfig) ([]tools.ACPModelOption, error) {
	workspace := strings.TrimSpace(s.cfg.WorkspaceDir)
	if workspace == "" {
		workspace = "."
	}
	return tools.DiscoverACPAgentModelOptions(ctx, agent, workspace)
}

// DiscoverACPAgentConfigOptions connects to a configured ACP agent and returns
// its full set of selectable session config options (models + reasoning
// effort), from the agent's configOptions. It backs the chat model / reasoning
// pickers for ACP template sessions.
func (s *Service) DiscoverACPAgentConfigOptions(ctx context.Context, agent config.ACPAgentConfig) (*tools.ACPConfigOptions, error) {
	workspace := strings.TrimSpace(s.cfg.WorkspaceDir)
	if workspace == "" {
		workspace = "."
	}
	return tools.DiscoverACPAgentConfigOptions(ctx, agent, workspace)
}

func resolveTurnHarness(session *sessionState, envelope message.Envelope) (string, error) {
	requested := strings.TrimSpace(envelope.Metadata["harness"])
	if requested == "" {
		requested = session.agent.TemplateEngine()
	}
	available := session.agent.RegisteredHarnessIDs()
	if !slices.Contains(available, requested) {
		return "", conversation.NewNonRetryableTurnError(fmt.Sprintf("harness %q is unavailable (available: %s)", requested, strings.Join(available, ", ")))
	}
	return requested, nil
}

func restoreACPHarnessSession(session *sessionState) {
	for _, pending := range session.agent.PendingPermissions(session.id) {
		// Interactive requests belong to the previous process's live RPC.
		if strings.HasPrefix(strings.TrimSpace(pending.Request.ToolName), "acp:") {
			session.agent.CancelPendingPermission(session.id, pending.ID)
		}
	}
	if session.acpSessionID == "" {
		return
	}
	engine := session.acpHarnessID
	if engine == "" {
		// Old manifests stored only a session ID and used the template engine.
		engine = session.agent.TemplateEngine()
	}
	if agentID, ok := strings.CutPrefix(engine, "acp:"); ok {
		session.agent.SetACPSessionResumeID(agentID, session.acpSessionID)
	}
}

// syncACPSessionIDs captures the external ACP session ID (and the last ID that
// failed to resume, if any) from the ACP harness into the session state so
// persistSession writes them into the manifest. requestedHarness is the engine
// ID the turn ran with ("acp:<agent>"). Calling it at checkpoint time
// means a restart mid-turn still persists the live external session id.
func (s *Service) syncACPSessionIDs(session *sessionState, requestedHarness string) {
	if session == nil || session.agent == nil {
		return
	}
	agentID, ok := strings.CutPrefix(requestedHarness, "acp:")
	if !ok {
		return
	}
	sid := session.agent.ACPHarnessSessionID(agentID)
	lastSid := session.agent.ACPHarnessLastSessionID(agentID)
	session.mu.Lock()
	session.acpHarnessID = requestedHarness
	session.acpSessionID = sid
	session.lastAcpSessionID = lastSid
	session.mu.Unlock()
}
