package backend

import (
	"context"
	"strings"

	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/sessionstore"
)

func (s *Service) Subscribe(ctx context.Context, sessionID string, sink events.Sink) error {
	return s.SubscribeReplay(ctx, sessionID, sink, EventReplayOptions{})
}

// SubscribeReplay attaches a live sink and optionally replays recent timeline
// events before streaming new events. Live events that arrive during replay are
// buffered and delivered after replay, so reconnects do not miss the current turn.
func (s *Service) SubscribeReplay(ctx context.Context, sessionID string, sink events.Sink, replay EventReplayOptions) error {
	return s.SubscribeReplayWithReady(ctx, SessionRef{SessionID: sessionID}, sink, replay, nil)
}

// SubscribeReplayWithReady notifies a transport after authorization and cursor
// validation, before emitting replay or live events.
func (s *Service) SubscribeReplayWithReady(ctx context.Context, ref SessionRef, sink events.Sink, replay EventReplayOptions, ready func(SessionRef)) error {
	session, err := s.requireSessionRef(ctx, ref)
	if err != nil {
		return err
	}
	if sink == nil {
		sink = events.NopSink
	}
	replay.TurnID = strings.TrimSpace(replay.TurnID)
	liveCh := make(chan events.Event, 256)
	unsubscribe := session.events.Attach(events.SinkFunc(func(event events.Event) {
		if replay.TurnID != "" && event.TurnID != replay.TurnID {
			return
		}
		select {
		case <-ctx.Done():
		case liveCh <- event:
		}
	}))
	defer unsubscribe()

	ref = SessionRef{OwnerNodeID: session.ownerNodeID, SessionID: session.id}
	entries := session.replayEvents(replay)
	first, err := replayStart(ref, entries, replay.After)
	if err != nil {
		return err
	}
	if ready != nil {
		ready(ref)
	}
	replayed := make(map[string]struct{}, len(entries))
	for _, event := range entries {
		replayed[sessionstore.ReplayKey(event)] = struct{}{}
	}
	for _, event := range entries[first:] {
		sink.Emit(event)
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event := <-liveCh:
			key := sessionstore.ReplayKey(event)
			if _, ok := replayed[key]; ok {
				delete(replayed, key)
				continue
			}
			sink.Emit(event)
		}
	}
}

// AttachSink registers a live in-process sink and returns an unsubscribe function.
func (s *Service) AttachSink(sessionID string, sink events.Sink) (func(), error) {
	return s.AttachSessionSink(context.Background(), sessionID, sink)
}

// AttachSessionSink attaches a live in-process consumer with the session's
// owner check. Clients that need replay use SubscribeReplay.
func (s *Service) AttachSessionSink(ctx context.Context, sessionID string, sink events.Sink) (func(), error) {
	session, err := s.requireSessionFor(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return session.events.Attach(sink), nil
}
