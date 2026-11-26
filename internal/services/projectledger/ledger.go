// Package projectledger persists the compact task state carried across turns.
package projectledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/platform/fsutil"
)

const FileName = "project_ledger.json"

type Ledger struct {
	SessionID          string    `json:"session_id"`
	Goal               string    `json:"goal,omitempty"`
	GoalExplicit       bool      `json:"goal_explicit,omitempty"`
	CurrentRequest     string    `json:"current_request,omitempty"`
	DecisionsExplicit  bool      `json:"decisions_explicit,omitempty"`
	ChangedFilesSource string    `json:"changed_files_source,omitempty"`
	CurrentPhase       string    `json:"current_phase,omitempty"`
	ChangedFiles       []string  `json:"changed_files,omitempty"`
	Commands           []Command `json:"commands,omitempty"`
	Validation         []string  `json:"validation,omitempty"`
	Decisions          []string  `json:"decisions,omitempty"`
	Risks              []string  `json:"risks,omitempty"`
	Blockers           []string  `json:"blockers,omitempty"`
	NextSteps          []string  `json:"next_steps,omitempty"`
	RecentTurns        []Turn    `json:"recent_turns,omitempty"`
	UpdatedAt          time.Time `json:"updated_at"`
	Compact            string    `json:"compact,omitempty"`
}

type Command struct {
	Command string    `json:"command"`
	Status  string    `json:"status,omitempty"`
	Summary string    `json:"summary,omitempty"`
	At      time.Time `json:"at"`
}

type Turn struct {
	TurnID  string    `json:"turn_id"`
	User    string    `json:"user,omitempty"`
	Status  string    `json:"status,omitempty"`
	Summary string    `json:"summary,omitempty"`
	At      time.Time `json:"at"`
}

type Patch struct {
	Goal         string   `json:"goal,omitempty"`
	CurrentPhase string   `json:"current_phase,omitempty"`
	ChangedFiles []string `json:"changed_files,omitempty"`
	Validation   []string `json:"validation,omitempty"`
	Decisions    []string `json:"decisions,omitempty"`
	Risks        []string `json:"risks,omitempty"`
	Blockers     []string `json:"blockers,omitempty"`
	NextSteps    []string `json:"next_steps,omitempty"`
}

type TurnInput struct {
	TurnID            string
	UserText          string
	Status            string
	RunErr            error
	PriorMessageCount int
	At                time.Time
	ChangedFiles      []string
	ChangesKnown      bool
	Events            []events.Event
	Messages          []protocol.Message
}

type Store struct {
	root string
}

func New(root string) *Store {
	return &Store{root: root}
}

func (s *Store) Get(sessionID string) (Ledger, error) {
	data, exists, err := readOptionalFile(filepath.Join(s.root, sessionID, FileName))
	if err != nil || !exists {
		return Ledger{SessionID: sessionID}, err
	}
	var ledger Ledger
	if err := json.Unmarshal(data, &ledger); err != nil {
		return Ledger{}, err
	}
	if ledger.SessionID == "" {
		ledger.SessionID = sessionID
	}
	return ledger, nil
}

