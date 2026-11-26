package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/core/memory"
	coresec "github.com/tim5wang/godex/internal/core/security"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/domain/security"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/sessionstore"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// workContextToolEnabled reports whether this session should get the desktop's
// work_context tool. A session qualifies when it was opened as the desktop agent
// (template=work-desk) or is already linked to a stream. The lookup is read-only
// and fails closed when the store is unavailable.
func (s *Service) workContextToolEnabled(sessionID, templateID string) bool {
	if strings.TrimSpace(templateID) == templates.BuiltinWorkDesk {
		return true
	}
	if strings.TrimSpace(sessionID) == "" {
		return false
	}
	store, err := s.WorkContexts()
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, id, err := store.SessionBinding(ctx, sessionID)
	return err == nil && id != ""
}

func (s *Service) loadSession(sessionID string, locator SessionLocator, owners ...memory.Owner) (*sessionState, error) {
	return s.loadSessionForNode(sessionID, locator, "", owners...)
}

func (s *Service) loadSessionForNode(sessionID string, locator SessionLocator, requiredNodeID string, owners ...memory.Owner) (*sessionState, error) {
	now := s.now()
	session := &sessionState{
		id:         sessionID,
		locator:    locator,
		events:     events.NewBroadcaster(),
		gate:       make(chan struct{}, 1),
		createdAt:  now,
		updatedAt:  now,
		lastActive: now,
		timeline:   events.NewRecorder(MaxTimelineEvents),
	}
	session.gate <- struct{}{}

	snapshot, err := s.readSessionForOpen(sessionID)
	if err != nil {
		return nil, err
	}
	manifest, state := snapshot.Manifest, snapshot.State
	if err := s.bindSessionOwner(session, manifest, requiredNodeID, owners); err != nil {
		return nil, err
	}
	session.graph = snapshot.Graph
	session.timeline.Seed(snapshot.Timeline)
	session.seedTurns(snapshot.Turns)
	session.seedQueue(snapshot.Queue)
	session.journal = newSessionEventBatcher(s, session)
	session.events.Attach(persistentTimelineSink{service: s, session: session})
	if manifest != nil {

		session.locator = normalizeLocator(manifest.Locator)
		session.identity = manifest.Identity
		session.title = strings.TrimSpace(manifest.Title)
		session.modelProfileID = strings.TrimSpace(manifest.ModelProfileID)
		session.reasoningEffort = normalizeSessionReasoningEffort(manifest.ReasoningEffort)
		session.acpModel = strings.TrimSpace(manifest.AcpModel)
		session.acpReasoningEffort = strings.TrimSpace(manifest.AcpReasoningEffort)
		session.acpHarnessID = strings.TrimSpace(manifest.AcpHarnessID)
		session.acpSessionID = strings.TrimSpace(manifest.AcpSessionID)
		session.lastAcpSessionID = strings.TrimSpace(manifest.LastAcpSessionID)
		session.parentSessionID = strings.TrimSpace(manifest.ParentSessionID)
		session.forkedFromTurnID = strings.TrimSpace(manifest.ForkedFromTurnID)
		session.forkedFromMessageIndex = cloneIntPtr(manifest.ForkedFromMessageIndex)
		session.branchTitle = strings.TrimSpace(manifest.BranchTitle)
		session.createdAt = manifest.CreatedAt
		session.updatedAt = manifest.UpdatedAt
		session.lastActive = manifest.LastActivityAt
	}
	if session.modelProfileID == "" && s.cfg != nil {
		session.modelProfileID = s.cfg.DefaultProfileID
	}
	session.identity = agent.NormalizeAgentIdentity(session.identity, now, sessionID, "main", "GoDex", s.mainCapabilitySummary())

	// Sessions opened against an explicit per-session working directory
	// (locator metadata project_dir different from the service workspace)
	// get a cloned config pinned to that directory so their tools execute
	// there instead of in the service directory.  The default path keeps
	// using the shared global config untouched.
	sessionCfg := s.cfg
	if s.cfg != nil {
		baseDir := strings.TrimSpace(s.cfg.ProjectDir)
		if baseDir == "" {
			baseDir = strings.TrimSpace(s.cfg.WorkspaceDir)
		}
		if dir := cleanProjectDir(session.locator.Metadata[sessionProjectDirMetadataKey]); dir != "" && baseDir != "" && dir != cleanProjectDir(baseDir) {
			sessionCfg = agent.CloneConfigForWorkspace(s.cfg, dir)
		}
		// Per-session execution mode (new-chat picker, docs/remote-sandbox-design.md):
		// a unified value of "local" / "docker" / "ssh" / "relay:<node_id>" pins
		// where this session's bash/file tools run. The clone keeps the global
		// config untouched; empty value keeps local execution.
		if mode := strings.TrimSpace(session.locator.Metadata[sessionExecutionModeMetadataKey]); mode != "" {
			sessionCfg = agent.ConfigWithExecutionMode(sessionCfg, mode)
		}
	}

	a := agent.NewForSession(sessionCfg, s.shared, sessionID)
	a.RegisterTools()
	// work_context is a work-desktop capability. Mount it only for sessions that
	// are actually attached to a stream (or opened as the desktop agent), so
	// unrelated Agents neither see it in the catalog nor can activate it later.
	s.mountInitialDesktopTools(session, a)
	// New-chat mode (locator metadata "mode", e.g. "minimal") pins the
	// initial active tool set and prompt complexity at creation time. It is
	// applied before RestoreStateForSession so a resumed session's persisted
	// bundle state wins over the creation preset.
	if mode := strings.TrimSpace(session.locator.Metadata["mode"]); mode != "" {
		a.ApplySessionMode(mode)
	}
	// Agent template ("talent market") preset: applied after the legacy mode
	// so an explicit template wins. Like the mode it is applied before
	// RestoreStateForSession so a resumed session's persisted state wins, and
	// stays fixed for the session (stable prompt prefix / prefix-cache).
	if s.cfg != nil {
		if tmplID := strings.TrimSpace(session.locator.Metadata["template"]); tmplID != "" {
			if t, _, err := templates.NewManager(s.cfg.StateDir, s.cfg.SkillsDir).Resolve(tmplID); err == nil {
				a.ApplyTemplate(t)
			}
		}
	}
	// The board is one global ledger with no owner dimension, so a work-desk session
	// must never hold the UNSCOPED taskboard tool. Called after ApplyTemplate because
	// that step rewrites the active tool set, and before RestoreStateForSession so a
	// resumed session's persisted set still wins.
	s.scopeTaskboardForSession(a, session)
	if session.modelProfileID != "" {
		if profile, ok := s.cfg.ModelProfileByID(session.modelProfileID); ok {
			if effort := normalizeSessionReasoningEffort(session.reasoningEffort); effort != "" {
				profile.ReasoningEffort = effort
			}
			a.ApplyModelProfile(profile)
		} else {
			// The persisted profile no longer exists in config.
			// Fall back to the default so the agent and
			// status bar agree on which model is active.
			session.modelProfileID = s.cfg.DefaultProfileID
		}
	}
	isNewSession := manifest == nil && state == nil
	if !isNewSession {
		a.RestoreStateForSession(sessionID, *state)
		_ = s.writeSessionGraph(session)
	} else {
		// Per-session skill preset (requested at creation) wins over the
		// global team.default_skills. Skills are a creation-time concern:
		// resumed sessions keep their persisted active-skill state.
		if requested := requestedSessionSkills(session.locator); len(requested) > 0 {
			a.LoadNamedSkills(requested)
		} else if tmplSkills := a.TemplateSkills(); len(tmplSkills) > 0 {
			a.LoadNamedSkills(tmplSkills)
		} else {
			a.LoadDefaultSkills()
		}
		// Flow-designer sessions get the pinned flow's context injected at
		// creation (ephemeral background message: model-visible, not shown
		// in the chat feed), so the agent knows which flow it is designing
		// and never has to search history for it. Persisted with the first
		// state write, so it is injected exactly once.
		if strings.TrimSpace(session.locator.Metadata["template"]) == flowDesignerTemplateID {
			if flowID := flowIDFromLocatorKey(session.locator.Key); flowID != "" {
				if ctx := flowDesignerContext(a, flowID); ctx != "" {
					a.AppendRuntimeFeedback(ctx)
				}
			}
		}
	}
	session.agent = a
	s.refreshWorkContextFeedback(session)

	// Roadmap 6.1: route screener verdicts into the security audit trail.
	s.wireScreenAudit(a, sessionID)

	// Resume the external ACP conversation after a host restart: the harness
	// starts with an empty session id, so the persisted one is primed here and
	// the next liveSession reconnects via session/load or session/resume
	// instead of creating a fresh session and losing the prior context.
	restoreACPHarnessSession(session)

	// Surface a previously failed ACP resume: the manifest records the id the
	// external engine rejected, so a user re-opening this session sees why the
	// prior external conversation is not being continued before the next turn
	// runs (and possibly recreates the failure).
	if last := strings.TrimSpace(session.lastAcpSessionID); last != "" && last != strings.TrimSpace(session.acpSessionID) {
		session.events.Emit(events.Event{
			SessionID: session.id,
			Type:      events.EventWarningRaised,
			Timestamp: now,
			Payload: events.NoticePayload{
				Message: fmt.Sprintf(
					"external engine session %q could not be resumed previously; the current turn may continue a fresh external conversation",
					last),
				Code:         "acp_resume_failed",
				ActorKind:    "agent",
				RecoveryHint: "Check the external engine's session store; prior GoDex transcript history remains available in this session.",
			},
		})
	}

	persistSession := snapshot.QueueRecovered
	if (strings.TrimSpace(session.title) == "" || strings.TrimSpace(session.title) == "New chat") && state != nil {
		if derived := deriveSessionTitle(*state); derived != "" {
			session.title = derived
			persistSession = true
		}
	}
	if manifest != nil && strings.TrimSpace(manifest.Title) != strings.TrimSpace(session.title) {
		persistSession = true
	}
	if persistSession {
		if err := s.persistSession(session, now); err != nil {
			return nil, err
		}
	}
	if err := s.recoverInterruptedTurn(session, now); err != nil {
		return nil, err
	}
	return session, nil
}

