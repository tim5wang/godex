package identity

import (
	"testing"
	"time"
)

func TestDesktopArchitectureOperationPolicy(t *testing.T) {
	now := time.Date(2026, time.November, 22, 12, 0, 0, 0, time.UTC)
	resource := Resource{NodeID: "node", TenantID: "tenant", OwnerID: "owner", ID: "desktop"}
	owner := Actor{Principal: NewPrincipal("tenant", "owner", "", KindUser), NodeID: "node"}
	lead := owner
	lead.Role, lead.SessionID, lead.TurnID = "lead", "lead-session", "turn"
	grant := OperationGrant{ID: "grant", SessionID: lead.SessionID, TurnID: lead.TurnID, PreviewID: "preview",
		Action: ArchitectureCommit, Resource: resource, Revision: 2, ExpiresAt: now.Add(time.Minute)}
	device, peer, foreign, worker, job, wrongNode, expired, revoked, mismatch := owner, owner, owner, lead, lead, lead, lead, lead, lead
	device.Principal.Kind = KindWatch
	peer.Principal.UserID = "peer"
	foreign.Principal.TenantID = "other-tenant"
	worker.Role = "worker"
	job.JobID = "nested-job"
	wrongNode.NodeID = "other-node"
	expiredGrant, revokedGrant, mismatchedGrant := grant, grant, grant
	expiredGrant.ExpiresAt = now
	revokedGrant.RevokedAt = now.Add(-time.Second)
	mismatchedGrant.PreviewID = "other-preview"
	expired.Grant, revoked.Grant, mismatch.Grant = &expiredGrant, &revokedGrant, &mismatchedGrant
	granted := lead
	granted.Grant = OperationGrantFromContext(WithOperationGrant(t.Context(), grant))
	for _, test := range []struct {
		name   string
		actor  Actor
		action Action
		reason string
	}{
		{"owner commit", owner, ArchitectureCommit, ReasonAllowed},
		{"other owner", peer, ArchitectureRead, ReasonNotOwner},
		{"cross tenant", foreign, ArchitecturePreview, ReasonCrossTenant},
		{"device read", device, ArchitectureRead, ReasonAllowed},
		{"device write", device, ArchitectureCommit, ReasonReadOnlyActor},
		{"lead preview", lead, ArchitecturePreview, ReasonAllowed},
		{"lead without grant", lead, ArchitectureCommit, ReasonGrantRequired},
		{"lead with grant", granted, ArchitectureCommit, ReasonAllowed},
		{"worker read", worker, ArchitectureRead, ReasonAllowed},
		{"worker write", worker, ArchitecturePreview, ReasonWrongRole},
		{"nested job", job, ArchitectureCommit, ReasonWrongRole},
		{"expired grant", expired, ArchitectureCommit, ReasonGrantInactive},
		{"revoked grant", revoked, ArchitectureCommit, ReasonGrantInactive},
		{"wrong preview", mismatch, ArchitectureCommit, ReasonGrantMismatch},
		{"wrong node", wrongNode, ArchitectureRead, ReasonWrongNode},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := AuthorizeOperation(test.actor, test.action, resource, "preview", 2, now)
			if got.Reason != test.reason || got.Allowed != (test.reason == ReasonAllowed) {
				t.Fatalf("decision = %+v, want reason %s", got, test.reason)
			}
			if test.actor.Grant == granted.Grant && got.DelegationID != grant.ID {
				t.Fatalf("authorization lost grant identity: %+v", got)
			}
		})
	}
}
