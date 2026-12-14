package workcontext

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/identity"
)

var ErrArchitectureDenied = errors.New("work context: architecture operation denied")
var ErrArchitectureRevisionRequired = errors.New("work context: if_revision is required for architecture replacement")

// architecturePreviewTTL bounds how long a saved draft may be published.
//
// Extended from 30 minutes to 8 hours (one working day) because 30 minutes expired a
// draft while its author was away from the screen, and the resulting failure LOOKED
// like a version conflict — the report that started this was exactly that.
//
// Extending it is safe, and that is why it was chosen over adding a reminder
// scheduler: the TTL is NOT the correctness guard. `applyArchitectureChange` re-checks
// `current.Revision != revision` and refuses with a conflict, so a draft that outlives
// its TTL can never overwrite a newer blueprint. The TTL only bounds how long an
// un-actioned proposal sits around to be published; the CAS bound is what protects the
// document. A proactive reminder would need a scheduler plus a notification channel for
// a deadline that no longer needs one, so the UI instead shows the remaining time and
// warns when the window is nearly closed (workDesktop.blueprintDraftExpiresIn).
const architecturePreviewTTL = 8 * time.Hour

type ArchitectureCommand struct {
	Action         identity.Action `json:"-"`
	IfRevision     *int            `json:"if_revision,omitempty"`
	Draft          *Architecture   `json:"draft,omitempty"`
	PreviewID      string          `json:"preview_id,omitempty"`
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	DeliverySchema *int            `json:"delivery_schema_version,omitempty"`
}

type ArchitectureResult struct {
	Architecture  Architecture              `json:"architecture"`
	PreviewID     string                    `json:"preview_id,omitempty"`
	BaseRevision  int                       `json:"base_revision"`
	ExpiresAt     string                    `json:"expires_at,omitempty"`
	PreviewStatus string                    `json:"preview_status,omitempty"`
	Replayed      bool                      `json:"replayed,omitempty"`
	Delivery      *ArchitectureDeliveryCard `json:"delivery,omitempty"`
}

// ArchitectureAudit is stored with the official desktop event and receipt.
type ArchitectureAudit struct {
	Action        identity.Action `json:"action"`
	ActorID       string          `json:"actor_id"`
	NodeID        string          `json:"node_id"`
	SessionID     string          `json:"session_id,omitempty"`
	TurnID        string          `json:"turn_id,omitempty"`
	GrantID       string          `json:"grant_id,omitempty"`
	PreviewID     string          `json:"preview_id,omitempty"`
	BaseRevision  int             `json:"base_revision"`
	Revision      int             `json:"revision"`
	Unconditional bool            `json:"unconditional,omitempty"`
}

type architectureChange struct {
	sessionID, before, proposal, expiresAt   string
	commitKey, committed, undoKey, withdrawn string
	baseRevision                             int
}

// RunArchitecture checks the current binding and writes revisions and receipts
// in the same transaction. The resource and actor come from the calling adapter.
func (s *Store) RunArchitecture(ctx context.Context, actor identity.Actor, resource identity.Resource, command ArchitectureCommand, now time.Time) (ArchitectureResult, identity.Decision, error) {
	if err := validateArchitectureCommand(resource, command); err != nil {
		return ArchitectureResult{}, identity.Decision{}, err
	}
	decision := identity.AuthorizeOperation(actor, identity.ArchitectureRead, resource, "", 0, now)
	if !decision.Allowed {
		return ArchitectureResult{}, decision, architectureDenial(decision)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ArchitectureResult{}, decision, err
	}
	defer tx.Rollback()
	desktop, err := getContextTx(ctx, tx, resource.TenantID, resource.OwnerID, resource.ID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			decision = identity.Denied(identity.ReasonResourceNotFound)
		}
		return ArchitectureResult{}, decision, err
	}
	if actor.SessionID != "" {
		if err := loadArchitectureRole(ctx, tx, resource, &actor, false, time.Time{}); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				decision = identity.Denied(identity.ReasonBindingChanged)
				err = architectureDenial(decision)
			}
			return ArchitectureResult{}, decision, err
		}
	}
	current, err := readArchitecture(ctx, tx, resource.TenantID, resource.OwnerID, resource.ID)
	if err != nil {
		return ArchitectureResult{}, decision, err
	}
	if command.Action == identity.ArchitectureRead {
		return ArchitectureResult{Architecture: current, BaseRevision: current.Revision}, decision, nil
	}
	if desktop.Status == statusArchived {
		return ArchitectureResult{}, decision, ErrArchived
	}
	if command.Action == identity.ArchitectureReplace {
		decision = identity.AuthorizeOperation(actor, command.Action, resource, "", current.Revision, now)
		if !decision.Allowed {
			return ArchitectureResult{}, decision, architectureDenial(decision)
		}
		result, err := replaceArchitecture(ctx, tx, actor, resource, command, current.Revision, now)
		return result, decision, err
	}
	if command.Action == identity.ArchitecturePreview {
		decision = identity.AuthorizeOperation(actor, command.Action, resource, "", current.Revision, now)
		if !decision.Allowed {
			return ArchitectureResult{}, decision, architectureDenial(decision)
		}
		result, err := previewArchitecture(ctx, tx, actor, resource, command, current, now)
		return result, decision, err
	}
	return finishArchitecture(ctx, tx, actor, resource, command, current, now)
}