func (s *Service) readSessionFiles(sessionID string) (*SessionManifest, *agent.SessionState, error) {
	if data, ok, err := s.readSessionStoreData(context.Background(), sessionID); err != nil {
		return nil, nil, err
	} else if ok {
		return s.decodeStoredSessionFiles(sessionID, data)
	}
	var checkpointErr error
	var checkpoint *sessionCheckpointSnapshot
	if snapshot, ok, err := s.readSessionCheckpoint(sessionID); ok {
		if err == nil {
			checkpoint = snapshot
		} else {
			checkpointErr = err
		}
	}
	return s.readSessionFilesWithCheckpoint(sessionID, checkpoint, checkpointErr)
}

func (s *Service) readSessionFilesWithCheckpoint(sessionID string, checkpoint *sessionCheckpointSnapshot, checkpointErr error) (*SessionManifest, *agent.SessionState, error) {
	manifest, state, err := s.readLegacySessionFiles(sessionID)
	if err == nil {
		if manifest == nil && checkpoint != nil {
			return checkpoint.Manifest, checkpoint.State, nil
		}
		if checkpoint != nil && manifest != nil && checkpoint.Manifest != nil &&
			strings.TrimSpace(manifest.StateDigest) != strings.TrimSpace(checkpoint.Manifest.StateDigest) &&
			!s.legacyFileNewerThanCheckpoint(sessionID, manifestFileName, stateFileName) {
			return checkpoint.Manifest, checkpoint.State, nil
		}
		return manifest, state, nil
	}
	if checkpoint != nil {
		return checkpoint.Manifest, checkpoint.State, nil
	}
	if checkpointErr != nil {
		return nil, nil, checkpointErr
	}
	return nil, nil, err
}

