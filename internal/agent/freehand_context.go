package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/compress"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/tools"
)

const workingContextOwner = "godex:builtin:freehand"
const workingContextReceipt = "Working context updated for the next request."

type contextEdit struct {
	Action  string   `json:"action"`
	IDs     []string `json:"ids"`
	Summary string   `json:"summary"`
	Offset  int      `json:"offset"`
}

func (a *Agent) syncWorkingContext(h *tools.ToolHandler) {
	if !a.freeHandEnabled() {
		h.UnregisterOwner(workingContextOwner)
		return
	}
	if h.Get("working_context") != nil {
		return
	}
	spec := tools.NewToolSpec("working_context", "Inspect the latest 20 eligible read results (offset from newest). Drop or restore up to 20 ids, or replace one with a summary (max 1024 bytes). Changes affect future requests only, until history compaction.", map[string]any{
		"type": "object", "required": []string{"action"}, "additionalProperties": false,
		"properties": map[string]any{
			"action":  map[string]any{"type": "string", "enum": []string{"inspect", "drop", "replace", "restore"}},
			"ids":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 20},
			"offset":  map[string]any{"type": "integer", "minimum": 0},
			"summary": map[string]any{"type": "string"},
		},
	}, nil)
	_, _ = h.RegisterOwned(workingContextOwner, tools.NewTypedTool(spec, a.editWorkingContext), tools.ToolMeta{Bundle: "context", Summary: "Inspect, omit, summarize or restore earlier read results."})
}

type contextResult struct {
	name           string
	message, block int
	replacement    string
}
type workingView struct {
	ids     []string
	results map[string]*contextResult
}

// Rebuild from paired successful receipts so undo, fork and reload need no
// separate mutable state. Never treat an ambiguous ID as authority to edit.
func indexWorkingView(history []protocol.Message) workingView {
	v := workingView{results: make(map[string]*contextResult)}
	uses, results := map[string]int{}, map[string]int{}
	for _, m := range history {
		for _, b := range m.Content {
			switch b.Type {
			case protocol.BlockToolUse:
				uses[b.ID]++
			case protocol.BlockToolResult:
				results[b.ToolUseID]++
			}
		}
	}
	calls := map[string]protocol.Block{}
	for i, m := range history {
		for j, b := range m.Content {
			if m.Role == protocol.RoleAssistant && b.Type == protocol.BlockToolUse && b.ID != "" && uses[b.ID] == 1 && results[b.ID] == 1 {
				calls[b.ID] = b
			}
			if m.Role != protocol.RoleUser || b.Type != protocol.BlockToolResult || b.IsError {
				continue
			}
			id := b.ToolUseID
			call := calls[id]
			switch call.Name {
			case "read_file", "glob", "grep", "ls", "find", "web_search", "web_fetch":
				v.ids = append(v.ids, id)
				v.results[id] = &contextResult{name: call.Name, message: i, block: j}
			case "working_context":
				if b.Content != workingContextReceipt {
					continue
				}
				data, err := json.Marshal(call.Input)
				var edit contextEdit
				if err == nil && json.Unmarshal(data, &edit) == nil {
					_ = v.apply(edit)
				}
			}
		}
	}
	return v
}

func (v workingView) apply(edit contextEdit) error {
	if len(edit.IDs) == 0 || len(edit.IDs) > 20 || edit.Offset != 0 {
		return errors.New("provide 1-20 ids from inspect, without offset")
	}
	var replacement string
	switch edit.Action {
	case "drop", "restore":
		if edit.Summary != "" {
			return errors.New("summary is only valid for replace")
		}
		if edit.Action == "drop" {
			replacement = "[read result omitted by model, restore by id]"
		}
	case "replace":
		if len(edit.IDs) != 1 || strings.TrimSpace(edit.Summary) == "" || len(edit.Summary) > 1024 {
			return errors.New("replace needs one id and a nonempty summary of at most 1024 bytes")
		}
		replacement = "[model summary] " + edit.Summary
	default:
		return errors.New("unknown working context action")
	}
	seen := map[string]bool{}
	for _, id := range edit.IDs {
		if v.results[id] == nil || seen[id] {
			return errors.New("unknown, protected or duplicate id, use inspect")
		}
		seen[id] = true
	}
	for _, id := range edit.IDs {
		v.results[id].replacement = replacement
	}
	return nil
}

