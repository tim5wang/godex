// Package workemployee contains product-neutral employee execution policy.
package workemployee

import (
	"fmt"
	"slices"
	"strings"

	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

// TeamTool is the one durable execution tool granted to every work employee.
const TeamTool = "taskboard"

// NormalizeSpec trims and validates an employee specification, returning the
// normalized acceptance criteria that belong in the frozen delegation.
func NormalizeSpec(spec workcontext.EmployeeSpec) (workcontext.EmployeeSpec, error) {
	spec.Name = strings.TrimSpace(spec.Name)
	spec.Task = strings.TrimSpace(spec.Task)
	spec.TemplateID = strings.TrimSpace(spec.TemplateID)
	spec.ProjectID = strings.TrimSpace(spec.ProjectID)
	if spec.Name == "" || len(spec.Name) > 160 || spec.Task == "" || len(spec.Task) > 8000 ||
		spec.RunBudget < 1 || spec.RunBudget > 50 ||
		(spec.EverySeconds != 0 && (spec.EverySeconds < 60 || spec.EverySeconds > 604800)) {
		return workcontext.EmployeeSpec{}, fmt.Errorf(
			"%w: name, task, 1–50 runs and an optional interval of 60–604800 seconds",
			workcontext.ErrInvalid,
		)
	}
	acceptance := append([]string(nil), spec.Acceptance...)
	if len(acceptance) == 0 || len(acceptance) > 50 {
		return workcontext.EmployeeSpec{}, fmt.Errorf("%w: request_id, title and acceptance are required", workcontext.ErrInvalid)
	}
	for i := range acceptance {
		acceptance[i] = strings.TrimSpace(acceptance[i])
		if acceptance[i] == "" || len(acceptance[i]) > 4000 {
			return workcontext.EmployeeSpec{}, fmt.Errorf("%w: blank or oversized acceptance", workcontext.ErrInvalid)
		}
	}
	spec.Acceptance = acceptance
	return spec, nil
}

// PinTemplate verifies the employee can run on the built-in kernel without
// package, skill, MCP or bundle side effects, then snapshots its tool set.
func PinTemplate(spec workcontext.EmployeeSpec, template templates.AgentTemplate) (workcontext.EmployeeSpec, error) {
	if !TemplateAllowed(template) {
		return workcontext.EmployeeSpec{}, fmt.Errorf(
			"%w: select an explicit GoDex task template with supported tools",
			workcontext.ErrInvalid,
		)
	}
	spec.TemplateRevision = templates.TemplateRevision(template)
	spec.Tools = append([]string{TeamTool}, template.Tools...)
	slices.Sort(spec.Tools)
	spec.Tools = slices.Compact(spec.Tools)
	return spec, nil
}

// TemplateAllowed restricts a durable employee to the built-in kernel and the
// filesystem/taskboard tools already governed by worker sessions.
func TemplateAllowed(template templates.AgentTemplate) bool {
	if template.ID == "" || template.ID == templates.BuiltinDefault ||
		templates.NormalizeEngineID(template.Engine) != templates.EngineDefault ||
		len(template.Bundles)+len(template.Packages)+len(template.MCPServers)+len(template.Skills) != 0 {
		return false
	}
	return !slices.ContainsFunc(template.Tools, func(tool string) bool {
		switch tool {
		case "bash", "edit_file", "find", "glob", "grep", "ls", "read_file", TeamTool, "todo_list", "todo_write", "write_file":
			return false
		default:
			return true
		}
	})
}

// ExecutionID returns the stable execution id tied to one employee run.
func ExecutionID(runID string) string { return "exec-employee-" + runID }

// AwaitingOutcome reports whether a run in this state blocks another trigger.
func AwaitingOutcome(status string) bool {
	switch status {
	case "reserved", "running", "pending_approval", "interrupted", "continuing", "waiting_input", "checking":
		return true
	default:
		return false
	}
}