func (s *Store) Write(sessionID string, ledger Ledger) error {
	ledger.Compact = ""
	path := filepath.Join(s.root, sessionID, FileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return fsutil.WriteJSONAtomic(path, ledger, 0o644)
}

func (s *Store) Update(sessionID string, patch Patch, at time.Time) (Ledger, error) {
	ledger, err := s.Get(sessionID)
	if err != nil {
		return Ledger{}, err
	}
	ledger.SessionID = sessionID
	if value := strings.TrimSpace(patch.Goal); value != "" {
		ledger.Goal, ledger.GoalExplicit = value, true
	}
	if value := strings.TrimSpace(patch.CurrentPhase); value != "" {
		ledger.CurrentPhase = value
	}
	if patch.ChangedFiles != nil {
		ledger.ChangedFiles = normalizeStrings(patch.ChangedFiles, 80)
		ledger.ChangedFilesSource = "reported"
	}
	if patch.Validation != nil {
		ledger.Validation = normalizeStrings(patch.Validation, 40)
	}
	if patch.Decisions != nil {
		ledger.Decisions = normalizeStrings(patch.Decisions, 40)
		ledger.DecisionsExplicit = true
	}
	if patch.Risks != nil {
		ledger.Risks = normalizeStrings(patch.Risks, 40)
	}
	if patch.Blockers != nil {
		ledger.Blockers = normalizeStrings(patch.Blockers, 40)
	}
	if patch.NextSteps != nil {
		ledger.NextSteps = normalizeStrings(patch.NextSteps, 40)
	}
	ledger.UpdatedAt = at
	if err := s.Write(sessionID, ledger); err != nil {
		return Ledger{}, err
	}
	ledger.Compact = Render(ledger)
	return ledger, nil
}

// PrepareTurn records the accepted request before constructing model context.
func (s *Store) PrepareTurn(sessionID, text string, at time.Time) error {
	ledger, err := s.Get(sessionID)
	if err != nil {
		return err
	}
	if ledger.CurrentRequest == "" {
		for _, turn := range ledger.RecentTurns {
			updateRequest(&ledger, turn.User)
		}
	}
	updateRequest(&ledger, text)
	ledger.UpdatedAt = at
	return s.Write(sessionID, ledger)
}

func (s *Store) RuntimeContext(sessionID string) (string, time.Time) {
	ledger, err := s.Get(sessionID)
	if err != nil {
		return "", time.Time{}
	}
	ledger.Compact = Render(ledger)
	if !HasMaterialContext(ledger) {
		return "", time.Time{}
	}
	return ledger.Compact, ledger.UpdatedAt
}

func (s *Store) ApplyTurn(sessionID string, input TurnInput) error {
	ledger, err := s.Get(sessionID)
	if err != nil {
		return err
	}
	ledger.SessionID = sessionID
	userText := strings.TrimSpace(input.UserText)
	if ledger.CurrentRequest == "" {
		updateRequest(&ledger, userText)
	}
	if input.ChangesKnown {
		if ledger.ChangedFilesSource != "workspace_diff" {
			ledger.ChangedFiles = nil
		}
		ledger.ChangedFilesSource = "workspace_diff"
		ledger.ChangedFiles = append(ledger.ChangedFiles, input.ChangedFiles...)
	}
	if input.Status == "error" || input.RunErr != nil {
		ledger.CurrentPhase = "blocked"
	} else {
		ledger.CurrentPhase = "active"
	}
	turn := Turn{TurnID: input.TurnID, User: TruncateText(userText, 180), Status: input.Status, At: input.At}
	commands, validation, risks, blockers := eventSummaries(input.Events, input.TurnID)
	ledger.Commands = append(ledger.Commands, commands...)
	ledger.Validation = append(ledger.Validation, validation...)
	ledger.Risks = append(ledger.Risks, risks...)
	ledger.Blockers = append(ledger.Blockers, blockers...)
	if input.PriorMessageCount < 0 || input.PriorMessageCount > len(input.Messages) {
		input.PriorMessageCount = 0
	}
	for _, msg := range input.Messages[input.PriorMessageCount:] {
		if msg.Role == protocol.RoleAssistant {
			if text := TruncateText(protocol.MessageText(msg), 260); text != "" {
				turn.Summary = text
			}
		}
	}
	if input.RunErr != nil {
		ledger.Blockers = append(ledger.Blockers, TruncateText(input.RunErr.Error(), 240))
	}
	ledger.RecentTurns = append(ledger.RecentTurns, turn)
	Normalize(&ledger, input.At)
	return s.Write(sessionID, ledger)
}

func updateRequest(ledger *Ledger, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	ledger.CurrentRequest = TruncateText(text, 400)
	continuation := strings.Trim(strings.ToLower(text), " \t\n.!?。！？,，")
	switch continuation {
	case "继续", "继续吧", "请继续", "好", "好的", "ok", "okay", "yes", "continue", "go on", "status",
		"进展如何", "目前进展", "用中文", "用中文回复", "用中文回复我", "请用中文回复":
		if ledger.Goal != "" {
			return
		}
	}
	ledger.Goal = TruncateText(text, 240)
	ledger.GoalExplicit = false
}

func HasMaterialContext(ledger Ledger) bool {
	return ledger.GoalExplicit || ledger.CurrentPhase != "" && ledger.CurrentPhase != "active" ||
		ledger.ChangedFilesSource == "workspace_diff" && len(ledger.ChangedFiles) > 0 ||
		len(ledger.Validation) > 0 || ledger.DecisionsExplicit && len(ledger.Decisions) > 0 ||
		len(ledger.Risks)+len(ledger.Blockers)+len(ledger.NextSteps) > 0
}

func Normalize(ledger *Ledger, at time.Time) {
	ledger.ChangedFiles = normalizePaths(ledger.ChangedFiles)
	sort.Strings(ledger.ChangedFiles)
	ledger.Validation = normalizeStrings(ledger.Validation, 40)
	ledger.Decisions = normalizeStrings(ledger.Decisions, 40)
	ledger.Risks = normalizeStrings(ledger.Risks, 40)
	ledger.Blockers = normalizeStrings(ledger.Blockers, 40)
	ledger.NextSteps = normalizeStrings(ledger.NextSteps, 40)
	ledger.Commands = trimCommands(ledger.Commands, 40)
	ledger.RecentTurns = trimTurns(ledger.RecentTurns, 20)
	ledger.UpdatedAt = at
}

func Render(ledger Ledger) string {
	var builder strings.Builder
	writeLine(&builder, "Goal", ledger.Goal)
	writeLine(&builder, "Current phase", ledger.CurrentPhase)
	if ledger.ChangedFilesSource == "workspace_diff" {
		paths := normalizePaths(ledger.ChangedFiles)
		if len(paths) > 0 {
			builder.WriteString("Observed file changes in this session:\n")
			for i, path := range paths {
				if i == 12 {
					fmt.Fprintf(&builder, "- … %d more; open the full ledger for all entries\n", len(paths)-i)
					break
				}
				fmt.Fprintf(&builder, "- %s\n", strconv.Quote(path))
			}
		}
	} else if ledger.ChangedFilesSource == "reported" {
		WriteList(&builder, "Reported file changes (unverified)", ledger.ChangedFiles, 12)
	}
	WriteList(&builder, "Validation", ledger.Validation, 8)
	if ledger.DecisionsExplicit {
		WriteList(&builder, "Recorded decisions", ledger.Decisions, 8)
	}
	WriteList(&builder, "Risks", ledger.Risks, 6)
	WriteList(&builder, "Blockers", ledger.Blockers, 6)
	WriteList(&builder, "Next steps", ledger.NextSteps, 8)
	return TruncateText(builder.String(), 4000)
}

func WorkflowSummaries(payload events.ToolCallPayload) ([]string, []string) {
	if payload.Name != "workflow" || strings.TrimSpace(payload.Output) == "" {
		return nil, nil
	}
	var view struct {
		WorkflowID string `json:"workflow_id"`
		Status     string `json:"status"`
		Completed  int    `json:"completed"`
		Failed     int    `json:"failed"`
		Nodes      []struct {
			ID            string `json:"id"`
			Status        string `json:"status"`
			ResultPreview string `json:"result_preview"`
			Error         string `json:"error"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(payload.Output), &view); err != nil {
		return nil, nil
	}
	workflowID := strings.TrimSpace(view.WorkflowID)
	if workflowID == "" {
		workflowID = "workflow"
	}
	var decisions, blockers []string
	if view.Status == "completed" {
		decisions = append(decisions, fmt.Sprintf("workflow %s completed: %d nodes", workflowID, view.Completed))
	}
	if view.Failed > 0 {
		blockers = append(blockers, fmt.Sprintf("workflow %s has %d failed nodes", workflowID, view.Failed))
	}
	for _, node := range view.Nodes {
		nodeID := strings.TrimSpace(node.ID)
		if nodeID == "" {
			continue
		}
		if strings.TrimSpace(node.ResultPreview) != "" && node.Status == "completed" {
			decisions = append(decisions, fmt.Sprintf("workflow %s/%s: %s", workflowID, nodeID, TruncateText(node.ResultPreview, 220)))
		}
		if strings.TrimSpace(node.Error) != "" {
			blockers = append(blockers, fmt.Sprintf("workflow %s/%s failed: %s", workflowID, nodeID, TruncateText(node.Error, 180)))
		}
	}
	return decisions, blockers
}

func eventSummaries(all []events.Event, turnID string) (commands []Command, validation, risks, blockers []string) {
	for _, event := range all {
		if strings.TrimSpace(event.TurnID) != turnID {
			continue
		}
		switch event.Type {
		case events.EventToolCallFinished:
			payload := decodeToolPayload(event.Payload)
			if cmd := commandFromTool(payload); cmd.Command != "" {
				cmd.At = event.Timestamp
				commands = append(commands, cmd)
				if isValidationCommand(cmd.Command) {
					validation = append(validation, cmd.Summary)
				}
			}
			if strings.TrimSpace(payload.Error) != "" {
				risks = append(risks, fmt.Sprintf("%s failed: %s", payload.Name, TruncateText(payload.Error, 180)))
			}
			_, foundBlockers := WorkflowSummaries(payload)
			blockers = append(blockers, foundBlockers...)
		case events.EventSubagentJobUpdated:
			payload := decodeSubagentPayload(event.Payload)
			if strings.TrimSpace(payload.Error) != "" {
				blockers = append(blockers, fmt.Sprintf("subagent %s failed: %s", payload.JobID, TruncateText(payload.Error, 180)))
			}
		}
	}
	return commands, validation, risks, blockers
}

func readOptionalFile(path string) ([]byte, bool, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		return data, true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return nil, false, err
}

func normalizeStrings(items []string, limit int) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		item = TruncateText(item, 320)
		if item == "" {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func trimCommands(items []Command, limit int) []Command {
	out := make([]Command, 0, len(items))
	for _, item := range items {
		item.Command = TruncateText(item.Command, 240)
		item.Summary = TruncateText(item.Summary, 240)
		if item.Command != "" {
			out = append(out, item)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func trimTurns(items []Turn, limit int) []Turn {
	out := make([]Turn, 0, len(items))
	for _, item := range items {
		item.User = TruncateText(item.User, 180)
		item.Summary = TruncateText(item.Summary, 260)
		if item.TurnID != "" {
			out = append(out, item)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func normalizePaths(paths []string) []string {
	result := make([]string, 0, len(paths))
	seen := make(map[string]bool, len(paths))
	for _, path := range paths {
		path = filepath.ToSlash(path)
		if path != "" && !seen[path] {
			seen[path] = true
			result = append(result, path)
		}
	}
	return result
}

func writeLine(builder *strings.Builder, label, value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	builder.WriteString(label)
	builder.WriteString(": ")
	builder.WriteString(value)
	builder.WriteByte('\n')
}

func WriteList(builder *strings.Builder, label string, values []string, limit int) {
	total := len(normalizeStrings(values, 0))
	values = normalizeStrings(values, limit)
	if len(values) == 0 {
		return
	}
	builder.WriteString(label)
	builder.WriteString(":\n")
	for _, value := range values {
		builder.WriteString("- ")
		builder.WriteString(value)
		builder.WriteByte('\n')
	}
	if total > len(values) {
		fmt.Fprintf(builder, "- … %d more; open the full ledger for all entries\n", total-len(values))
	}
}

func decodeToolPayload(value any) events.ToolCallPayload {
	if payload, ok := value.(events.ToolCallPayload); ok {
		return payload
	}
	data, _ := json.Marshal(value)
	var payload events.ToolCallPayload
	_ = json.Unmarshal(data, &payload)
	return payload
}

func decodeSubagentPayload(value any) events.SubagentJobPayload {
	if payload, ok := value.(events.SubagentJobPayload); ok {
		return payload
	}
	data, _ := json.Marshal(value)
	var payload events.SubagentJobPayload
	_ = json.Unmarshal(data, &payload)
	return payload
}

func commandFromTool(payload events.ToolCallPayload) Command {
	if payload.Name != "bash" && payload.Name != "background" {
		return Command{}
	}
	command := ""
	for _, key := range []string{"command", "cmd"} {
		if value, ok := payload.Input[key].(string); ok && command == "" {
			command = value
		}
	}
	status, summary := "ok", TruncateText(payload.Output, 180)
	if strings.TrimSpace(payload.Error) != "" {
		status, summary = "error", TruncateText(payload.Error, 180)
	}
	return Command{Command: strings.TrimSpace(command), Status: status, Summary: summary}
}

func isValidationCommand(command string) bool {
	command = strings.ToLower(command)
	for _, marker := range []string{"go test", "pnpm", "npm test", "pytest", "cargo test", "git diff --check"} {
		if strings.Contains(command, marker) {
			return true
		}
	}
	return false
}

func TruncateText(text string, limit int) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if limit <= 0 {
		return text
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	if limit <= 1 {
		return string(runes[:limit])
	}
	return string(runes[:limit-1]) + "…"
}