func (s *Service) readSessionStoreData(ctx context.Context, sessionID string) (sessionstore.SessionData, bool, error) {
	if err := s.sqliteSessionStoreError(); err != nil {
		return sessionstore.SessionData{}, false, err
	}
	store := s.sqliteSessionStore()
	if store == nil {
		return sessionstore.SessionData{}, false, nil
	}
	return store.Load(ctx, sessionID)
}

func (s *Service) syncSessionStoreFromJSON(ctx context.Context, session *sessionState) error {
	if err := s.sqliteSessionStoreError(); err != nil {
		return err
	}
	store := s.sqliteSessionStore()
	if store == nil || s == nil || s.cfg == nil {
		return nil
	}
	session.storeSyncMu.Lock()
	defer session.storeSyncMu.Unlock()
	source := sessionstore.NewJSONStore(s.cfg.SessionsDir)
	data, ok, err := source.Load(ctx, session.id)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	return store.Save(ctx, data)
}

func (s *Service) decodeStoredSessionFiles(sessionID string, data sessionstore.SessionData) (*SessionManifest, *agent.SessionState, error) {
	if len(data.Manifest) == 0 || len(data.State) == 0 {
		return nil, nil, nil
	}
	return decodeSessionFiles(sessionID, data.Manifest, data.State, false)
}

