package workcontext

import (
	"context"
)

func verificationHistoryForTest(store *Store, ctx context.Context, scope Scope, id, sessionID, turnID string) ([]MemoryVerificationRecord, error) {
	filtered := sessionID != "" && turnID != ""
	records, err := store.VerificationReceipts(ctx, scope, id, !filtered)
	if err != nil || !filtered {
		return records, err
	}
	out := []MemoryVerificationRecord{}
	for _, record := range records {
		if record.SessionID == sessionID && record.TurnID == turnID {
			out = append(out, record)
		}
	}
	return out, nil
}

func memoryIssuesForTest(store *Store, ctx context.Context, scope Scope, id string) ([]MemoryIssue, error) {
	facts, err := store.Facts(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]Fact, len(facts))
	for _, fact := range facts {
		byID[fact.ID] = fact
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return memoryIssuesWithFacts(ctx, tx, scope.TenantID, id, func(id string) (Fact, error) {
		fact, ok := byID[id]
		if !ok {
			return Fact{}, ErrNotFound
		}
		return fact, nil
	})
}
