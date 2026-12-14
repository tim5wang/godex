package workcontext

import (
	"context"
	"fmt"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/identity"
)

// ArchitectureDeliveryCard projects a stored preview into a desktop card.
type ArchitectureDeliveryCard struct {
	SchemaVersion int                  `json:"schema_version"`
	Component     string               `json:"component"`
	Summary       string               `json:"summary"`
	Evidence      protocol.DeliveryRef `json:"evidence"`
	Status        string               `json:"status"`
	Revision      int                  `json:"revision"`
	ExpiresAt     string               `json:"expires_at"`
}

func architectureDeliveryCard(contextID, previewID, status, expires string, revision int) *ArchitectureDeliveryCard {
	switch status {
	case "committed":
		revision++
	case "withdrawn":
		revision += 2
	}
	return &ArchitectureDeliveryCard{SchemaVersion: 1, Component: "form", Summary: fmt.Sprintf("Architecture draft · revision %d", revision),
		Evidence: protocol.DeliveryRef{Kind: "architecture_preview", ResourceID: contextID, ID: previewID},
		Status:   status, Revision: revision, ExpiresAt: expires}
}

func (s *Store) ArchitectureDeliveries(ctx context.Context, principal identity.Principal, resource identity.Resource, now time.Time) ([]ArchitectureDeliveryCard, error) {
	actor := identity.Actor{Principal: principal, NodeID: resource.NodeID}
	if decision := identity.AuthorizeOperation(actor, identity.ArchitectureRead, resource, "", 0, now); !decision.Allowed {
		return nil, architectureDenial(decision)
	}
	var owner string
	if err := s.db.QueryRowContext(ctx, "SELECT owner_id FROM wc_contexts WHERE tenant_id=? AND id=? AND owner_id=?",
		resource.TenantID, resource.ID, resource.OwnerID).Scan(&owner); err != nil {
		return nil, notFound(err)
	}
	current, err := readArchitecture(ctx, s.db, resource.TenantID, resource.OwnerID, resource.ID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id,base_revision,expires_at,CASE WHEN withdrawn_json<>'' THEN 'withdrawn'
			WHEN committed_json<>'' THEN 'committed' ELSE 'draft' END
		FROM wc_architecture_changes WHERE tenant_id=? AND owner_id=? AND context_id=? AND node_id=?
		ORDER BY rowid DESC LIMIT 12`, resource.TenantID, resource.OwnerID, resource.ID, resource.NodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ArchitectureDeliveryCard, 0, 12)
	for rows.Next() {
		var id, expires, status string
		var revision int
		if err := rows.Scan(&id, &revision, &expires, &status); err != nil {
			return nil, err
		}
		out = append(out, *architectureDeliveryCard(resource.ID, id, draftStatus(status, revision, current.Revision, expires, now), expires, revision))
	}
	return out, rows.Err()
}

// Draft statuses. A draft that can no longer be published is one of TWO states, and
// conflating them sent an operator down the wrong path: `stale` means the blueprint
// moved on (a revision conflict — publishing would overwrite someone else's work),
// `expired` means only its review window closed (nothing changed, nothing conflicts).
// The fix differs — redraw vs. ask again — so the states stay distinct.
const (
	draftStatusDraft   = "draft"
	draftStatusStale   = "stale"
	draftStatusExpired = "expired"
)

// draftStatus reports whether a saved draft can still be published.
//
// "stale" is reserved for a version conflict: the blueprint has a newer revision than
// the one this draft was drawn on. "expired" is a closed review window with the
// revision untouched. Reporting an expiry as "stale" told an operator the draft was
// "based on an older blueprint" when the blueprint's revision had never moved.
func draftStatus(status string, base, current int, expires string, now time.Time) string {
	if status != draftStatusDraft {
		return status
	}
	if base != current {
		return draftStatusStale
	}
	deadline, err := time.Parse(time.RFC3339Nano, expires)
	if err != nil || !now.Before(deadline) {
		return draftStatusExpired
	}
	return status
}

// DiscardArchitecturePreview removes a draft that was never published. A published draft is
// kept: its row holds the receipt a withdraw restores from.
func (s *Store) DiscardArchitecturePreview(ctx context.Context, principal identity.Principal, resource identity.Resource, previewID string, now time.Time) error {
	actor := identity.Actor{Principal: principal, NodeID: resource.NodeID}
	if decision := identity.AuthorizeOperation(actor, identity.ArchitectureCommit, resource, previewID, 0, now); !decision.Allowed {
		return architectureDenial(decision)
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM wc_architecture_changes
		WHERE id=? AND tenant_id=? AND context_id=? AND owner_id=? AND node_id=? AND committed_json=''`,
		previewID, resource.TenantID, resource.ID, resource.OwnerID, resource.NodeID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: draft not found or already published", ErrConflict)
	}
	return nil
}
