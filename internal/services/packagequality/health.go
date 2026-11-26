// Package packagequality derives tool reliability from persisted session events.
package packagequality

import (
	"encoding/json"
	"sort"
	"strings"

	pkgregistry "github.com/tim5wang/godex/internal/core/packages"
	"github.com/tim5wang/godex/internal/domain/events"
)

var KnownBundles = []string{
	"core_code", "planning", "background", "task_board", "team",
	"subagent", "mcp", "web", "browser", "desktop", "packages",
}

// ToolHealth summarizes completed tool calls across bounded session timelines.
func ToolHealth(inspectedSessions int, timelines [][]events.Event) pkgregistry.ToolHealthSummary {
	byTool := map[string]*pkgregistry.ToolStat{}
	summary := pkgregistry.ToolHealthSummary{InspectedSessions: inspectedSessions}
	for _, timeline := range timelines {
		for _, event := range timeline {
			if event.Type != events.EventToolCallFinished {
				continue
			}
			name, errText := toolPayloadNameAndError(event.Payload)
			if name == "" {
				continue
			}
			row := byTool[name]
			if row == nil {
				row = &pkgregistry.ToolStat{Name: name}
				byTool[name] = row
			}
			row.Total++
			summary.TotalRuns++
			if errText != "" {
				row.Failure++
				row.LastFailure = normalizeFailureReason(errText)
				summary.FailureRuns++
			} else {
				row.Success++
				summary.SuccessRuns++
			}
		}
	}
	rows := make([]pkgregistry.ToolStat, 0, len(byTool))
	for _, row := range byTool {
		row.SuccessRate = percent(row.Success, row.Total)
		rows = append(rows, *row)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Total == rows[j].Total {
			return rows[i].Name < rows[j].Name
		}
		return rows[i].Total > rows[j].Total
	})
	summary.ByTool = rows
	summary.SuccessRate = percent(summary.SuccessRuns, summary.TotalRuns)
	return summary
}

func toolPayloadNameAndError(payload any) (string, string) {
	switch value := payload.(type) {
	case events.ToolCallPayload:
		return strings.TrimSpace(value.Name), strings.TrimSpace(value.Error)
	case map[string]any:
		return stringFromAny(value["name"]), stringFromAny(value["error"])
	default:
		data, _ := json.Marshal(payload)
		var decoded map[string]any
		if json.Unmarshal(data, &decoded) != nil {
			return "", ""
		}
		return stringFromAny(decoded["name"]), stringFromAny(decoded["error"])
	}
}

func stringFromAny(value any) string {
	if text, ok := value.(string); ok {
		return strings.TrimSpace(text)
	}
	return ""
}

func normalizeFailureReason(value string) string {
	for _, line := range strings.Split(value, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(line) > 120 {
			return line[:117] + "..."
		}
		return line
	}
	return "Unknown failure"
}

func percent(value, total int) float64 {
	if total <= 0 {
		return 0
	}
	return float64(value*1000/total) / 10
}
