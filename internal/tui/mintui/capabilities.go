package mintui

import (
	"context"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/toolruntime"
)

func (s *Session) capabilitiesCommand(ctx context.Context, sessionID string, args []string) (string, error) {
	switch {
	case len(args) == 0:
		snapshot, err := s.backend.Snapshot(ctx, sessionID)
		if err != nil {
			return "", err
		}
		for i := len(snapshot.Turns) - 1; i >= 0; i-- {
			turn := snapshot.Turns[i]
			if turn.Capabilities != nil {
				return formatTurnCapabilities(turn.ID, *turn.Capabilities), nil
			}
		}
		return "This conversation has no recorded task capabilities.\n", nil
	case len(args) == 1 && args[0] != "revoke":
		turn, err := s.backend.GetTurn(ctx, sessionID, args[0])
		if err != nil {
			return "", err
		}
		if turn.Capabilities == nil {
			return fmt.Sprintf("Turn %s has no recorded task capabilities.\n", turn.ID), nil
		}
		return formatTurnCapabilities(turn.ID, *turn.Capabilities), nil
	case len(args) == 2 && args[0] == "revoke":
		summary, err := s.backend.RevokeTurnCapabilities(ctx, sessionID, args[1])
		if err != nil {
			return "", err
		}
		return formatTurnCapabilities(args[1], summary), nil
	case len(args) == 3 && args[0] == "revoke":
		summary, err := s.backend.RevokeTurnCapability(ctx, sessionID, args[1], args[2])
		if err != nil {
			return "", err
		}
		return formatTurnCapabilities(args[1], summary), nil
	default:
		return "", fmt.Errorf("use /capabilities [turn-id] or /capabilities revoke <turn-id> [action]")
	}
}

func formatTurnCapabilities(turnID string, summary toolruntime.TaskCapabilitySummary) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Task capabilities · %s\n%s · %d / %d calls used\n", turnID,
		strings.ReplaceAll(summary.State, "_", " "), summary.CallsStarted, summary.CallLimit)
	fmt.Fprintf(&out, "Resource %s\nAuthorization %s · %s\n", summary.Resource, summary.Authorization, summary.PolicyVersion)
	if len(summary.Allowed) > 0 {
		fmt.Fprintf(&out, "Candidate actions %s\n", strings.Join(summary.Allowed, ", "))
	}
	if len(summary.RevokedActions) > 0 {
		fmt.Fprintf(&out, "Revoked actions %s\n", strings.Join(summary.RevokedActions, ", "))
	}
	if len(summary.Selected) > 0 {
		fmt.Fprintf(&out, "Selected %s\n", strings.Join(summary.Selected, ", "))
	}
	if len(summary.Active) > 0 {
		fmt.Fprintf(&out, "Loaded %s\n", strings.Join(summary.Active, ", "))
	}
	if len(summary.Receipts) > 0 {
		out.WriteString("Action receipts\n")
	}
	for _, receipt := range summary.Receipts {
		fmt.Fprintf(&out, "- %s · %s", receipt.Action, strings.ReplaceAll(receipt.Status, "_", " "))
		if receipt.Ref != "" {
			fmt.Fprintf(&out, " · %s", receipt.Ref)
		}
		out.WriteByte('\n')
	}
	return out.String()
}
