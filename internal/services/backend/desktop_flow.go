package backend

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/core/flow"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/toolruntime"
)

const startDesktopFlow = "desktop_flow_run"

type desktopFlowPin struct {
	resourceID string
	flowID     string
	version    string
	digest     string
}

func desktopFlowBinding(ctx context.Context, store *workcontext.Store, scope workcontext.Scope, desktopID, nodeID string) desktopFlowPin {
	state, err := store.PromptState(ctx, scope, desktopID)
	if err != nil || state.Context.Status != "active" {
		return desktopFlowPin{}
	}
	var pin desktopFlowPin
	for _, resource := range state.Resources {
		if resource.Kind != "flow_run" || resource.NodeID != nodeID {
			continue
		}
		target, err := url.Parse(resource.Locator)
		if err != nil || target.Scheme != "flow" || target.Hostname() == "" || target.Host != target.Hostname() ||
			target.User != nil || target.RawQuery != "" || target.Fragment != "" {
			continue
		}
		version, digest, ok := strings.Cut(strings.TrimPrefix(target.Path, "/"), "/")
		if !ok || version == "" || len(digest) != 32 || strings.Contains(version, "%") {
			continue
		}
		if pin.resourceID != "" {
			return desktopFlowPin{} // The pilot grants one pinned workflow per desktop.
		}
		pin = desktopFlowPin{resource.ID, target.Host, version, digest}
	}
	return pin
}

func desktopFlowBudget(def *flow.Definition) bool {
	if def == nil || flow.EffectiveExecutionMode(def.ExecutionMode) != flow.ExecutionModeRequest ||
		def.TimeoutSec <= 0 || def.TimeoutSec > 120 || len(def.Nodes) == 0 || len(def.Nodes) > 8 ||
		def.OnComplete != nil || def.TemplateID != "" || def.Retry != nil {
		return false
	}
	modelNodes := 0
	for _, node := range def.Nodes {
		if node.AgentRef != "" || node.PreScript != "" || node.PostScript != "" || node.Retry != nil || len(node.WriteScope) != 0 {
			return false
		}
		switch node.Kind {
		case flow.KindLLM:
			modelNodes++
		case flow.KindBranch:
		case flow.KindHuman:
			if node.Human == nil || (node.Human.OnTimeout != "" && node.Human.OnTimeout != "fail") {
				return false
			}
		default:
			return false
		}
	}
	return modelNodes <= 2
}

func (s *Service) desktopFlowAction(session *sessionState, turnID string, pin desktopFlowPin, authorize func(context.Context, string) bool) toolruntime.Tool {
	type args struct {
		Inputs map[string]any `json:"inputs"`
	}
	spec := toolruntime.NewToolSpec(startDesktopFlow,
		fmt.Sprintf("Run the published workflow %s at its pinned version %s when it helps this task. One run per turn. Repeating the same inputs returns progress. Any human step stays in the existing Flow approval queue.", pin.flowID, pin.version),
		map[string]any{"type": "object", "properties": map[string]any{"inputs": map[string]string{"type": "object"}}}, nil)
	return toolruntime.NewTypedTool(spec, func(ctx context.Context, input args) (toolruntime.ToolResult, error) {
		if err := ctx.Err(); err != nil {
			return toolruntime.ToolResult{}, err
		}
		if !authorize(ctx, startDesktopFlow) {
			return toolruntime.ToolResult{}, workcontext.ErrArchitectureDenied
		}
		return s.runDesktopFlow(ctx, session, turnID, pin, input.Inputs, authorize)
	})
}

func (s *Service) runDesktopFlow(ctx context.Context, session *sessionState, turnID string, pin desktopFlowPin, inputs map[string]any, authorize func(context.Context, string) bool) (toolruntime.ToolResult, error) {
	version, err := s.GetFlowVersion(pin.flowID, pin.version)
	if err != nil || version.Status != "published" || version.Digest != pin.digest || !desktopFlowBudget(version.Definition) {
		return toolruntime.ToolResult{}, fmt.Errorf("%w: the pinned published workflow is unavailable or outside the desktop execution budget", workcontext.ErrConflict)
	}
	raw, err := json.Marshal(inputs)
	if err != nil || len(raw) > 8192 {
		return toolruntime.ToolResult{}, fmt.Errorf("%w: flow inputs exceed 8 KiB", workcontext.ErrInvalid)
	}
	ctx = agent.WithSubagentEvents(ctx, session.id, turnID, session.events)
	key := sha256.Sum256(fmt.Appendf(nil, "desktop-flow\x00%s\x00%s", session.id, turnID))
	request := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s", pin.version, pin.digest, raw))
	run, _, err := s.CreateFlowRunIdempotent(ctx, pin.flowID, pin.version, inputs, fmt.Sprintf("%x", key), fmt.Sprintf("%x", request))
	if err != nil {
		return toolruntime.ToolResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return toolruntime.ToolResult{}, err
	}
	if run.Digest != pin.digest || !authorize(ctx, startDesktopFlow) {
		return toolruntime.ToolResult{}, workcontext.ErrArchitectureDenied
	}
	if run.Status == "pending" {
		run, err = s.StartFlowRun(ctx, pin.flowID, run.RunID)
	} else {
		run, err = s.RefreshFlowRun(pin.flowID, run.RunID)
	}
	if err != nil {
		return toolruntime.ToolResult{}, err
	}
	result := map[string]any{"run_id": run.RunID, "flow_id": run.FlowID, "status": run.Status,
		"version": run.Version, "budget": run.Budget}
	if raw, err := json.Marshal(run.Outputs); err == nil && len(raw) <= 8192 && len(run.Outputs) > 0 {
		result["outputs"] = run.Outputs
	}
	return toolruntime.ToolResult{
		Structured: result,
		Metadata:   map[string]any{toolruntime.TaskCapabilityReceiptDelivery: run.Delivery},
	}, nil
}

// GetTurnFlowDelivery resolves only evidence already recorded on this turn.
func (s *Service) GetTurnFlowDelivery(ctx context.Context, sessionID, turnID, runID string) (agent.FlowRunView, error) {
	turn, err := s.GetTurn(ctx, sessionID, turnID)
	if err != nil {
		return agent.FlowRunView{}, err
	}
	if turn.Capabilities != nil {
		for _, receipt := range turn.Capabilities.Receipts {
			ref := receipt.Delivery
			if receipt.Status == "completed" && receipt.Action == startDesktopFlow && ref.Kind == "flow_run" && ref.ID == runID {
				return s.RefreshFlowRun(ref.ResourceID, ref.ID)
			}
		}
	}
	return agent.FlowRunView{}, newTurnNotFoundError(turnID)
}
