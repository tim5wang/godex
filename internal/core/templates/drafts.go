package templates

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/platform/fsutil"
	"github.com/tim5wang/godex/internal/platform/processlock"
)

const TemplateDraftSchemaVersion = 1

var (
	ErrTemplateDraftNotFound = errors.New("template draft not found")
	ErrTemplateDraftConflict = errors.New("template draft conflict")
	ErrTemplateDraftInvalid  = errors.New("invalid template draft")
)

type TemplateDraftOwner struct {
	TenantID string `json:"tenant_id"`
	UserID   string `json:"user_id"`
	NodeID   string `json:"node_id"`
}

type TemplateDraftInput struct {
	SchemaVersion int           `json:"schema_version"`
	IfRevision    string        `json:"if_revision"`
	Template      AgentTemplate `json:"template"`
}

type TemplateSnapshot struct {
	Revision string        `json:"revision"`
	Template AgentTemplate `json:"template"`
}

type TemplateDraft struct {
	ID            string             `json:"id"`
	Owner         TemplateDraftOwner `json:"owner"`
	SessionID     string             `json:"session_id"`
	TurnID        string             `json:"turn_id"`
	SchemaVersion int                `json:"schema_version"`
	CreatedAt     time.Time          `json:"created_at"`
	Before        *TemplateSnapshot  `json:"before,omitempty"`
	Proposed      TemplateSnapshot   `json:"proposed"`
	Published     *TemplateSnapshot  `json:"published,omitempty"`
	ApprovedAt    *time.Time         `json:"approved_at,omitempty"`
}

// TemplateRevision hashes the resolved template, including its source.
func TemplateRevision(t AgentTemplate) string {
	raw, _ := json.Marshal(t)
	return templateDraftDigest(raw)
}

