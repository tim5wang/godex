package identity

import (
	"context"
	"time"
)

type Action string

const (
	ArchitectureRead     Action = "architecture.read"
	ArchitecturePreview  Action = "architecture.preview"
	ArchitectureCommit   Action = "architecture.commit"
	ArchitectureWithdraw Action = "architecture.withdraw"
	ArchitectureReplace  Action = "architecture.replace"
)

// Resource identifies the actual storage and ownership boundary.
type Resource struct {
	NodeID   string
	TenantID string
	OwnerID  string
	ID       string
}

// Actor is assembled by the trusted adapter. A session actor acquires its
// current desktop role from the store at the time of the operation.
type Actor struct {
	Principal Principal
	NodeID    string
	SessionID string
	TurnID    string
	JobID     string
	Role      string
	Grant     *OperationGrant
}

// OperationGrant authorizes one revision-bound operation for one agent turn.
// A trusted host must supply the current grant, including any revocation.
type OperationGrant struct {
	ID, SessionID, TurnID, PreviewID string
	Action                           Action
	Resource                         Resource
	Revision                         int
	ExpiresAt, RevokedAt             time.Time
}

type operationGrantKey struct{}

func WithOperationGrant(ctx context.Context, grant OperationGrant) context.Context {
	return context.WithValue(ctx, operationGrantKey{}, grant)
}

func OperationGrantFromContext(ctx context.Context) *OperationGrant {
	grant, ok := ctx.Value(operationGrantKey{}).(OperationGrant)
	if !ok {
		return nil
	}
	return &grant
}

const (
	ReasonNotOwner         = "not_owner"
	ReasonWrongNode        = "wrong_node"
	ReasonReadOnlyActor    = "read_only_actor"
	ReasonWrongRole        = "wrong_role"
	ReasonResourceNotFound = "resource_not_found"
	ReasonGrantRequired    = "grant_required"
	ReasonGrantInactive    = "grant_inactive"
	ReasonGrantMismatch    = "grant_mismatch"
	ReasonUnknownAction    = "unknown_action"
	ReasonBindingChanged   = "binding_changed"
)

func AuthorizeOperation(actor Actor, action Action, resource Resource, previewID string, revision int, now time.Time) Decision {
	decision := operationDecision(actor, action, resource, previewID, revision, now)
	decision.TenantID = actor.Principal.TenantID
	decision.UserID = actor.Principal.UserID
	decision.Method = actor.Principal.AuthMethod
	return decision
}

func operationDecision(actor Actor, action Action, resource Resource, previewID string, revision int, now time.Time) Decision {
	p := actor.Principal
	switch {
	case !p.Valid():
		return Denied(ReasonNoPrincipal)
	case p.TenantID != resource.TenantID:
		return Denied(ReasonCrossTenant)
	case p.UserID != resource.OwnerID:
		return Denied(ReasonNotOwner)
	case resource.NodeID == "" || actor.NodeID != resource.NodeID:
		return Denied(ReasonWrongNode)
	}
	switch action {
	case ArchitectureRead:
		return AllowedDecision(ReasonAllowed)
	case ArchitecturePreview, ArchitectureCommit, ArchitectureWithdraw, ArchitectureReplace:
	default:
		return Denied(ReasonUnknownAction)
	}
	if p.Kind == KindWatch || p.Kind == KindNode || p.Kind == KindBizKey || p.Kind == KindProxyKey {
		return Denied(ReasonReadOnlyActor)
	}
	if actor.SessionID == "" && actor.JobID == "" {
		return AllowedDecision(ReasonAllowed)
	}
	if action == ArchitectureReplace {
		return Denied(ReasonGrantRequired)
	}
	if actor.Role != "lead" || actor.TurnID == "" || actor.JobID != "" {
		return Denied(ReasonWrongRole)
	}
	if action == ArchitecturePreview {
		return AllowedDecision(ReasonAllowed)
	}
	grant := actor.Grant
	if grant == nil || grant.ID == "" {
		return Denied(ReasonGrantRequired)
	}
	if !grant.RevokedAt.IsZero() || !now.Before(grant.ExpiresAt) {
		return Denied(ReasonGrantInactive)
	}
	if grant.Action != action || grant.Resource != resource || grant.Revision != revision ||
		grant.PreviewID != previewID || grant.SessionID != actor.SessionID || grant.TurnID != actor.TurnID {
		return Denied(ReasonGrantMismatch)
	}
	decision := AllowedDecision(ReasonAllowed)
	decision.DelegationID = grant.ID
	return decision
}