func decodeSessionFiles(sessionID string, manifestData, stateData []byte, requireDigest bool) (*SessionManifest, *agent.SessionState, error) {
	var manifest SessionManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return nil, nil, newSessionCorruptError(sessionID, "decode %s: %v", manifestFileName, err)
	}
	var state agent.SessionState
	if err := json.Unmarshal(stateData, &state); err != nil {
		return nil, nil, newSessionCorruptError(sessionID, "decode %s: %v", stateFileName, err)
	}
	expected := strings.TrimSpace(manifest.StateDigest)
	if requireDigest && expected == "" {
		return nil, nil, newSessionCorruptError(sessionID, "missing state_digest in %s", manifestFileName)
	}
	if expected != "" && stateDigest(stateData) != expected {
		return nil, nil, newSessionCorruptError(sessionID, "state digest mismatch")
	}
	return &manifest, &state, nil
}

func decodeSessionListFiles(sessionID string, manifestData, stateData []byte, manifestExists, stateExists bool) (*SessionManifest, *agent.SessionState, error) {
	var manifest SessionManifest
	if manifestExists {
		if err := json.Unmarshal(manifestData, &manifest); err != nil {
			return nil, nil, newSessionCorruptError(sessionID, "decode %s: %v", manifestFileName, err)
		}
	}
	if !stateExists {
		return &manifest, nil, nil
	}
	var state agent.SessionState
	if err := json.Unmarshal(stateData, &state); err != nil {
		return nil, nil, newSessionCorruptError(sessionID, "decode %s: %v", stateFileName, err)
	}
	return &manifest, &state, nil
}

// wireScreenAudit routes screener verdicts into the security audit trail
// (roadmap 6.1). Shadow-mode verdicts arrive fire-and-forget; the callback
// only records, it never gates the pipeline.
func (s *Service) wireScreenAudit(a *agent.Agent, sessionID string) {
	if a == nil {
		return
	}
	a.SetScreenAudit(func(hook coresec.ScreenHook, verdict coresec.ScreenVerdict) {
		severity := "info"
		summary := fmt.Sprintf("security screen %s: %s", hook, firstNonEmpty(verdict.Outcome, string(verdict.Decision)))
		if verdict.Unscreened {
			summary = fmt.Sprintf("security screen %s unavailable; content treated as untrusted data", hook)
		} else if verdict.Malicious() {
			severity = "warning"
			summary = fmt.Sprintf("security screen %s flagged %s (score %.2f >= threshold %.2f)", hook, verdict.Outcome, verdict.Score, verdict.Threshold)
		}
		s.appendSecurityEvent(security.SecurityEvent{
			Category:  "security",
			Action:    "screen_" + string(hook),
			Severity:  severity,
			SessionID: sessionID,
			Summary:   summary,
			Metadata: map[string]string{
				"hook":       string(hook),
				"decision":   string(verdict.Decision),
				"score":      fmt.Sprintf("%.3f", verdict.Score),
				"threshold":  fmt.Sprintf("%.3f", verdict.Threshold),
				"outcome":    verdict.Outcome,
				"unscreened": fmt.Sprintf("%t", verdict.Unscreened),
			},
		})
	})
}

