package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/sessionstore"
	"os"
	"strings"
	"time"
)

// EnsureSessionPersisted writes an open session's manifest to disk even when it
// has no conversation yet.
//
// godex normally keeps an empty session in memory only: OpenSession does not
// touch the disk until the first message arrives, and ListSessions reads
// persisted manifests, so an empty session stays out of every list. That is
// deliberate and load-bearing (TestOpenSessionDoesNotListOrPersistEmptySession
// pins it), so it is not changed here.
//
// A caller that has just told the user "session created" needs the opposite
// property: the thing it returned an id for must be findable. Without this, a
// create-then-list round trip loses the new session and any client that resolves
// its selection against the list silently falls back to an older one — the user
// sees "created" and then lands in the previous conversation.
//
// Only the manifest (plus the empty state written by persistSession) is stored:
// a zero-message session has no timeline, turns or queue to record. The state
// file still matters — ListSessions backfills titles for untitled sessions and
// reports a corrupt session when state is absent, so a manifest without state
// would poison the whole list, not just this entry.
func (s *Service) EnsureSessionPersisted(ctx context.Context, sessionID string) error {
	if s == nil {
		return newSessionNotFoundError(sessionID)
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return newSessionNotFoundError(sessionID)
	}

	// An in-memory session is the live one; persisting through persistSession keeps
	// its manifest and identity consistent with what the process holds.
	s.mu.Lock()
	session := s.sessions[sessionID]
	s.mu.Unlock()
	if session != nil {
		return s.persistSession(session, s.now())
	}

	// Not loaded (e.g. created by another process): patch the stored manifest.
	manifest, err := s.readSessionListManifest(ctx, sessionID)
	if err != nil {
		return err
	}
	if manifest == nil {
		return newSessionNotFoundError(sessionID)
	}
	manifest.UpdatedAt = s.now()
	return s.writeManifest(*manifest)
}

func (s *Service) persistSession(session *sessionState, updatedAt time.Time) error {
	session.turnsWriteMu.Lock()
	defer session.turnsWriteMu.Unlock()
	state := session.agent.ExportStateForSession(session.id)

	session.mu.Lock()
	session.updatedAt = updatedAt
	session.lastActive = updatedAt
	modelProfileID := strings.TrimSpace(session.modelProfileID)
	reasoningEffort := normalizeSessionReasoningEffort(session.reasoningEffort)
	acpModel := strings.TrimSpace(session.acpModel)
	acpReasoningEffort := strings.TrimSpace(session.acpReasoningEffort)
	acpHarnessID := strings.TrimSpace(session.acpHarnessID)
	acpSessionID := strings.TrimSpace(session.acpSessionID)
	lastAcpSessionID := strings.TrimSpace(session.lastAcpSessionID)
	parentSessionID := strings.TrimSpace(session.parentSessionID)
	forkedFromTurnID := strings.TrimSpace(session.forkedFromTurnID)
	forkedFromMessageIndex := cloneIntPtr(session.forkedFromMessageIndex)
	branchTitle := strings.TrimSpace(session.branchTitle)
	identity := session.identity
	identity.UpdatedAt = updatedAt
	session.identity = identity
	manifest := SessionManifest{
		MemoryOwner:            session.memoryOwner,
		OwnerNodeID:            session.ownerNodeID,
		SessionID:              session.id,
		Locator:                session.locator,
		Identity:               identity,
		Title:                  session.title,
		ModelProfileID:         modelProfileID,
		ReasoningEffort:        reasoningEffort,
		AcpModel:               acpModel,
		AcpReasoningEffort:     acpReasoningEffort,
		AcpHarnessID:           acpHarnessID,
		AcpSessionID:           acpSessionID,
		LastAcpSessionID:       lastAcpSessionID,
		ParentSessionID:        parentSessionID,
		ForkedFromTurnID:       forkedFromTurnID,
		ForkedFromMessageIndex: forkedFromMessageIndex,
		BranchTitle:            branchTitle,
		CreatedAt:              session.createdAt,
		UpdatedAt:              session.updatedAt,
		LastActivityAt:         session.lastActive,
	}
	session.mu.Unlock()

	dir := s.sessionDir(session.id)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	stateData, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	manifest.StateDigest = stateDigest(stateData)
	timeline := session.timeline.Entries(0)
	turns := session.turnRecords(0)
	queue := session.queuedTurns(0)
	checkpointID, err := s.writeSessionCheckpoint(session.id, updatedAt)
	if err != nil {
		return err
	}
	if err := s.saveSessionToStore(session, manifest, stateData, timeline, turns, queue, checkpointID, updatedAt); err != nil {
		return err
	}
	return s.appendSessionGraphCheckpoint(session, checkpointID, session.title)
}

