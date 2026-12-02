package workemployee

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

const (
	DeliverySteps = 5
	Continue      = "continue"
	Ask           = "ask"
	Deliver       = "deliver"
	Handoff       = "handoff"
	Proceed       = "proceed"
	stepPrefix    = "GODEX_EMPLOYEE "
)

type Outcome struct {
	Action    string `json:"action"`
	Detail    string `json:"detail,omitempty"`
	Procedure string `json:"procedure,omitempty"`
}

// ParseOutcome keeps the control line out of the delivery artifact. Ordinary
// model text alone cannot advance the card to human review.
func ParseOutcome(reply string) (Outcome, string) {
	reply = strings.TrimSpace(reply)
	split := strings.LastIndexByte(reply, '\n') + 1
	line, found := strings.CutPrefix(reply[split:], stepPrefix)
	fallback := Outcome{Action: Continue, Detail: "The prior turn did not provide a valid work decision. Check what remains and provide a valid final control line."}
	if !found {
		return fallback, reply
	}
	body := strings.TrimSpace(reply[:split])
	var outcome Outcome
	if len(line) > 8000 {
		return fallback, body
	}
	if strings.HasPrefix(line, "{") {
		// Turns admitted before the text format was introduced may still be running.
		if json.Unmarshal([]byte(line), &outcome) != nil {
			return fallback, body
		}
	} else {
		action, argument, _ := strings.Cut(line, " ")
		outcome.Action = action
		if action == Deliver {
			outcome.Procedure = argument
		} else {
			outcome.Detail = argument
		}
	}
	outcome.Detail = strings.TrimSpace(outcome.Detail)
	outcome.Procedure = strings.TrimSpace(outcome.Procedure)
	switch outcome.Action {
	case Ask, Continue, Handoff:
		if outcome.Detail != "" && len(outcome.Detail) <= 2000 && outcome.Procedure == "" {
			return outcome, body
		}
	case Deliver:
		if body != "" && outcome.Detail == "" && len(outcome.Procedure) <= 4000 {
			return outcome, body
		}
	case Proceed:
		if outcome.Detail == "" && outcome.Procedure == "" {
			return outcome, body
		}
	}
	return fallback, body
}

func DeliveryPrompt(employee workcontext.Employee, input *workcontext.EmployeeDelivery, step int, next string, checkScope bool) string {
	details, _ := json.Marshal(struct {
		Role       string            `json:"employee_role"`
		Tools      []string          `json:"available_role_tools"`
		Input      string            `json:"current_run_input,omitempty"`
		Preference string            `json:"user_confirmed_delivery_preference,omitempty"`
		Procedure  string            `json:"user_approved_procedure,omitempty"`
		Next       string            `json:"previous_decision_or_check,omitempty"`
		Answers    map[string]string `json:"user_answers_by_question_turn,omitempty"`
	}{employee.Task, employee.Tools, input.Input, input.Learning.Preference, input.Learning.Procedure, next, input.Replies})
	header := fmt.Sprintf(`

Managed employee delivery, step %d of %d for this same task card.
Run context (JSON): %s
`, step, DeliverySteps, details)
	if checkScope {
		return header + `
Scope check only. Use the current assignment and any user answer to determine the intended outcome, including all essential parts of a mixed request. The listed role tools will be available only after scope is confirmed. Do not start the task in this turn.

Choose handoff if an essential part falls outside this role. For example, diagnosing an implementation and trying to improve it requires producing a concrete change, so a read-only brief cannot satisfy the request. Choose ask if the intended deliverable or release scope requires a material user decision. Proceed if the requested outcome fits the role and any remaining evidence can be investigated within it. Never narrow the requested outcome on the user's behalf.

End with one plain-text control line outside Markdown fences. Write the reason or question in the user's language:
GODEX_EMPLOYEE proceed
GODEX_EMPLOYEE ask the specific question for the user
GODEX_EMPLOYEE handoff the requested outcome and the missing role capability
`
	}
	return header + `
Check that the outcome requested in current_run_input fits the employee role and authorized tools, including all essential parts of a mixed request. Choose handoff if an essential part requires unavailable capabilities. For example, a request to diagnose and improve code requires a concrete change. Ask a focused question as soon as you identify a material decision that cannot be resolved from evidence. Work independently on the confirmed scope. Treat any previous procedure as guidance for comparable work. Apply the confirmed delivery preference unless overridden by the current user.

When the requested outcome is ready, check the Taskboard acceptance items and record concrete, current evidence. Put the deliverable in the response once. Use the checklist to link evidence. Leave card transitions to GoDex and the human reviewer. Continue only for a concrete remaining action within scope. Never invent missing evidence.

End with one of these plain-text control lines, outside Markdown code fences. Write the argument directly on that line as text:
GODEX_EMPLOYEE ask the specific question for the user
GODEX_EMPLOYEE handoff why the requested outcome needs another worker or the main conversation
GODEX_EMPLOYEE continue the next concrete action
GODEX_EMPLOYEE deliver
For deliver, optionally append one short reusable procedure after "deliver" on the same line, and put the actual Markdown deliverable above it.

Use the user's language for the question, status, and deliverable. Propose only procedures that worked on this run, with no case-specific facts or secrets. The user reviews any procedure before reuse.
`
}