func templateDraftDigest(raw []byte) string {
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func (m *Manager) lockWrites() (*processlock.Lock, error) {
	lock, err := processlock.Acquire(filepath.Join(m.stateDir, "agent-templates", "write.lock"))
	if errors.Is(err, processlock.ErrLocked) {
		return nil, fmt.Errorf("%w: another template write is in progress", ErrTemplateDraftConflict)
	}
	return lock, err
}

func (m *Manager) currentTemplateSnapshot(id string) (*TemplateSnapshot, error) {
	all, err := m.List()
	if err != nil {
		return nil, err
	}
	for _, template := range all {
		if template.ID == id {
			return &TemplateSnapshot{Revision: TemplateRevision(template), Template: template}, nil
		}
	}
	return nil, nil
}

func (m *Manager) InspectForDraft(id string) (TemplateSnapshot, error) {
	snapshot, err := m.currentTemplateSnapshot(strings.TrimSpace(id))
	if err != nil {
		return TemplateSnapshot{}, err
	}
	if snapshot == nil {
		return TemplateSnapshot{}, ErrTemplateDraftNotFound
	}
	return *snapshot, nil
}

func (m *Manager) CreateDraft(owner TemplateDraftOwner, sessionID, turnID string, input TemplateDraftInput) (TemplateDraft, error) {
	if input.SchemaVersion != TemplateDraftSchemaVersion || owner.UserID == "" || owner.NodeID == "" || sessionID == "" || turnID == "" {
		return TemplateDraft{}, fmt.Errorf("%w: schema version, origin and owner are required", ErrTemplateDraftInvalid)
	}
	t, err := normalizeTemplate(input.Template)
	if err != nil || t.ID != input.Template.ID || strings.TrimSpace(t.Name) == "" {
		return TemplateDraft{}, fmt.Errorf("%w: use a canonical ID, a name and supported Step actions", ErrTemplateDraftInvalid)
	}
	t.Source = SourceUser
	t.Engine = NormalizeEngineID(t.Engine)
	input.Template = t
	raw, err := json.Marshal([]any{owner, sessionID, turnID, input})
	if err != nil || len(raw) > 64<<10 {
		return TemplateDraft{}, fmt.Errorf("%w: proposal exceeds size limit", ErrTemplateDraftInvalid)
	}
	id := templateDraftDigest(raw)
	lock, err := m.lockWrites()
	if err != nil {
		return TemplateDraft{}, err
	}
	defer lock.Close()
	if existing, err := m.GetDraft(owner, id); err == nil {
		return existing, nil
	} else if !errors.Is(err, ErrTemplateDraftNotFound) {
		return TemplateDraft{}, err
	}
	current, err := m.currentTemplateSnapshot(t.ID)
	if err != nil {
		return TemplateDraft{}, err
	}
	if err := m.validateDraftAgainstCurrent(current, input.IfRevision, t); err != nil {
		return TemplateDraft{}, err
	}
	draft := TemplateDraft{
		ID: id, Owner: owner, SessionID: sessionID, TurnID: turnID,
		SchemaVersion: input.SchemaVersion, CreatedAt: time.Now().UTC(), Before: current,
		Proposed: TemplateSnapshot{Revision: TemplateRevision(t), Template: t},
	}
	return draft, m.writeDraft(draft)
}

func (m *Manager) validateDraftAgainstCurrent(current *TemplateSnapshot, expected string, next AgentTemplate) error {
	var allowed AgentTemplate
	if current != nil {
		if current.Template.IsBuiltIn() {
			return fmt.Errorf("%w: built-in and package templates are read-only", ErrTemplateDraftInvalid)
		}
		if current.Revision != expected {
			return fmt.Errorf("%w: the template changed since inspection", ErrTemplateDraftConflict)
		}
		allowed = current.Template
		if NormalizeEngineID(next.Engine) != NormalizeEngineID(allowed.Engine) {
			return fmt.Errorf("%w: an existing template keeps its configured engine", ErrTemplateDraftInvalid)
		}
	} else if expected != "" {
		return fmt.Errorf("%w: the previous template is unavailable", ErrTemplateDraftConflict)
	} else {
		allowed.Tools = StepReadActions()
		allowed.StepTaskActions = allowed.Tools
		allowed.Skills = next.Skills
	}
	if err := validateDraftPermissions(allowed, next); err != nil {
		return err
	}
	for _, skill := range next.Skills {
		if skill == "" || skill == "." || skill == ".." || filepath.Base(skill) != skill || strings.ContainsAny(skill, "/\\") {
			return fmt.Errorf("%w: invalid skill name %q", ErrTemplateDraftInvalid, skill)
		}
	}
	if _, warnings := m.filterSkills(next); len(warnings) != 0 {
		return fmt.Errorf("%w: %s", ErrTemplateDraftInvalid, strings.Join(warnings, ", "))
	}
	return nil
}

func validateDraftPermissions(allowed, next AgentTemplate) error {
	for _, field := range []struct {
		name          string
		before, after []string
	}{
		{"bundles", allowed.Bundles, next.Bundles},
		{"tools", allowed.Tools, next.Tools},
		{"Step actions", allowed.StepTaskActions, next.StepTaskActions},
		{"skills", allowed.Skills, next.Skills},
		{"MCP servers", allowed.MCPServers, next.MCPServers},
		{"packages", allowed.Packages, next.Packages},
		{"write scope", allowed.WriteScope, next.WriteScope},
	} {
		for _, item := range field.after {
			if !slices.Contains(field.before, item) {
				return fmt.Errorf("%w: proposal adds %s entry %q that the base does not authorize", ErrTemplateDraftInvalid, field.name, item)
			}
		}
	}
	if (next.WriteEnabled && !allowed.WriteEnabled) || next.ProjectDir != allowed.ProjectDir {
		return fmt.Errorf("%w: proposal widens workspace authority", ErrTemplateDraftInvalid)
	}
	if NormalizeEngineID(next.Engine) != EngineDefault &&
		(len(next.Tools)+len(next.Bundles)+len(next.StepTaskActions)+len(next.MCPServers)+len(next.Packages) != 0 || next.WriteEnabled) {
		return fmt.Errorf("%w: external engines use their configured tool surface", ErrTemplateDraftInvalid)
	}
	return nil
}

func (m *Manager) GetDraft(owner TemplateDraftOwner, id string) (TemplateDraft, error) {
	if _, err := hex.DecodeString(id); err != nil || len(id) != sha256.Size*2 || owner.UserID == "" || owner.NodeID == "" {
		return TemplateDraft{}, ErrTemplateDraftNotFound
	}
	raw, err := os.ReadFile(m.draftPath(id))
	if os.IsNotExist(err) {
		return TemplateDraft{}, ErrTemplateDraftNotFound
	}
	if err != nil {
		return TemplateDraft{}, err
	}
	var draft TemplateDraft
	if err := json.Unmarshal(raw, &draft); err != nil {
		return TemplateDraft{}, err
	}
	if draft.Owner != owner || draft.ID != id {
		return TemplateDraft{}, ErrTemplateDraftNotFound
	}
	return draft, nil
}

func (m *Manager) ApproveDraft(owner TemplateDraftOwner, id string, validate func(AgentTemplate) error) (TemplateSnapshot, error) {
	lock, err := m.lockWrites()
	if err != nil {
		return TemplateSnapshot{}, err
	}
	defer lock.Close()
	draft, err := m.GetDraft(owner, id)
	if err != nil {
		return TemplateSnapshot{}, err
	}
	if draft.Published != nil {
		return *draft.Published, nil
	}
	if draft.SchemaVersion != TemplateDraftSchemaVersion {
		return TemplateSnapshot{}, ErrTemplateDraftInvalid
	}
	current, err := m.currentTemplateSnapshot(draft.Proposed.Template.ID)
	if err != nil {
		return TemplateSnapshot{}, err
	}
	written := draft.ApprovedAt != nil && current != nil && current.Revision == draft.Proposed.Revision && !current.Template.IsBuiltIn()
	if !written {
		if err := m.publishDraft(&draft, current, validate); err != nil {
			return TemplateSnapshot{}, err
		}
	}
	// If the template write succeeded before the receipt write was interrupted,
	// its exact revision is enough to finish recording the same approval.
	draft.Published = &draft.Proposed
	return draft.Proposed, m.writeDraft(draft)
}

func (m *Manager) publishDraft(draft *TemplateDraft, current *TemplateSnapshot, validate func(AgentTemplate) error) error {
	expected := ""
	if draft.Before != nil {
		expected = draft.Before.Revision
	}
	if err := m.validateDraftAgainstCurrent(current, expected, draft.Proposed.Template); err != nil {
		return err
	}
	if validate == nil {
		return ErrTemplateDraftInvalid
	}
	if err := validate(draft.Proposed.Template); err != nil {
		return err
	}
	if draft.ApprovedAt == nil {
		now := time.Now().UTC()
		draft.ApprovedAt = &now
		if err := m.writeDraft(*draft); err != nil {
			return err
		}
	}
	return m.saveLocked(draft.Proposed.Template)
}

func (m *Manager) draftPath(id string) string {
	return filepath.Join(m.stateDir, "agent-templates", "drafts", id+".json")
}

func (m *Manager) writeDraft(draft TemplateDraft) error {
	data, err := json.Marshal(draft)
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(m.draftPath(draft.ID), data, 0o600)
}