func validateArchitectureCommand(resource identity.Resource, command ArchitectureCommand) error {
	if strings.TrimSpace(resource.ID) == "" {
		return fmt.Errorf("%w: desktop id is required", ErrInvalid)
	}
	switch command.Action {
	case identity.ArchitectureRead:
		return nil
	case identity.ArchitecturePreview:
		if command.IfRevision == nil || *command.IfRevision < 0 || command.Draft == nil {
			return fmt.Errorf("%w: preview requires if_revision and draft", ErrInvalid)
		}
	case identity.ArchitectureReplace:
		if command.Draft == nil || (command.IfRevision != nil && *command.IfRevision < 0) {
			return fmt.Errorf("%w: replacement requires a document and a nonnegative if_revision when supplied", ErrInvalid)
		}
	case identity.ArchitectureCommit, identity.ArchitectureWithdraw:
		if strings.TrimSpace(command.PreviewID) == "" || len(command.PreviewID) > 128 ||
			strings.TrimSpace(command.IdempotencyKey) == "" || len(command.IdempotencyKey) > 128 {
			return fmt.Errorf("%w: preview_id and idempotency_key are required", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: unknown architecture operation", ErrInvalid)
	}
	return nil
}

func replaceArchitecture(ctx context.Context, tx *sql.Tx, actor identity.Actor, resource identity.Resource, command ArchitectureCommand, revision int, now time.Time) (ArchitectureResult, error) {
	if command.IfRevision != nil && *command.IfRevision != revision {
		return ArchitectureResult{}, architectureRevisionConflict(*command.IfRevision, revision)
	}
	arch, err := normalizeArchitecture(*command.Draft)
	if err != nil {
		return ArchitectureResult{}, err
	}
	saved, err := writeArchitectureTx(ctx, tx, resource.TenantID, resource.OwnerID, resource.ID, revision, arch, formatStamp(now))
	if err != nil {
		return ArchitectureResult{}, err
	}
	audit := ArchitectureAudit{
		Action: command.Action, ActorID: actor.Principal.UserID, NodeID: resource.NodeID,
		BaseRevision: revision, Revision: saved.Revision, Unconditional: command.IfRevision == nil,
	}
	if err := updateEventDetailTx(ctx, tx, resource.TenantID, resource.ID, fmt.Sprintf("architecture:%d", audit.Revision), EventDetail{Architecture: &audit}); err != nil {
		return ArchitectureResult{}, err
	}
	return ArchitectureResult{Architecture: saved, BaseRevision: revision}, tx.Commit()
}

func architectureDenial(decision identity.Decision) error {
	if decision.Reason == identity.ReasonCrossTenant || decision.Reason == identity.ReasonNotOwner {
		return ErrNotFound
	}
	return fmt.Errorf("%w: %s", ErrArchitectureDenied, decision.Reason)
}

// ArchitectureActionAllowed checks discovery and selection against the same
// live desktop role and resource policy used by the execution transaction.
func (s *Store) ArchitectureActionAllowed(ctx context.Context, actor identity.Actor, resource identity.Resource, action identity.Action, now time.Time) bool {
	if actor.SessionID == "" || (action != identity.ArchitectureRead && action != identity.ArchitecturePreview) {
		return false
	}
	if err := loadArchitectureRole(ctx, s.db, resource, &actor, action == identity.ArchitecturePreview, time.Time{}); err != nil {
		return false
	}
	return identity.AuthorizeOperation(actor, action, resource, "", 0, now).Allowed
}

// ArchitectureReviewAllowed requires a lead grant that has survived since
// the turn opened. Restoring a desktop or relinking the lead takes a new turn.
func (s *Store) ArchitectureReviewAllowed(ctx context.Context, actor identity.Actor, resource identity.Resource, startedAt, now time.Time) bool {
	if actor.SessionID == "" || startedAt.IsZero() || loadArchitectureRole(ctx, s.db, resource, &actor, true, startedAt) != nil {
		return false
	}
	return identity.AuthorizeOperation(actor, identity.ArchitecturePreview, resource, "", 0, now).Allowed
}

func loadArchitectureRole(ctx context.Context, db rowQueryer, resource identity.Resource, actor *identity.Actor, activeOnly bool, startedAt time.Time) error {
	stamp := ""
	if !startedAt.IsZero() {
		stamp = formatStamp(startedAt)
	}
	return db.QueryRowContext(ctx, `
		SELECT l.role FROM wc_session_bindings b
		JOIN wc_context_sessions l ON b.tenant_id=l.tenant_id AND b.context_id=l.context_id AND b.session_id=l.session_id
		JOIN wc_contexts c ON c.tenant_id=b.tenant_id AND c.id=b.context_id AND c.owner_id=b.owner_id
		WHERE b.tenant_id=? AND b.owner_id=? AND b.context_id=? AND b.session_id=? AND (NOT ? OR c.status<>?)
		AND (?='' OR (l.created_at<=? AND c.archived_at<?))`,
		resource.TenantID, resource.OwnerID, resource.ID, actor.SessionID, activeOnly, statusArchived, stamp, stamp, stamp).Scan(&actor.Role)
}

func previewArchitecture(ctx context.Context, tx *sql.Tx, actor identity.Actor, resource identity.Resource, command ArchitectureCommand, current Architecture, now time.Time) (ArchitectureResult, error) {
	if *command.IfRevision != current.Revision {
		return ArchitectureResult{}, architectureRevisionConflict(*command.IfRevision, current.Revision)
	}
	arch, err := normalizeArchitecture(*command.Draft)
	if err != nil {
		return ArchitectureResult{}, err
	}
	// Revisions and timestamps are assigned only when a document is published.
	arch.Revision, arch.UpdatedAt = 0, ""
	before, err := json.Marshal(current)
	if err != nil {
		return ArchitectureResult{}, err
	}
	proposal, err := json.Marshal(arch)
	if err != nil {
		return ArchitectureResult{}, err
	}
	id, expires := newID(), now.Add(architecturePreviewTTL).UTC().Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO wc_architecture_changes(id, tenant_id, context_id, owner_id, node_id, session_id,
			base_revision, before_json, proposal_json, expires_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, resource.TenantID, resource.ID, resource.OwnerID, resource.NodeID, actor.SessionID,
		current.Revision, string(before), string(proposal), expires)
	if err != nil {
		return ArchitectureResult{}, err
	}
	card := architectureDeliveryCard(resource.ID, id, "draft", expires, current.Revision)
	dedup := "architecture-preview:" + id
	if err := recordEventTx(ctx, tx, resource.TenantID, resource.ID, "architecture_delivery", "Architecture draft saved",
		"architecture-preview://"+id, dedup, formatStamp(now)); err != nil {
		return ArchitectureResult{}, err
	}
	if err := updateEventDetailTx(ctx, tx, resource.TenantID, resource.ID, dedup, EventDetail{Delivery: card}); err != nil {
		return ArchitectureResult{}, err
	}
	result := ArchitectureResult{Architecture: arch, PreviewID: id, BaseRevision: current.Revision, ExpiresAt: expires, Delivery: card}
	return result, tx.Commit()
}

func finishArchitecture(ctx context.Context, tx *sql.Tx, actor identity.Actor, resource identity.Resource, command ArchitectureCommand, current Architecture, now time.Time) (ArchitectureResult, identity.Decision, error) {
	change, err := readArchitectureChange(ctx, tx, resource, command.PreviewID)
	if err != nil {
		return ArchitectureResult{}, identity.Decision{}, err
	}
	undo := command.Action == identity.ArchitectureWithdraw
	revision := change.baseRevision
	if undo {
		revision++
	}
	if command.DeliverySchema != nil {
		if *command.DeliverySchema != 1 || command.IfRevision == nil {
			return ArchitectureResult{}, identity.Decision{}, fmt.Errorf("%w: delivery schema and revision are required", ErrInvalid)
		}
		if *command.IfRevision != revision {
			return ArchitectureResult{}, identity.Decision{}, architectureRevisionConflict(*command.IfRevision, revision)
		}
	}
	decision := identity.AuthorizeOperation(actor, command.Action, resource, command.PreviewID, revision, now)
	if !decision.Allowed {
		return ArchitectureResult{}, decision, architectureDenial(decision)
	}
	if actor.SessionID != "" && actor.SessionID != change.sessionID {
		decision = identity.Denied(identity.ReasonGrantMismatch)
		return ArchitectureResult{}, decision, architectureDenial(decision)
	}
	if !undo && change.committed == "" && actor.SessionID == "" && change.sessionID != "" {
		origin := identity.Actor{SessionID: change.sessionID}
		err := loadArchitectureRole(ctx, tx, resource, &origin, false, time.Time{})
		if errors.Is(err, sql.ErrNoRows) || (err == nil && origin.Role != "lead") {
			decision = identity.Denied(identity.ReasonBindingChanged)
			return ArchitectureResult{}, decision, architectureDenial(decision)
		}
		if err != nil {
			return ArchitectureResult{}, decision, err
		}
	}
	audit := ArchitectureAudit{
		Action: command.Action, ActorID: actor.Principal.UserID, NodeID: resource.NodeID,
		SessionID: actor.SessionID, TurnID: actor.TurnID, GrantID: decision.DelegationID,
		PreviewID: command.PreviewID, BaseRevision: revision,
	}
	result, err := applyArchitectureChange(ctx, tx, resource, command, current, change, audit, now)
	return result, decision, err
}

func readArchitectureChange(ctx context.Context, tx *sql.Tx, resource identity.Resource, id string) (architectureChange, error) {
	var change architectureChange
	err := tx.QueryRowContext(ctx, `
		SELECT session_id, base_revision, before_json, proposal_json, expires_at,
			commit_key, committed_json, withdraw_key, withdrawn_json
		FROM wc_architecture_changes WHERE id=? AND tenant_id=? AND context_id=? AND owner_id=? AND node_id=?`,
		id, resource.TenantID, resource.ID, resource.OwnerID, resource.NodeID).
		Scan(&change.sessionID, &change.baseRevision, &change.before, &change.proposal, &change.expiresAt,
			&change.commitKey, &change.committed, &change.undoKey, &change.withdrawn)
	return change, notFound(err)
}

// ReadArchitecturePreview returns the saved proposal for an authorized desktop owner.
// ExpiresAt records the publication deadline for the proposal.
func (s *Store) ReadArchitecturePreview(ctx context.Context, principal identity.Principal, resource identity.Resource, previewID string, now time.Time) (ArchitectureResult, error) {
	if resource.ID == "" || previewID == "" || len(previewID) > 128 {
		return ArchitectureResult{}, fmt.Errorf("%w: desktop and preview IDs are required", ErrInvalid)
	}
	actor := identity.Actor{Principal: principal, NodeID: resource.NodeID}
	if decision := identity.AuthorizeOperation(actor, identity.ArchitecturePreview, resource, "", 0, now); !decision.Allowed {
		return ArchitectureResult{}, architectureDenial(decision)
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ArchitectureResult{}, err
	}
	defer tx.Rollback()
	if _, err := getContextTx(ctx, tx, resource.TenantID, resource.OwnerID, resource.ID); err != nil {
		return ArchitectureResult{}, err
	}
	change, err := readArchitectureChange(ctx, tx, resource, previewID)
	if err != nil {
		return ArchitectureResult{}, err
	}
	status := "draft"
	switch {
	case change.withdrawn != "":
		status = "withdrawn"
	case change.committed != "":
		status = "committed"
	}
	if current, err := readArchitecture(ctx, tx, resource.TenantID, resource.OwnerID, resource.ID); err == nil {
		status = draftStatus(status, change.baseRevision, current.Revision, change.expiresAt, now)
	}
	result := ArchitectureResult{PreviewID: previewID, BaseRevision: change.baseRevision, ExpiresAt: change.expiresAt, PreviewStatus: status,
		Delivery: architectureDeliveryCard(resource.ID, previewID, status, change.expiresAt, change.baseRevision)}
	err = json.Unmarshal([]byte(change.proposal), &result.Architecture)
	return result, err
}

func applyArchitectureChange(ctx context.Context, tx *sql.Tx, resource identity.Resource, command ArchitectureCommand, current Architecture, change architectureChange, audit ArchitectureAudit, now time.Time) (ArchitectureResult, error) {
	revision := audit.BaseRevision
	undo := command.Action == identity.ArchitectureWithdraw
	result := ArchitectureResult{PreviewID: command.PreviewID, BaseRevision: revision}
	key, receipt, document := change.commitKey, change.committed, change.proposal
	if undo {
		key, receipt, document = change.undoKey, change.withdrawn, change.before
	}
	if receipt != "" {
		if key != command.IdempotencyKey {
			return ArchitectureResult{}, fmt.Errorf("%w: operation already applied", ErrConflict)
		}
		result.Replayed = true
		err := json.Unmarshal([]byte(receipt), &result.Architecture)
		return result, err
	}
	if undo && change.committed == "" {
		return ArchitectureResult{}, fmt.Errorf("%w: preview has not been committed", ErrConflict)
	}
	if !undo {
		expires, err := time.Parse(time.RFC3339Nano, change.expiresAt)
		if err != nil || !now.Before(expires) {
			return ArchitectureResult{}, fmt.Errorf("%w: preview expired", ErrConflict)
		}
	}
	if current.Revision != revision {
		return ArchitectureResult{}, architectureRevisionConflict(revision, current.Revision)
	}
	var arch Architecture
	if err := json.Unmarshal([]byte(document), &arch); err != nil {
		return ArchitectureResult{}, err
	}
	arch, err := normalizeArchitecture(arch)
	if err != nil {
		return ArchitectureResult{}, err
	}
	saved, err := writeArchitectureTx(ctx, tx, resource.TenantID, resource.OwnerID, resource.ID, revision, arch, formatStamp(now))
	if err != nil {
		return ArchitectureResult{}, err
	}
	if err := saveArchitectureReceipt(ctx, tx, resource, command, saved, undo); err != nil {
		return ArchitectureResult{}, err
	}
	audit.Revision = saved.Revision
	if err := updateEventDetailTx(ctx, tx, resource.TenantID, resource.ID, fmt.Sprintf("architecture:%d", audit.Revision), EventDetail{Architecture: &audit}); err != nil {
		return ArchitectureResult{}, err
	}
	result.Architecture = saved
	return result, tx.Commit()
}

func saveArchitectureReceipt(ctx context.Context, tx *sql.Tx, resource identity.Resource, command ArchitectureCommand, saved Architecture, undo bool) error {
	raw, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	// Only literals select SQL columns. A reused key for another preview
	// must roll back both the revision and the event inserted above.
	keyColumn, receiptColumn := "commit_key", "committed_json"
	if undo {
		keyColumn, receiptColumn = "withdraw_key", "withdrawn_json"
	}
	var other string
	lookup := "SELECT id FROM wc_architecture_changes WHERE tenant_id=? AND context_id=? AND owner_id=? AND " + keyColumn + "=?"
	err = tx.QueryRowContext(ctx, lookup, resource.TenantID, resource.ID, resource.OwnerID, command.IdempotencyKey).Scan(&other)
	if err == nil && other != command.PreviewID {
		return fmt.Errorf("%w: idempotency key belongs to another preview", ErrConflict)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE wc_architecture_changes SET "+keyColumn+"=?, "+receiptColumn+"=? WHERE id=?",
		command.IdempotencyKey, string(raw), command.PreviewID)
	return err
}

func architectureRevisionConflict(expected, current int) error {
	return fmt.Errorf("%w: expected architecture revision %d, current %d", ErrConflict, expected, current)
}
