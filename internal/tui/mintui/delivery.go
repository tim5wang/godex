package mintui

import (
	"context"
	"fmt"
	"strings"

	rtbackend "github.com/tim5wang/godex/internal/services/backend"
)

func (s *Session) deliveryCommand(ctx context.Context, sessionID string, args []string) (string, error) {
	if len(args) == 1 {
		turn, err := s.backend.GetTurn(ctx, sessionID, args[0])
		if err != nil {
			return "", err
		}
		return formatTurnDelivery(turn)
	}
	if len(args) != 0 {
		return "", fmt.Errorf("use /delivery [turn-id]")
	}
	snapshot, err := s.backend.Snapshot(ctx, sessionID)
	if err != nil {
		return "", err
	}
	for i := len(snapshot.Turns) - 1; i >= 0; i-- {
		if snapshot.Turns[i].Delivery != nil {
			return formatTurnDelivery(&snapshot.Turns[i])
		}
	}
	return "", fmt.Errorf("this conversation has no saved delivery")
}

func formatTurnDelivery(turn *rtbackend.TurnRecord) (string, error) {
	if turn == nil || turn.Delivery == nil {
		return "", fmt.Errorf("turn delivery not found")
	}
	delivery := turn.Delivery
	sections := []string{
		delivery.Text, delivery.Failure,
		deliveryReference("Approval", delivery.PendingRequestID),
		deliveryReference("Attachments", strings.Join(delivery.AttachmentIDs, ", ")),
	}
	for _, ref := range delivery.References {
		sections = append(sections, deliveryReference(ref.Kind, ref.ResourceID+"/"+ref.ID))
	}
	return strings.TrimSpace(strings.Join(sections, "\n")) + "\n", nil
}

func deliveryReference(label, id string) string {
	if id == "" {
		return ""
	}
	return label + " · " + id
}
