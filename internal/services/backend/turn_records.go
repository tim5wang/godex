package backend

import (
	"slices"
	"strings"

	"github.com/tim5wang/godex/internal/domain/message"
)

func normalizeTurnRecords(records []TurnRecord) []TurnRecord {
	out := make([]TurnRecord, 0, len(records))
	seen := make(map[string]int, len(records))
	for _, record := range records {
		record.ID = strings.TrimSpace(record.ID)
		if record.ID == "" {
			continue
		}
		record.Status = strings.TrimSpace(record.Status)
		if record.Status == "" {
			record.Status = "unknown"
		}
		record.Source = strings.TrimSpace(record.Source)
		record.Sender = strings.TrimSpace(record.Sender)
		record.Summary = turnSummary(record.Summary)
		record.PendingRequestID = strings.TrimSpace(record.PendingRequestID)
		record.BlockedByPermissionID = strings.TrimSpace(record.BlockedByPermissionID)
		record.Error = strings.TrimSpace(record.Error)
		record.RetryOf = strings.TrimSpace(record.RetryOf)
		record.CanRetry = false
		record.CanResume = false
		if record.UpdatedAt.IsZero() {
			record.UpdatedAt = record.StartedAt
		}
		if record.Envelope != nil {
			normalized := record.Envelope.Normalized()
			record.Envelope = &normalized
		}
		record.Capabilities = normalizeDesktopReceipts(record.Capabilities)
		if idx, ok := seen[record.ID]; ok {
			out[idx] = mergeTurnRecord(out[idx], record)
			continue
		}
		seen[record.ID] = len(out)
		out = append(out, record)
	}
	return trimTurnRecords(out, persistedTurnLimit)
}

func normalizeQueuedTurns(items []QueuedTurn) []QueuedTurn {
	out := make([]QueuedTurn, 0, len(items))
	for _, item := range items {
		normalized := normalizeQueuedTurn(item)
		if strings.TrimSpace(normalized.ID) == "" {
			continue
		}
		out = append(out, normalized)
	}
	return out
}

func normalizeQueuedTurn(item QueuedTurn) QueuedTurn {
	item.ID = strings.TrimSpace(item.ID)
	item.Mode = normalizeQueueMode(item.Mode)
	item.Status = strings.TrimSpace(item.Status)
	if item.Status == "" {
		item.Status = "queued"
	}
	item.Source = strings.TrimSpace(item.Source)
	item.Sender = strings.TrimSpace(item.Sender)
	item.Summary = turnSummary(item.Summary)
	item.Envelope = item.Envelope.Normalized()
	if item.Source == "" {
		item.Source = string(item.Envelope.Source)
	}
	if item.Sender == "" {
		item.Sender = strings.TrimSpace(item.Envelope.Sender)
	}
	if item.Summary == "" {
		item.Summary = turnSummary(item.Envelope.BodyText())
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = item.CreatedAt
	}
	return item
}

func cloneQueuedTurn(item QueuedTurn) QueuedTurn {
	item.Envelope = item.Envelope.Normalized()
	return item
}

func cloneQueuedTurns(items []QueuedTurn) []QueuedTurn {
	out := make([]QueuedTurn, len(items))
	for i, item := range items {
		out[i] = cloneQueuedTurn(item)
	}
	return out
}

