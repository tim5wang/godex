package backend

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
)

func TestSessionRefAndReplaySurviveReload(t *testing.T) {
	forEachSessionBackend(t, func(t *testing.T, cfg *config.Config) {
		cfg.Control.NodeID = "original-node"
		ctx := memory.WithOwner(t.Context(), memory.Owner{TenantID: "tenant-a", UserID: "owner"})
		const report, continuation = "Orders API will publish to Queue.", "Queue consumers reconcile the order state."
		caller := &stubCaller{responses: []protocol.Response{
			{Content: []protocol.Block{protocol.TextBlock(report)}, StopReason: "length"},
			{Content: []protocol.Block{protocol.TextBlock(continuation)}},
		}}
		service := newTestService(cfg, caller)
		locator := SessionLocator{Channel: "web", Key: "shared-entry", UserID: "display-name"}
		opened, err := service.OpenSession(ctx, locator)
		if err != nil || opened.Ref == nil {
			t.Fatalf("open session by locator: %+v, %v", opened, err)
		}
		ref := *opened.Ref
		if ref.OwnerNodeID != cfg.Control.NodeID || ref.SessionID != opened.SessionID {
			t.Fatalf("unexpected canonical reference: %+v", ref)
		}
		envelope := message.NewTextEnvelope(message.SourceHeartbeat, ref.SessionID, "display-name", "record replay", time.Now())
		envelope.Metadata = map[string]string{"entrypoint": "fake", "actor_user_id": "fake", "actor_tenant_id": "fake"}
		result, err := service.SubmitTurn(ctx, ref, envelope, TurnOptions{Entrypoint: TurnEntrypointHTTP})
		if err != nil {
			t.Fatalf("persist turn: %v", err)
		}
		snapshot := waitForBackendSnapshot(t, service, ref.SessionID, func(view Snapshot) bool { return !view.Running })
		record, err := service.GetTurn(ctx, ref.SessionID, result.TurnID)
		if err != nil || record.Envelope == nil {
			t.Fatalf("read completed turn: %+v, %v", record, err)
		}
		if record.Delivery == nil || record.Delivery.ID == "" || record.Delivery.Text != report+"\n\n"+continuation {
			t.Fatalf("turn delivery lost length continuation: %+v", record.Delivery)
		}
		metadata := record.Envelope.Metadata
		if record.Envelope.Source != message.SourceGateway || metadata["entrypoint"] != "http" ||
			metadata["actor_user_id"] != "owner" || metadata["actor_tenant_id"] != "tenant-a" {
			t.Fatalf("turn provenance used untrusted envelope values: %+v", record.Envelope)
		}
		cursor := firstAcceptanceCursor(t, ref, result.TurnID, snapshot.Timeline)

		reloadedConfig := *cfg
		reloadedConfig.Control.NodeID = "renamed-node"
		reloaded := newTestService(&reloadedConfig, &stubCaller{})
		wrongNode := SessionRef{OwnerNodeID: reloadedConfig.Control.NodeID, SessionID: ref.SessionID}
		if _, err := reloaded.OpenSessionRef(ctx, wrongNode); !errors.Is(err, ErrSessionNotFound) {
			t.Fatalf("wrong owner node should not open session: %v", err)
		}
		otherContext, cancelOther := context.WithTimeout(t.Context(), time.Second)
		defer cancelOther()
		otherOwner := memory.WithOwner(otherContext, memory.Owner{TenantID: "tenant-b", UserID: "owner"})
		if _, err := reloaded.OpenSessionRef(otherOwner, ref); !errors.Is(err, ErrSessionNotFound) {
			t.Fatalf("other tenant opened stored session: %v", err)
		}
		second, err := reloaded.OpenSessionRef(ctx, ref)
		if err != nil || second.Ref == nil || *second.Ref != ref || second.Locator.Key != locator.Key {
			t.Fatalf("reopen by stored reference: %+v, %v", second, err)
		}
		restored, err := reloaded.GetTurn(ctx, ref.SessionID, result.TurnID)
		if err != nil || restored.Delivery == nil || restored.Delivery.Text != record.Delivery.Text || restored.Delivery.ID != record.Delivery.ID {
			t.Fatalf("restored turn delivery = %+v, %v", restored, err)
		}
		if _, err := reloaded.SubmitTurn(otherOwner, ref, envelope, TurnOptions{Entrypoint: TurnEntrypointHTTP}); !errors.Is(err, ErrSessionNotFound) {
			t.Fatalf("other tenant submitted to resident session: %v", err)
		}
		if _, err := reloaded.AttachSessionSink(otherOwner, ref.SessionID, events.NopSink); !errors.Is(err, ErrSessionNotFound) {
			t.Fatalf("other tenant attached to resident session: %v", err)
		}
		if err := reloaded.SubscribeReplay(otherOwner, ref.SessionID, events.NopSink, EventReplayOptions{After: cursor}); !errors.Is(err, ErrSessionNotFound) {
			t.Fatalf("other tenant reconnected to resident session: %v", err)
		}

		replayCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		var got []events.Event
		err = reloaded.SubscribeReplay(replayCtx, ref.SessionID, events.SinkFunc(func(event events.Event) {
			got = append(got, event)
			if event.Type == events.EventTurnCompleted {
				cancel()
			}
		}), EventReplayOptions{After: cursor, TurnID: result.TurnID})
		if !errors.Is(err, context.Canceled) || len(got) == 0 ||
			got[0].Type == events.EventUserMessageAccepted || got[len(got)-1].Type != events.EventTurnCompleted {
			t.Fatalf("replay after reload: %+v, %v", got, err)
		}
		data, err := json.Marshal(got[len(got)-1].Payload)
		if err != nil {
			t.Fatal(err)
		}
		var completion events.TurnPayload
		if err := json.Unmarshal(data, &completion); err != nil || completion.Delivery == nil ||
			completion.Delivery.ID != record.Delivery.ID || completion.Delivery.Text != record.Delivery.Text {
			t.Fatalf("replayed turn delivery = %+v, %v", completion.Delivery, err)
		}

		expiryCtx, cancelExpiry := context.WithTimeout(ctx, time.Second)
		defer cancelExpiry()
		if err := reloaded.SubscribeReplay(expiryCtx, ref.SessionID, events.NopSink, EventReplayOptions{After: cursor, Limit: 1}); !errors.Is(err, ErrReplayCursorExpired) {
			t.Fatalf("cursor outside retained replay window: %v", err)
		}
	})
}

func firstAcceptanceCursor(t *testing.T, ref SessionRef, turnID string, timeline []events.Event) ReplayCursor {
	t.Helper()
	for _, event := range timeline {
		if event.TurnID == turnID && event.Type == events.EventUserMessageAccepted {
			return EventCursor(ref, event)
		}
	}
	t.Fatalf("could not find accepted event for turn %s", turnID)
	return ""
}