func (s *Service) readLegacySessionFiles(sessionID string) (*SessionManifest, *agent.SessionState, error) {
	dir := s.sessionDir(sessionID)
	manifestPath := filepath.Join(dir, manifestFileName)
	statePath := filepath.Join(dir, stateFileName)

	manifestData, manifestExists, err := readOptionalFile(manifestPath)
	if err != nil {
		return nil, nil, err
	}
	stateData, stateExists, err := readOptionalFile(statePath)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case !manifestExists && !stateExists:
		return nil, nil, nil
	case manifestExists != stateExists:
		missing := stateFileName
		if !manifestExists {
			missing = manifestFileName
		}
		return nil, nil, newSessionCorruptError(sessionID, "missing %s", missing)
	}

	return decodeSessionFiles(sessionID, manifestData, stateData, true)
}

func (s *Service) readSessionListFiles(sessionID string) (*SessionManifest, *agent.SessionState, error) {
	dir := s.sessionDir(sessionID)
	manifestData, manifestExists, err := readOptionalFile(filepath.Join(dir, manifestFileName))
	if err != nil {
		return nil, nil, err
	}
	stateData, stateExists, err := readOptionalFile(filepath.Join(dir, stateFileName))
	if err != nil {
		return nil, nil, err
	}
	return decodeSessionListFiles(sessionID, manifestData, stateData, manifestExists, stateExists)
}

func (s *Service) readSessionState(sessionID string) (*agent.SessionState, error) {
	if _, state, err := s.readSessionFiles(sessionID); err != nil || state != nil {
		return state, err
	}
	statePath := filepath.Join(s.sessionDir(sessionID), stateFileName)
	data, err := os.ReadFile(statePath)
	if err != nil {
		return nil, err
	}

	var decoded agent.SessionState
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, newSessionCorruptError(sessionID, "decode %s: %v", stateFileName, err)
	}
	return &decoded, nil
}

func (s *Service) readSessionQueue(sessionID string) []QueuedTurn {
	var loader sessionstore.QueueLoader = sessionstore.NewJSONStore(s.cfg.SessionsDir)
	if store := s.sqliteSessionStore(); store != nil {
		if lightweight, ok := store.(sessionstore.QueueLoader); ok {
			loader = lightweight
		} else {
			data, ok, err := s.readSessionStoreData(context.Background(), sessionID)
			if err != nil || !ok {
				return nil
			}
			var queue []QueuedTurn
			if json.Unmarshal(data.Queue, &queue) == nil {
				return normalizeQueuedTurns(queue)
			}
			return nil
		}
	}
	data, exists, err := loader.LoadQueue(context.Background(), sessionID)
	if err != nil || !exists {
		return nil
	}
	var decoded []QueuedTurn
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil
	}
	return normalizeQueuedTurns(decoded)
}