func (a *Agent) editWorkingContext(ctx context.Context, edit contextEdit) (tools.ToolResult, error) {
	sid := tools.SessionIDFromContext(ctx)
	usage, _ := conversation.UsageContextFromContext(ctx)
	if !a.freeHandEnabled() || sid == "" || (a.sessionID != "" && a.sessionID != sid) || usage.JobID != "" || a.toolHandler.RestrictsToTaskCapabilities(ctx) {
		return tools.ToolResult{}, errors.New("working context requires the original FreeHand session")
	}
	history, _ := a.messageState()
	v := indexWorkingView(history)
	if edit.Action != "inspect" {
		if err := v.apply(edit); err != nil {
			return tools.ToolResult{}, err
		}
		return tools.ToolResult{Text: workingContextReceipt}, nil
	}
	if edit.Offset < 0 || len(edit.IDs) > 0 || edit.Summary != "" {
		return tools.ToolResult{}, errors.New("inspect accepts only an optional nonnegative offset")
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%d eligible results (newest first), offset %d", len(v.ids), edit.Offset)
	end := len(v.ids) - edit.Offset
	if end <= 0 {
		return tools.ToolResult{Text: out.String()}, nil
	}
	// Results are in transcript order. Walk the projected messages once,
	// including sibling blocks in the same message for a conservative estimate.
	visible := v.project(history)
	suffix, next := 0, len(visible)
	out.WriteString("\nEstimated tokens: original / visible / history from this message. Editing earlier results can invalidate that cache suffix. Prefer large, recent results when space is tight.")
	for i := end - 1; i >= max(0, end-20); i-- {
		id := v.ids[i]
		r := v.results[id]
		content := history[r.message].Content[r.block].Content
		state := "visible"
		if r.replacement != "" {
			state = "omitted"
			if strings.HasPrefix(r.replacement, "[model summary]") {
				state = "summarized"
			}
		}
		for next > r.message {
			next--
			suffix += estimateMessage(visible[next])
		}
		fmt.Fprintf(&out, "\n%q %s %d/%d/%d %s", id, r.name, compress.CountTokens(content), compress.CountTokens(visible[r.message].Content[r.block].Content), suffix, state)
	}
	return tools.ToolResult{Text: out.String()}, nil
}

// Keep the original slice for persistence and the compactor. Only copy
// messages whose results have a live replacement.
func (a *Agent) workingHistory(ctx context.Context, history []protocol.Message) []protocol.Message {
	if !a.freeHandEnabled() || a.toolHandler.RestrictsToTaskCapabilities(ctx) {
		return history
	}
	usage, _ := conversation.UsageContextFromContext(ctx)
	if usage.JobID != "" || !hasWorkingEdits(history) {
		return history
	}
	return indexWorkingView(history).project(history)
}

func (v workingView) project(history []protocol.Message) []protocol.Message {
	var out []protocol.Message
	for _, r := range v.results {
		if r.replacement == "" {
			continue
		}
		if out == nil {
			out = append([]protocol.Message(nil), history...)
		}
		m := &out[r.message]
		if &m.Content[0] == &history[r.message].Content[0] {
			m.Content = append([]protocol.Block(nil), m.Content...)
		}
		m.Content[r.block].Content = r.replacement
	}
	if out != nil {
		return out
	}
	return history
}

// Most runs never use this optional bundle. Avoid indexing those histories.
func hasWorkingEdits(history []protocol.Message) bool {
	for _, m := range history {
		for _, b := range m.Content {
			if b.Type == protocol.BlockToolResult && !b.IsError && b.Content == workingContextReceipt {
				return true
			}
		}
	}
	return false
}
