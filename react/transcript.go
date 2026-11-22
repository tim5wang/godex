package react

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/contracts/protocol"
)

const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"

	snapshotVersion = 1
)

type Message struct {
	Role   string  `json:"role"`
	Blocks []Block `json:"blocks"`
}

// Block holds text, a model tool call, or the matching tool result.
type Block struct {
	Text   string      `json:"text,omitempty"`
	Call   *ToolCall   `json:"call,omitempty"`
	Result *ToolResult `json:"result,omitempty"`
}

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type ToolResult struct {
	CallID string `json:"call_id"`
	Output string `json:"output"`
	Failed bool   `json:"failed,omitempty"`
}

// Snapshot is a portable transcript at a complete message boundary. It includes
// tool output and is owned by the host just like its conversation data.
type Snapshot struct {
	Version   int       `json:"version"`
	Messages  []Message `json:"messages"`
	Completed bool      `json:"completed"`
}

func startTranscript(turn Turn) ([]protocol.Message, error) {
	var history []protocol.Message
	if turn.Snapshot != nil {
		var err error
		history, err = importSnapshot(*turn.Snapshot)
		if err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(turn.Input) != "" {
		if turn.Snapshot != nil && !turn.Snapshot.Completed {
			return nil, errors.New("react: resume the interrupted snapshot before starting another turn")
		}
		return append(history, protocol.NewTextMessage(protocol.RoleUser, turn.Input)), nil
	}
	if turn.Snapshot == nil || turn.Snapshot.Completed {
		return nil, errors.New("react: input or an interrupted snapshot is required")
	}
	return history, nil
}

func importSnapshot(snapshot Snapshot) ([]protocol.Message, error) {
	if snapshot.Version != snapshotVersion || len(snapshot.Messages) == 0 || snapshot.Messages[0].Role != RoleUser {
		return nil, errors.New("react: invalid snapshot version or transcript")
	}
	history := make([]protocol.Message, 0, len(snapshot.Messages))
	seen := make(map[string]bool)
	pending := make(map[string]bool)
	for _, message := range snapshot.Messages {
		if len(message.Blocks) == 0 || (len(pending) > 0) != (message.Role == RoleTool) {
			return nil, errors.New("react: snapshot has an incomplete tool batch")
		}
		current, err := importMessage(message)
		if err != nil {
			return nil, err
		}
		for _, block := range current.Content {
			switch block.Type {
			case protocol.BlockToolUse:
				if seen[block.ID] {
					return nil, fmt.Errorf("react: repeated tool call ID %q", block.ID)
				}
				seen[block.ID], pending[block.ID] = true, true
			case protocol.BlockToolResult:
				if !pending[block.ToolUseID] {
					return nil, fmt.Errorf("react: unmatched tool result %q", block.ToolUseID)
				}
				delete(pending, block.ToolUseID)
			}
		}
		history = append(history, current)
	}
	if len(pending) > 0 || (snapshot.Completed && history[len(history)-1].Role != protocol.RoleAssistant) {
		return nil, errors.New("react: snapshot is missing a tool result or final answer")
	}
	return history, nil
}

func importMessage(message Message) (protocol.Message, error) {
	role := message.Role
	switch role {
	case RoleUser, RoleAssistant:
	case RoleTool:
		role = protocol.RoleUser
	default:
		return protocol.Message{}, fmt.Errorf("react: invalid message role %q", role)
	}
	blocks := make([]protocol.Block, 0, len(message.Blocks))
	for _, block := range message.Blocks {
		switch {
		case block.Call != nil:
			call := block.Call
			if message.Role != RoleAssistant || block.Result != nil || block.Text != "" ||
				strings.TrimSpace(call.ID) == "" || strings.TrimSpace(call.Name) == "" {
				return protocol.Message{}, errors.New("react: invalid tool call block")
			}
			input, err := unmarshalObject(call.Arguments)
			if err != nil {
				return protocol.Message{}, fmt.Errorf("react: arguments for %q: %w", call.Name, err)
			}
			blocks = append(blocks, protocol.ToolUseBlock(call.ID, call.Name, input))
		case block.Result != nil:
			if message.Role != RoleTool || block.Text != "" || block.Result.CallID == "" {
				return protocol.Message{}, errors.New("react: invalid tool result block")
			}
			result := protocol.ToolResultBlock(block.Result.CallID, block.Result.Output)
			result.IsError = block.Result.Failed
			blocks = append(blocks, result)
		default:
			if message.Role == RoleTool {
				return protocol.Message{}, errors.New("react: a tool message requires results")
			}
			blocks = append(blocks, protocol.TextBlock(block.Text))
		}
	}
	return protocol.NewMessage(role, blocks...), nil
}

func exportTranscript(history []protocol.Message) ([]Message, error) {
	messages := make([]Message, 0, len(history))
	for _, msg := range history {
		out := Message{Role: msg.Role, Blocks: make([]Block, 0, len(msg.Content))}
		for _, block := range msg.Content {
			switch block.Type {
			case protocol.BlockText:
				out.Blocks = append(out.Blocks, Block{Text: block.Text})
			case protocol.BlockToolUse:
				raw, err := marshalObject(block.Input)
				if err != nil {
					return nil, err
				}
				out.Blocks = append(out.Blocks, Block{Call: &ToolCall{ID: block.ID, Name: block.Name, Arguments: raw}})
			case protocol.BlockToolResult:
				out.Role = RoleTool
				out.Blocks = append(out.Blocks, Block{Result: &ToolResult{CallID: block.ToolUseID, Output: block.Content, Failed: block.IsError}})
			default:
				return nil, fmt.Errorf("react: unsupported transcript block %q", block.Type)
			}
		}
		messages = append(messages, out)
	}
	return messages, nil
}

func unmarshalObject(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	var object map[string]any
	if !json.Valid(raw) {
		return nil, errors.New("expected valid JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, errors.New("expected a JSON object")
	}
	return object, nil
}

func marshalObject(object map[string]any) (json.RawMessage, error) {
	if object == nil {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(object)
}