func (s *Service) recoverInterruptedTurn(session *sessionState, now time.Time) error {
	turnID := session.interruptedTurnIDFromRecords()
	// A cold taskboard cancellation leaves the worker checkpoint untouched
	// until the conversation is opened again.
	if turnID == "" && session.locator.Channel == taskboardSessionChannel {
		if latest := session.turnRecords(1); len(latest) == 1 && (latest[0].Status == "pending_approval" || latest[0].Status == "interrupted") {
			if worker := s.boundWorkerRecord(session, latest[0].ID); worker != nil && worker.run.Status == taskboard.ExecutionCancelled {
				return s.settleCancelledWorkerTurn(session, latest[0].ID, now)
			}
		}
	}
	if turnID == "" {
		turnID = interruptedTurnID(session.timeline.Entries(0))
	}
	if turnID == "" {
		return nil
	}
	worker := s.boundWorkerRecord(session, turnID)
	if worker != nil && worker.run.Status == taskboard.ExecutionCancelled {
		return s.settleCancelledWorkerTurn(session, turnID, now)
	}
	session.updateTurnStatus(turnID, "interrupted", "", "Previous process stopped before this turn completed.", now)
	session.markTurnResumeAvailable(turnID, "Previous process stopped before this turn completed. Use resume to continue from the persisted checkpoint.", now)
	session.events.Emit(events.Event{
		SessionID: session.id,
		TurnID:    turnID,
		Type:      events.EventWarningRaised,
		Timestamp: now,
		Payload: events.NoticePayload{
			Message: "Previous process stopped before this turn completed.",
		},
	})
	session.events.Emit(events.Event{
		SessionID: session.id,
		TurnID:    turnID,
		Type:      events.EventSnapshotReady,
		Timestamp: now,
		Payload: events.SnapshotPayload{
			UpdatedAt: now,
			Running:   false,
		},
	})
	session.events.Emit(events.Event{
		SessionID: session.id,
		TurnID:    turnID,
		Type:      events.EventTurnCompleted,
		Timestamp: now,
		Payload:   events.TurnPayload{Status: "interrupted"},
	})
	autoResume := !session.isTaskStepSession() && s.cfg != nil && s.cfg.Runtime.Recovery.AutoResumeInterruptedTurns &&
		!session.hasQueuedRecoveryFor(turnID) && worker == nil
	if autoResume {
		if state, scoped := session.scheduleCapabilityResume(turnID); scoped {
			if state == automaticResumeAttempted {
				s.warnAutomaticResumeExhausted(session, turnID, now)
			}
			return s.persistSession(session, now)
		}
	}
	if err := s.writeSessionTurns(session); err != nil {
		return err
	}
	if autoResume {
		// Never auto-recover a turn that is itself an auto-generated recovery
		// turn. Once a resume has run and was interrupted again (for example
		// the task is stuck on a bash call that cannot finish), queuing yet
		// another "Resume interrupted turn …" produces an unbounded chain:
		// R1 -> resume R1 -> R2 -> resume R2 -> … on every process restart.
		// Each original turn therefore gets at most one automatic resume
		// attempt; afterwards the user decides whether to resume manually.
		if record, ok := session.turnRecordByID(turnID); ok && isRecoveryTurnRecord(record) {
			session.events.Emit(events.Event{
				SessionID: session.id,
				TurnID:    turnID,
				Type:      events.EventWarningRaised,
				Timestamp: now,
				Payload: events.NoticePayload{
					Message: "A previous automatic resume of this turn was interrupted as well; automatic recovery is disabled to avoid an endless resume loop. Resume manually if you still want to continue this task.",
				},
			})
		} else {
			recoveryID := session.nextTurnID(now)
			envelope := message.NewRuntimeEnvelope(
				message.SourceCommand,
				session.id,
				"runtime",
				fmt.Sprintf("Resume interrupted turn %s from the persisted checkpoint and continue the previous task.", turnID),
				now,
				map[string]string{"recovery_of_turn_id": turnID, "kind": "interrupted_turn_recovery"},
			)
			session.enqueue(QueuedTurn{
				ID:        recoveryID,
				Mode:      QueueModeFollowUp,
				Status:    "queued",
				Source:    string(envelope.Source),
				Sender:    strings.TrimSpace(envelope.Sender),
				Summary:   turnSummary(envelope.BodyText()),
				CreatedAt: now,
				UpdatedAt: now,
				Envelope:  envelope.Normalized(),
			})
			if err := s.writeSessionQueue(session); err != nil {
				return err
			}
		}
	}
	return s.persistSession(session, now)
}

// isRecoveryTurnRecord reports whether a turn record is an auto-generated
// "Resume interrupted turn …" recovery. The authoritative marker is the
// envelope metadata written when the recovery was queued; the summary prefix
// is a defensive fallback for records whose envelope was not persisted.
func isRecoveryTurnRecord(record TurnRecord) bool {
	if record.Envelope != nil && record.Envelope.Metadata != nil {
		if strings.EqualFold(strings.TrimSpace(record.Envelope.Metadata["kind"]), "interrupted_turn_recovery") {
			return true
		}
		if strings.TrimSpace(record.Envelope.Metadata["recovery_of_turn_id"]) != "" {
			return true
		}
	}
	return strings.HasPrefix(strings.TrimSpace(record.Summary), "Resume interrupted turn")
}

