package templates

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestTemplateDraftPreservesRevisionAndReplaysApproval(t *testing.T) {
	dir := t.TempDir()
	manager := NewManager(dir, filepath.Join(dir, "skills"))
	owner := TemplateDraftOwner{TenantID: "tenant", UserID: "owner", NodeID: "node"}
	template := AgentTemplate{ID: "review-queue", Name: "Queue reviewer", Tools: []string{"read_file"}}
	if err := manager.Save(template); err != nil {
		t.Fatal(err)
	}
	before, err := manager.InspectForDraft(template.ID)
	if err != nil {
		t.Fatal(err)
	}
	input := TemplateDraftInput{SchemaVersion: TemplateDraftSchemaVersion, IfRevision: before.Revision, Template: before.Template}
	input.Template.StepTaskActions = []string{"read_file"}
	if _, err := manager.CreateDraft(owner, "session", "turn", input); !errors.Is(err, ErrTemplateDraftInvalid) {
		t.Fatalf("widening existing Step actions = %v", err)
	}
	input.Template.StepTaskActions = nil
	input.Template.Name = "Reviewed queue template"
	draft, err := manager.CreateDraft(owner, "session", "turn", input)
	if err != nil || draft.Before == nil || draft.Before.Revision != before.Revision || draft.Published != nil {
		t.Fatalf("draft = %+v, %v", draft, err)
	}
	if current, err := manager.InspectForDraft(template.ID); err != nil || current.Revision != before.Revision {
		t.Fatalf("proposal changed live template = %+v, %v", current, err)
	}
	validate := func(AgentTemplate) error { return nil }
	peer := owner
	peer.UserID = "peer"
	if _, err := manager.ApproveDraft(peer, draft.ID, validate); !errors.Is(err, ErrTemplateDraftNotFound) {
		t.Fatalf("peer approval = %v", err)
	}
	reopened := NewManager(dir, filepath.Join(dir, "skills"))
	first, err := reopened.ApproveDraft(owner, draft.ID, validate)
	if err != nil || first.Revision != draft.Proposed.Revision {
		t.Fatalf("approval = %+v, %v", first, err)
	}
	if err := manager.Save(template); err != nil {
		t.Fatal(err)
	}
	replay, err := manager.ApproveDraft(owner, draft.ID, validate)
	if err != nil || replay.Revision != first.Revision {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	current, err := manager.InspectForDraft(template.ID)
	if err != nil || current.Revision != before.Revision {
		t.Fatalf("replay overwrote a later edit = %+v, %v", current, err)
	}
}

func TestTemplateDraftRejectsStaleSchemasAndWiderCapabilities(t *testing.T) {
	manager := NewManager(t.TempDir(), t.TempDir())
	owner := TemplateDraftOwner{TenantID: "tenant", UserID: "owner", NodeID: "node"}
	template := AgentTemplate{ID: "scope-review", Name: "Read-only agent", Tools: []string{"read_file"}}
	for _, tc := range []struct {
		version int
		edit    func(*AgentTemplate)
	}{
		{version: 999, edit: func(*AgentTemplate) {}},
		{version: TemplateDraftSchemaVersion, edit: func(t *AgentTemplate) { t.Tools = []string{"bash"} }},
		{version: TemplateDraftSchemaVersion, edit: func(t *AgentTemplate) { t.Skills = []string{"missing-skill"} }},
		{version: TemplateDraftSchemaVersion, edit: func(t *AgentTemplate) { t.Engine = "acp:external" }},
	} {
		proposed := template
		tc.edit(&proposed)
		if _, err := manager.CreateDraft(owner, "session", "turn", TemplateDraftInput{
			SchemaVersion: tc.version, Template: proposed,
		}); !errors.Is(err, ErrTemplateDraftInvalid) {
			t.Fatalf("invalid proposal = %+v, %v", proposed, err)
		}
	}
	draft, err := manager.CreateDraft(owner, "session", "turn", TemplateDraftInput{
		SchemaVersion: TemplateDraftSchemaVersion, Template: template,
	})
	if err != nil {
		t.Fatal(err)
	}
	template.Name = "Created by operator"
	if err := manager.Save(template); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.ApproveDraft(owner, draft.ID, func(AgentTemplate) error { return nil }); !errors.Is(err, ErrTemplateDraftConflict) {
		t.Fatalf("stale proposal overwrote an existing template: %v", err)
	}
}

func TestTemplateDraftRecoversAnInterruptedApproval(t *testing.T) {
	dir := t.TempDir()
	manager := NewManager(dir, t.TempDir())
	owner := TemplateDraftOwner{UserID: "owner", NodeID: "node"}
	template := AgentTemplate{ID: "review", Name: "Reviewer", Engine: "acp:approved"}
	if err := manager.Save(template); err != nil {
		t.Fatal(err)
	}
	snapshot, err := manager.InspectForDraft(template.ID)
	if err != nil {
		t.Fatal(err)
	}
	input := TemplateDraftInput{SchemaVersion: TemplateDraftSchemaVersion, IfRevision: snapshot.Revision, Template: snapshot.Template}
	input.Template.Engine = "acp:other"
	if _, err := manager.CreateDraft(owner, "session", "turn", input); !errors.Is(err, ErrTemplateDraftInvalid) {
		t.Fatalf("switching existing template to a different tool surface = %v", err)
	}
	input.Template.Engine = template.Engine
	input.Template.Name = "Updated reviewer"
	draft, err := manager.CreateDraft(owner, "session", "turn", input)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate process exit after writing the template and before saving the receipt.
	validate := func(AgentTemplate) error { return nil }
	if err := manager.publishDraft(&draft, draft.Before, validate); err != nil {
		t.Fatal(err)
	}
	reopened := NewManager(dir, t.TempDir())
	recovered, err := reopened.ApproveDraft(owner, draft.ID, func(AgentTemplate) error {
		t.Fatal("recovery tried to republish")
		return nil
	})
	if err != nil || recovered.Revision != draft.Proposed.Revision {
		t.Fatalf("recovered approval = %+v, %v", recovered, err)
	}
	stored, err := reopened.GetDraft(owner, draft.ID)
	if err != nil || stored.Published == nil || stored.ApprovedAt == nil || !stored.ApprovedAt.Equal(*draft.ApprovedAt) {
		t.Fatalf("recovered draft = %+v, %v", stored, err)
	}
}
