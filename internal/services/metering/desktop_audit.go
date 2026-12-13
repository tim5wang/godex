// godex-feature: metering
// 远程桌面看屏会话的会话级审计（安全约束②）：谁/何时/哪个节点/哪个会话/何时结束。
// 入口：relay.DesktopVNC 的 AuditRecorder 回调（cmd/godex 装配）
//
// forward_audit 表只记 target，无法回答一次「屏幕会话」的开始与结束，因此单开一张表。
// 与 relay_usage / forward_audit 一样只记元数据，**不记任何画面、口令或字节内容**。
package metering

import (
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/platform/logger"
)

// DesktopSessionRecord is one remote-desktop viewing session. It is the stored
// form of relay.DesktopAudit; declared here rather than imported so this package
// keeps no dependency on the relay package (same shape as ForwardAuditRecord).
//
// EndedAt is empty for the START record and set for the END record: one session
// therefore produces two writes to the same row, which is what makes "started at
// T1, ended at T2, node N, session S" answerable with a single query.
type DesktopSessionRecord struct {
	SessionID string `json:"session_id"`
	TenantID  string `json:"tenant_id,omitempty"`
	UserID    string `json:"user_id,omitempty"`
	NodeID    string `json:"node_id"`
	// Target is the RFB endpoint on the node (127.0.0.1:5900 for macOS Screen
	// Sharing). Carries no credential.
	Target  string `json:"target,omitempty"`
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
	// At is when the session was created (or the attempt was refused).
	At string `json:"at"`
	// EndedAt is set by the END record; empty means "still open".
	EndedAt string `json:"ended_at,omitempty"`
	// Outcome explains how the session finished (client closed, node closed,
	// server shutdown, ...). Empty while open.
	Outcome string `json:"outcome,omitempty"`
}