func (s *Service) saveSessionToStore(session *sessionState, manifest SessionManifest, stateData []byte, timeline []events.Event, turns []TurnRecord, queue []QueuedTurn, checkpointID string, updatedAt time.Time) error {
	if err := s.sqliteSessionStoreError(); err != nil {
		return err
	}
	store := s.sqliteSessionStore()
	if store == nil || session == nil {
		return nil
	}
	manifestData, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	timelineData, err := json.MarshalIndent(timeline, "", "  ")
	if err != nil {
		return err
	}
	turnsData, err := json.MarshalIndent(turns, "", "  ")
	if err != nil {
		return err
	}
	queueData, err := json.MarshalIndent(queue, "", "  ")
	if err != nil {
		return err
	}
	var graphData []byte
	session.mu.RLock()
	if session.graph != nil {
		graphData, _ = json.MarshalIndent(session.graph.Clone(), "", "  ")
	}
	sessionID := session.id
	session.mu.RUnlock()
	pointerData, err := json.MarshalIndent(sessionCheckpointPointer{Current: checkpointID, CreatedAt: updatedAt}, "", "  ")
	if err != nil {
		return err
	}
	data := sessionstore.SessionData{
		SessionID: sessionID,
		Manifest:  manifestData,
		State:     append([]byte{}, stateData...),
		Timeline:  timelineData,
		Turns:     turnsData,
		Queue:     queueData,
		Graph:     graphData,
		Checkpoint: &sessionstore.CheckpointData{
			ID:       checkpointID,
			Pointer:  pointerData,
			Manifest: manifestData,
			State:    append([]byte{}, stateData...),
			Timeline: timelineData,
			Turns:    turnsData,
			Queue:    queueData,
		},
	}
	session.storeSyncMu.Lock()
	defer session.storeSyncMu.Unlock()
	exists, err := sessionStoreHasID(store, context.Background(), sessionID)
	if err != nil {
		return err
	}
	if !exists {
		if ensurer, ok := store.(interface {
			Ensure(context.Context, sessionstore.SessionData) error
		}); ok {
			return ensurer.Ensure(context.Background(), data)
		}
		return store.Save(context.Background(), data)
	}
	if journalStore, ok := store.(interface {
		LoadEventJournal(context.Context, string) (json.RawMessage, bool, error)
	}); ok {
		journal, _, loadErr := journalStore.LoadEventJournal(context.Background(), sessionID)
		if loadErr != nil {
			return loadErr
		}
		data.EventJournal = journal
	}
	return store.Save(context.Background(), data)
}

func sessionStoreHasID(store sessionstore.Store, ctx context.Context, id string) (bool, error) {
	if loader, ok := store.(sessionstore.ManifestLoader); ok {
		_, exists, err := loader.LoadManifest(ctx, id)
		return exists, err
	}
	_, exists, err := store.Load(ctx, id)
	return exists, err
}

func (s *Service) writeSessionCheckpoint(sessionID string, at time.Time) (string, error) {
	suffix := randomSuffix(4)
	if suffix == "" {
		suffix = fmt.Sprintf("%x", at.UnixNano())
	}
	checkpointID := at.UTC().Format("20060102T150405.000000000Z") + "-" + suffix
	return checkpointID, nil
}

func (s *Service) writeManifest(manifest SessionManifest) error {
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	if err := s.sqliteSessionStoreError(); err != nil {
		return err
	}
	store := s.sqliteSessionStore()
	if store == nil {
		return fmt.Errorf("session store unavailable")
	}
	if manifestStore, ok := store.(interface {
		SaveManifest(context.Context, string, json.RawMessage) error
	}); ok {
		return manifestStore.SaveManifest(context.Background(), manifest.SessionID, data)
	}
	return fmt.Errorf("session store does not support manifest updates")
}

func (s *Service) snapshotFromSession(session *sessionState) Snapshot {
	session.mu.RLock()
	locator := session.locator
	running := session.running
	activeTurnID := ""
	activePhase := ""
	if session.active != nil {
		activeTurnID = session.active.id
		activePhase = session.active.phase
	}
	modelProfileID := strings.TrimSpace(session.modelProfileID)
	reasoningEffort := normalizeSessionReasoningEffort(session.reasoningEffort)
	identity := session.identity
	updatedAt := session.updatedAt
	session.mu.RUnlock()

	modelMessages := session.agent.GetMessages()
	displayMessages := snapshotDisplayMessages(modelMessages)
	pendingPermissions := session.agent.PendingPermissions(session.id)
	turns := session.snapshotTurnRecords(snapshotTurnLimit)
	return Snapshot{
		SessionID:               session.id,
		Locator:                 locator,
		Messages:                displayMessages,
		DisplayMessages:         displayMessages,
		Tasks:                   session.agent.TaskMgr().List(),
		Todos:                   session.agent.TodoMgr().List(),
		Team:                    session.agent.TeamMgr().List(),
		ActiveSkills:            session.agent.ActiveSkillNames(),
		ToolCatalog:             session.agent.ToolCatalog(),
		PendingPermissions:      pendingPermissions,
		ActivePermissionBlocker: activePermissionBlocker(pendingPermissions, turns, s.now()),
		Timeline:                session.timeline.Entries(snapshotTimelineLimit),
		Turns:                   turns,
		Running:                 running,
		ActiveTurnID:            activeTurnID,
		ActivePhase:             activePhase,
		Identity:                identity,
		ModelProfileID:          modelProfileID,
		ReasoningEffort:         reasoningEffort,
		HarnessIDs:              session.agent.RegisteredHarnessIDs(),
		QueuedTurns:             session.snapshotQueuedTurns(snapshotTurnLimit),
		UpdatedAt:               updatedAt,
	}
}
