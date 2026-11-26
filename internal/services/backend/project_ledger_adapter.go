package backend

import (
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/services/projectledger"
)

type ProjectLedger = projectledger.Ledger
type ProjectLedgerCommand = projectledger.Command
type ProjectLedgerTurn = projectledger.Turn
type ProjectLedgerPatch = projectledger.Patch

func (s *Service) ledgerStore() *projectledger.Store {
	return projectledger.New(s.cfg.SessionsDir)
}

func (s *Service) ProjectLedger(sessionID string) (ProjectLedger, error) {
	ledger, err := s.ledgerStore().Get(sessionID)
	if err != nil {
		return ProjectLedger{}, err
	}
	ledger.Compact = projectledger.Render(ledger)
	return ledger, nil
}

func (s *Service) UpdateProjectLedger(sessionID string, patch ProjectLedgerPatch) (ProjectLedger, error) {
	return s.ledgerStore().Update(sessionID, patch, s.now())
}

func (s *Service) prepareProjectLedgerForTurn(sessionID, text string, at time.Time) error {
	return s.ledgerStore().PrepareTurn(sessionID, text, at)
}

func (s *Service) projectLedgerForRuntimeContext(sessionID string) (string, time.Time) {
	return s.ledgerStore().RuntimeContext(sessionID)
}

func (s *Service) updateProjectLedgerFromTurn(session *sessionState, turnID string, envelope message.Envelope, status string, runErr error, priorMessageCount int, at time.Time, changedFiles []string, changesKnown bool) error {
	if session == nil {
		return nil
	}
	return s.ledgerStore().ApplyTurn(session.id, projectledger.TurnInput{
		TurnID:            turnID,
		UserText:          envelope.BodyText(),
		Status:            status,
		RunErr:            runErr,
		PriorMessageCount: priorMessageCount,
		At:                at,
		ChangedFiles:      changedFiles,
		ChangesKnown:      changesKnown,
		Events:            session.timeline.Entries(0),
		Messages:          session.agent.GetMessages(),
	})
}

func (s *Service) writeProjectLedger(sessionID string, ledger ProjectLedger) error {
	return s.ledgerStore().Write(sessionID, ledger)
}

func renderProjectLedgerCompact(ledger ProjectLedger) string {
	return projectledger.Render(ledger)
}

func writeLedgerList(builder *strings.Builder, label string, values []string, limit int) {
	projectledger.WriteList(builder, label, values, limit)
}

func ledgerWorkflowSummariesFromTool(payload events.ToolCallPayload) ([]string, []string) {
	return projectledger.WorkflowSummaries(payload)
}