func interruptedTurnID(items []events.Event) string {
	started := make(map[string]bool)
	completed := make(map[string]bool)
	order := make([]string, 0)
	seen := make(map[string]bool)
	for _, item := range items {
		turnID := strings.TrimSpace(item.TurnID)
		if turnID == "" {
			continue
		}
		switch item.Type {
		case events.EventUserMessageAccepted:
			started[turnID] = true
			if !seen[turnID] {
				seen[turnID] = true
				order = append(order, turnID)
			}
		case events.EventTurnCompleted:
			completed[turnID] = true
		}
	}
	for i := len(order) - 1; i >= 0; i-- {
		turnID := order[i]
		if started[turnID] && !completed[turnID] {
			return turnID
		}
	}
	return ""
}

// flowDesignerTemplateID is the agent template id that marks a
// flow-designer session (the natural-language tab). Its locator key is
// flow:<flow_id>.
const flowDesignerTemplateID = "flow-designer"

// flowIDFromLocatorKey extracts the flow id from a session locator key of
// the form "flow:<flow_id>" ("" for any other key shape).
func flowIDFromLocatorKey(key string) string {
	key = strings.TrimSpace(key)
	if !strings.HasPrefix(key, "flow:") {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(key, "flow:"))
}

// flowDesignerContext builds the ephemeral background context injected into
// a fresh flow-designer session: the pinned flow_id plus a compact outline
// of the current draft (when one exists), so the agent knows which flow it
// is designing and never has to search history for it. Returns "" when
// there is nothing to pin.
func flowDesignerContext(a *agent.Agent, flowID string) string {
	if a == nil || strings.TrimSpace(flowID) == "" {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "你正在设计业务编排中的 flow %q。", flowID)
	view, err := a.GetFlowDraft(flowID)
	if err == nil && view.Definition != nil {
		def := view.Definition
		if def.Name != "" {
			fmt.Fprintf(&b, " 名称：%s。", def.Name)
		}
		if def.Description != "" {
			fmt.Fprintf(&b, " 描述：%s。", def.Description)
		}
		fmt.Fprintf(&b, " 当前草稿 v%s：%d 个节点 / %d 条边。", view.Version, len(def.Nodes), len(def.Edges))
	}
	fmt.Fprintf(&b, " 可用 flow_design action=read (flow_id=%s) 读取已保存完整定义，或 generate/amend/validate 继续设计；Flow 默认 request，B 类 HTTP/JSON 服务请求不拆帧；C/D 长会话使用 session_workflow triggers/lanes 和语义事件。画布每次发送会附带当前工作快照（含未保存修改），快照优先于旧草稿且只对当前轮有效。先给出变更预览并取得明确确认，再用 create_flow 保存新草稿版本（flow_id 固定为 %s；优先沿用快照中的下一版本号）。需要操作和运行时说明时先调用 godex_docs get flow-spec，再用 read_file 阅读返回的 docs/business-flow-canvas-guide.md 或 docs/business-flow-runtime-design.md。", flowID, flowID)
	return b.String()
}

func resolveSessionMemoryOwner(sessionID string, manifest *SessionManifest, owners []memory.Owner) (memory.Owner, error) {
	owner := memory.Owner{UserID: "local-operator"}
	authenticated := len(owners) > 0 && owners[0].UserID != ""
	if authenticated {
		owner = owners[0]
	}
	if manifest == nil {
		return owner, nil
	}
	persisted := manifest.MemoryOwner
	if persisted.UserID == "" {
		persisted = memory.Owner{UserID: "local-operator"}
	}
	if authenticated && persisted != owner {
		return memory.Owner{}, newSessionNotFoundError(sessionID)
	}
	return persisted, nil
}
