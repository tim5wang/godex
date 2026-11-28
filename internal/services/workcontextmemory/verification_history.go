package workcontextmemory

import (
	"context"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

// VerificationHistory returns the latest owner-authored or task-authored
// receipts. The argument order is Scope, desktop, optional session, optional
// turn. When session is empty, this is a bounded history view.
func (s Store) VerificationHistory(ctx context.Context, scope workcontext.Scope, contextID, sessionID, turnID string) ([]workcontext.MemoryVerificationRecord, error) {
	filtered := sessionID != "" && turnID != ""
	records, err := s.work.VerificationReceipts(ctx, scope, contextID, !filtered)
	if err != nil || !filtered {
		return records, err
	}
	out := []workcontext.MemoryVerificationRecord{}
	for _, record := range records {
		if record.SessionID == sessionID && record.TurnID == turnID {
			out = append(out, record)
		}
	}
	return out, nil
}

// VerificationHistoryForTask performs the exact task lookup used by the agent
// verification runtime without exposing the core query helper.
func (s Store) VerificationHistoryForTask(ctx context.Context, scope workcontext.Scope, contextID, sessionID, turnID string) ([]workcontext.MemoryVerificationRecord, error) {
	if sessionID == "" || turnID == "" {
		return nil, workcontext.ErrInvalid
	}
	return s.VerificationHistory(ctx, scope, contextID, sessionID, turnID)
}
