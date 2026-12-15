// Package templates implements the agent template registry ("agent talent
// market"): reusable, named presets of an agent's capability boundary
// (bundles, tools, skills, MCP servers, persona prompt, profile, write scope)
// selected at session creation time. Design: docs/agent-role-and-bundle-design.md.
package templates

import (
	"slices"
	"strings"
)

// StepReadActions returns the built-in workspace reads that may be deferred.
func StepReadActions() []string { return []string{"read_file", "find", "grep", "ls"} }

func IsStepReadAction(name string) bool { return slices.Contains(StepReadActions(), name) }

// Template source markers surfaced through the API so the UI can group
// builtin / user / package-derived cards.
const (
	SourceBuiltin = "builtin"
	SourceUser    = "user"
	SourcePackage = "package"
)

// ProfileAgent mirrors config.AgentProfile values usable in AgentTemplate.Profile.
const (
	ProfileGeneral = "general"
	ProfileCoding  = "coding"
)

// Memory scopes for AgentTemplate.Memory. Empty string means MemoryShared.
const (
	MemoryNone   = "none"
	MemoryShared = "shared"
	MemoryScoped = "scoped"
)

// Engine ids for AgentTemplate.Engine. EngineDefault means the built-in
// godex engine; any other non-empty id (e.g. "acp:<agent-id>") names a
// harness registered via Agent.RegisterHarness
// (docs/agent-template-agent-implementation-design.md).
const EngineDefault = "godex"

// NormalizeEngineID canonicalizes a raw template engine value. Empty or
// "godex" yields EngineDefault; anything else is kept lowercased and is
// resolved against the registered harness set at ApplyTemplate time (an
// unknown id falls back to EngineDefault there, never rejecting the session).
func NormalizeEngineID(s string) string {
	id := strings.ToLower(strings.TrimSpace(s))
	if id == "" || id == EngineDefault {
		return EngineDefault
	}
	return id
}

// NormalizeMemoryMode validates and canonicalizes a memory scope string.
// Empty or unknown values fall back to the default shared scope. The
// returned value is always one of MemoryNone / MemoryShared / MemoryScoped.
func NormalizeMemoryMode(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case MemoryNone:
		return MemoryNone
	case MemoryScoped:
		return MemoryScoped
	default:
		return MemoryShared
	}
}

// Builtin template IDs. "default" reproduces the legacy standard mode
// behavior (full default-active tool set), "minimal" reproduces the legacy
// minimal mode so the Web UI mode selector can map onto templates without a
// behavior change.
const (
	BuiltinDefault          = "default"
	BuiltinMinimal          = "minimal"
	BuiltinFreeHand         = "freehand"
	BuiltinGeneralAssistant = "general-assistant"
	BuiltinCoder            = "coder"
	BuiltinResearcher       = "researcher"
	BuiltinReviewer         = "reviewer"
	BuiltinPlanner          = "planner"
	BuiltinPJM              = "pjm"
	// BuiltinWorkDesk is the embedded Work Desktop conversation agent. Only
	// sessions opened from a work desktop carry it, so the desktop's application
	// tool (work_context) is not offered to unrelated Agents.
	BuiltinWorkDesk = "work-desk"
)

// AgentTemplate is a named, creation-time preset of an agent's capability
// boundary. Field naming intentionally mirrors the BizAPIKey whitelist fields
// so the M4 convergence (BizAPIKey.template_id + overrides) needs no rename.
type AgentTemplate struct {
	// Identity.
	ID          string   `json:"id" yaml:"id"`
	Name        string   `json:"name" yaml:"name"`
	Description string   `json:"description,omitempty" yaml:"description,omitempty"`
	Avatar      string   `json:"avatar,omitempty" yaml:"avatar,omitempty"` // emoji or image URL; empty falls back to initial-letter avatar
	Color       string   `json:"color,omitempty" yaml:"color,omitempty"`   // accent color for the card / letter avatar
	Scenarios   []string `json:"scenarios,omitempty" yaml:"scenarios,omitempty"`

	// Capability boundary.
	Bundles         []string `json:"bundles,omitempty" yaml:"bundles,omitempty"`                     // initial active bundles (tools of these bundles)
	Tools           []string `json:"tools,omitempty" yaml:"tools,omitempty"`                         // explicit tools combined with expanded Bundles as a union
	StepTaskActions []string `json:"step_task_actions,omitempty" yaml:"step_task_actions,omitempty"` // workspace reads eligible for on-demand selection in a business Step
	WriteEnabled    bool     `json:"write_enabled,omitempty" yaml:"write_enabled,omitempty"`
	WriteScope      []string `json:"write_scope,omitempty" yaml:"write_scope,omitempty"`
	MCPServers      []string `json:"mcp_servers,omitempty" yaml:"mcp_servers,omitempty"`
	Skills          []string `json:"skills,omitempty" yaml:"skills,omitempty"`
	Packages        []string `json:"packages,omitempty" yaml:"packages,omitempty"`

	// Persona and habits.
	Persona    string `json:"persona,omitempty" yaml:"persona,omitempty"`         // personality prompt, prepended to the dynamic system prompt
	Profile    string `json:"profile,omitempty" yaml:"profile,omitempty"`         // "general" / "coding" agent profile override
	BasePrompt string `json:"base_prompt,omitempty" yaml:"base_prompt,omitempty"` // behavioral boundary rules

	// Resource hints.
	ModelHint  string `json:"model_hint,omitempty" yaml:"model_hint,omitempty"`
	BudgetHint string `json:"budget_hint,omitempty" yaml:"budget_hint,omitempty"`

	// Prompt shaping: omit the heavyweight background sections (skill
	// catalog / repo map / active skills) from the runtime prompt. true on
	// lean templates (e.g. "minimal") to keep the stable prefix small.
	TrimHeavySections bool `json:"trim_heavy_sections,omitempty" yaml:"trim_heavy_sections,omitempty"`

	// Memory scope for this template's sessions: "none" (no memory index
	// injected, no candidate capture), "shared" (default; workspace-level
	// durable memory), or "scoped" (per-session isolated memory partition
	// even when the global memory.session_scope is disabled). Empty = shared.
	Memory string `json:"memory,omitempty" yaml:"memory,omitempty"`

	// Engine selects the run kernel for this template's sessions (harness
	// id, docs/agent-template-agent-implementation-design.md). Empty =
	// "godex" built-in engine. A non-godex id (e.g. "acp:codex") routes
	// whole turns to that registered harness; an unknown id falls back to
	// godex at ApplyTemplate time (never rejecting session creation).
	Engine string `json:"engine,omitempty" yaml:"engine,omitempty"`

	// Reserved (Q2, project-scope overrides): not resolved in M1.
	ProjectDir string `json:"project_dir,omitempty" yaml:"project_dir,omitempty"`

	// Source is computed by the Manager (builtin / user / package); it is
	// not read from disk.
	Source string `json:"source,omitempty" yaml:"-"`
}

// IsBuiltIn reports whether the template is read-only (builtin or
// package-derived).
func (t AgentTemplate) IsBuiltIn() bool {
	return t.Source != SourceUser
}

// IsZeroish reports whether the template carries no preset at all (used by
// the runtime chain to skip work for the "default" template). An explicit
// Engine counts as a preset (it changes the run kernel).
func (t AgentTemplate) IsZeroish() bool {
	return len(t.Bundles) == 0 && len(t.Tools) == 0 && t.Persona == "" &&
		t.Profile == "" && !t.TrimHeavySections && len(t.Skills) == 0 &&
		NormalizeEngineID(t.Engine) == EngineDefault
}