// RecordDesktopSession writes one session audit event.
//
// A START record inserts a row; an END record updates the row with the same
// session id. An END that finds no row (a refused attempt, or a store write that
// failed at start) inserts a row carrying the end time only, so a session that
// ever existed cannot be invisible in the trail.
//
// Both writes are conflict-safe on purpose. A session reports SEVERAL events
// under one id (created → opened → refused at the dial → ended), so an INSERT
// that assumed "this id is new" aborted the whole write with "UNIQUE constraint
// failed: desktop_session_audit.session_id" and the refusal — the one event this
// table exists for — was lost while the log line was the only trace. The unique
// index stays (one session, one row); it is the writers that must arrive twice.
func (s *Service) RecordDesktopSession(record DesktopSessionRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sessionID := strings.TrimSpace(record.SessionID)
	if sessionID == "" {
		return fmt.Errorf("record desktop session: empty session id")
	}
	allowed := 0
	if record.Allowed {
		allowed = 1
	}
	at := strings.TrimSpace(record.At)
	if at == "" {
		at = s.now().UTC().Format(time.RFC3339Nano)
	}
	reason := strings.TrimSpace(record.Reason)
	outcome := strings.TrimSpace(record.Outcome)
	endedAt := strings.TrimSpace(record.EndedAt)
	if endedAt == "" {
		// A session-start (or state-change) event. A second report under the same
		// id refreshes the decision instead of failing, so a refusal recorded here
		// still lands even when the row was opened moments earlier.
		_, err := s.db.Exec(
			`INSERT INTO desktop_session_audit (session_id, at, tenant_id, user_id, node_id, target, allowed, reason, outcome)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(session_id) DO UPDATE SET
			   allowed = excluded.allowed,
			   reason  = CASE WHEN excluded.reason = '' THEN desktop_session_audit.reason ELSE excluded.reason END`,
			sessionID, at,
			strings.TrimSpace(record.TenantID), strings.TrimSpace(record.UserID), strings.TrimSpace(record.NodeID),
			strings.TrimSpace(record.Target), allowed, reason, "",
		)
		if err != nil {
			return fmt.Errorf("record desktop session start: %w", err)
		}
		return nil
	}

	// A closing event carries the final decision, not just the end time: a session
	// refused at the dial must end up as allowed=0 with the reason that refused it,
	// otherwise the row reads as a successful view that finished early.
	result, err := s.db.Exec(
		`UPDATE desktop_session_audit
		    SET allowed  = ?,
		        reason   = CASE WHEN ? = '' THEN reason ELSE ? END,
		        ended_at = ?,
		        outcome  = ?
		  WHERE session_id = ? AND ended_at = ''`,
		allowed, reason, reason, endedAt, outcome, sessionID,
	)
	if err != nil {
		return fmt.Errorf("record desktop session end: %w", err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected > 0 {
		return nil
	}
	// No open row to close: write a self-contained record rather than losing the
	// fact that this session ended. The conflict clause covers a second closing
	// event for an already-closed session: the latest state wins, nothing aborts.
	_, err = s.db.Exec(
		`INSERT INTO desktop_session_audit (session_id, at, tenant_id, user_id, node_id, target, allowed, reason, outcome, ended_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(session_id) DO UPDATE SET
		   allowed  = excluded.allowed,
		   reason   = CASE WHEN excluded.reason = '' THEN desktop_session_audit.reason ELSE excluded.reason END,
		   outcome  = excluded.outcome,
		   ended_at = excluded.ended_at`,
		sessionID, at,
		strings.TrimSpace(record.TenantID), strings.TrimSpace(record.UserID), strings.TrimSpace(record.NodeID),
		strings.TrimSpace(record.Target), allowed, reason, outcome, endedAt,
	)
	if err != nil {
		return fmt.Errorf("record desktop session end: %w", err)
	}
	return nil
}

// RecordDesktopSessionQuiet is RecordDesktopSession for the request path: a store
// failure is logged instead of failing the user's request (same trade-off
// RecordQuiet documents). The failure is still visible in the log, so a broken
// audit trail cannot be silent.
func (s *Service) RecordDesktopSessionQuiet(record DesktopSessionRecord) {
	if s == nil {
		return
	}
	if err := s.RecordDesktopSession(record); err != nil {
		logger.Warnf("metering: %v", err)
	}
}

// DesktopSessions returns one tenant's viewing sessions since the given time,
// newest first. limit <= 0 applies a bounded default (a security review list must
// not grow with retention).
func (s *Service) DesktopSessions(tenantID string, since time.Time, limit int) ([]DesktopSessionRecord, error) {
	return s.desktopSessions(`WHERE tenant_id = ? AND at >= ?`, limit, strings.TrimSpace(tenantID), since.UTC().Format(time.RFC3339Nano))
}

// AllDesktopSessions returns every tenant's viewing sessions (the operator's
// cross-tenant view), newest first.
func (s *Service) AllDesktopSessions(since time.Time, limit int) ([]DesktopSessionRecord, error) {
	return s.desktopSessions(`WHERE at >= ?`, limit, since.UTC().Format(time.RFC3339Nano))
}

// desktopSessions runs the shared read for an optional predicate.
func (s *Service) desktopSessions(whereClause string, limit int, args ...any) ([]DesktopSessionRecord, error) {
	if limit <= 0 {
		limit = 200
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	query := `SELECT session_id, at, tenant_id, user_id, node_id, target, allowed, reason, outcome, ended_at
		FROM desktop_session_audit ` + whereClause + ` ORDER BY at DESC, id DESC LIMIT ?`
	rows, err := s.db.Query(query, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("read desktop session audit: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []DesktopSessionRecord{}
	for rows.Next() {
		var item DesktopSessionRecord
		var allowed int
		if err := rows.Scan(&item.SessionID, &item.At, &item.TenantID, &item.UserID, &item.NodeID,
			&item.Target, &allowed, &item.Reason, &item.Outcome, &item.EndedAt); err != nil {
			return nil, fmt.Errorf("scan desktop session audit: %w", err)
		}
		item.Allowed = allowed != 0
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read desktop session audit: %w", err)
	}
	return out, nil
}