func cloneIntPtr(value *int) *int {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func mergeTurnRecord(existing, next TurnRecord) TurnRecord {
	merged := existing
	if next.Status != "" {
		merged.Status = next.Status
	}
	if next.Source != "" {
		merged.Source = next.Source
	}
	if next.Sender != "" {
		merged.Sender = next.Sender
	}
	if next.Summary != "" {
		merged.Summary = next.Summary
	}
	if merged.StartedAt.IsZero() || (!next.StartedAt.IsZero() && next.StartedAt.Before(merged.StartedAt)) {
		merged.StartedAt = next.StartedAt
	}
	if next.UpdatedAt.After(merged.UpdatedAt) || merged.UpdatedAt.IsZero() {
		merged.UpdatedAt = next.UpdatedAt
	}
	if next.CompletedAt != nil {
		completedAt := *next.CompletedAt
		merged.CompletedAt = &completedAt
	}
	if next.PendingRequestID != "" {
		merged.PendingRequestID = next.PendingRequestID
	}
	if next.BlockedByPermissionID != "" {
		merged.BlockedByPermissionID = next.BlockedByPermissionID
	}
	if next.PermissionStatus != "" {
		merged.PermissionStatus = next.PermissionStatus
	}
	if next.Error != "" {
		merged.Error = next.Error
	}
	if next.RetryOf != "" {
		merged.RetryOf = next.RetryOf
	}
	if next.ResumeAvailable {
		merged.ResumeAvailable = true
	}
	if next.RecoveryHint != "" {
		merged.RecoveryHint = next.RecoveryHint
	}
	if next.Phase != "" {
		merged.Phase = next.Phase
	}
	if next.InjectionCount != 0 {
		merged.InjectionCount = next.InjectionCount
	}
	if next.LastToolName != "" {
		merged.LastToolName = next.LastToolName
	}
	if next.Envelope != nil {
		envelope := next.Envelope.Normalized()
		merged.Envelope = &envelope
	}
	if len(next.Injections) > 0 {
		merged.Injections = append([]message.Envelope{}, next.Injections...)
	}
	if next.Envelope != nil || next.PriorMessageCount != 0 {
		merged.PriorMessageCount = next.PriorMessageCount
	}
	if next.MemoryVerification != nil {
		merged.MemoryVerification = cloneMemoryVerificationGrant(next.MemoryVerification)
	}
	if next.Capabilities != nil {
		summary := next.Capabilities.Clone()
		merged.Capabilities = &summary
	}
	if next.Delivery != nil && (existing.Delivery == nil || !next.UpdatedAt.Before(existing.UpdatedAt)) {
		merged.Delivery = next.Delivery
	}
	if next.AutoResume != "" && merged.AutoResume != automaticResumeAttempted {
		merged.AutoResume = next.AutoResume
	}
	return merged
}

func cloneTurnRecord(record TurnRecord) TurnRecord {
	cloned := record
	cloned.MemoryVerification = cloneMemoryVerificationGrant(record.MemoryVerification)
	if record.Delivery != nil {
		delivery := *record.Delivery
		delivery.AttachmentIDs = slices.Clone(delivery.AttachmentIDs)
		delivery.References = slices.Clone(delivery.References)
		cloned.Delivery = &delivery
	}
	if record.Capabilities != nil {
		summary := record.Capabilities.Clone()
		cloned.Capabilities = &summary
	}
	if record.CompletedAt != nil {
		completedAt := *record.CompletedAt
		cloned.CompletedAt = &completedAt
	}
	if record.Envelope != nil {
		envelope := record.Envelope.Normalized()
		cloned.Envelope = &envelope
	}
	if len(record.Injections) > 0 {
		cloned.Injections = append([]message.Envelope{}, record.Injections...)
	}
	return cloned
}

func cloneTurnRecords(records []TurnRecord) []TurnRecord {
	out := make([]TurnRecord, len(records))
	for i, record := range records {
		out[i] = cloneTurnRecord(record)
	}
	return out
}

func trimTurnRecords(records []TurnRecord, limit int) []TurnRecord {
	if limit <= 0 || len(records) <= limit {
		return records
	}
	return append([]TurnRecord{}, records[len(records)-limit:]...)
}

func turnRecordIndex(records []TurnRecord, turnID string) int {
	for i := range records {
		if records[i].ID == turnID {
			return i
		}
	}
	return -1
}

func isTerminalTurnStatus(status string) bool {
	switch status {
	case "running", "canceling":
		return false
	default:
		return true
	}
}

func canRetryTurnStatus(status string) bool {
	switch strings.TrimSpace(status) {
	case "canceled", "error", "interrupted":
		return true
	default:
		return false
	}
}

func canResumeTurnStatus(status string) bool {
	return strings.TrimSpace(status) == "interrupted"
}

func turnSummary(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= 160 {
		return text
	}
	return string(runes[:160])
}
