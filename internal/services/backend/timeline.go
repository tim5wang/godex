package backend

import (
	"context"
	"strings"

	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/services/timelineprojection"
	"github.com/tim5wang/godex/internal/tools"
)

type CompactionRecord = timelineprojection.Compaction

// Compactions returns the full compaction history for one session. It merges
// durable snapshot_ready+compacted=true events from the session timeline with
// historical summary messages persisted in the session state, so early
// compactions that fell out of the recorder window are still reported.
func (s *Service) Compactions(ctx context.Context, sessionID string) ([]CompactionRecord, error) {
	session, err := s.requireSession(sessionID)
	if err != nil {
		return nil, err
	}
	return timelineprojection.Compactions(s.readSessionTimeline(sessionID), session.agent.GetMessages()), nil
}

func (s *Service) ContextSummary(ctx context.Context, sessionID string) (tools.ContextInspection, error) {
	session, err := s.requireSession(sessionID)
	if err != nil {
		return tools.ContextInspection{}, err
	}
	return session.agent.InspectContext(ctx, sessionID)
}

// SessionSummary returns a lightweight runtime summary for one session.
func (s *Service) SessionSummary(ctx context.Context, sessionID string) (tools.SessionSummary, error) {
	_ = ctx
	session, err := s.requireSession(sessionID)
	if err != nil {
		return tools.SessionSummary{}, err
	}
	snapshot := s.snapshotFromSession(session)
	return tools.SessionSummary{
		SessionID:              snapshot.SessionID,
		Channel:                strings.TrimSpace(snapshot.Locator.Channel),
		Key:                    strings.TrimSpace(snapshot.Locator.Key),
		UserID:                 strings.TrimSpace(snapshot.Locator.UserID),
		MessageCount:           len(snapshot.Messages),
		ActiveSkillCount:       len(snapshot.ActiveSkills),
		PendingPermissionCount: len(snapshot.PendingPermissions),
		Running:                snapshot.Running,
		UpdatedAt:              snapshot.UpdatedAt,
	}, nil
}

// Timeline returns recent structured runtime events for one session.
func (s *Service) Timeline(ctx context.Context, sessionID string, limit int) ([]events.Event, error) {
	session, err := s.requireSessionFor(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if session.timeline == nil {
		return nil, nil
	}
	return session.timeline.Entries(limit), nil
}

// TimelinePage returns a durable newest-first page sourced from the full
// session event journal when available.
func (s *Service) TimelinePage(ctx context.Context, sessionID string, req TimelinePageRequest) (TimelinePage, error) {
	if _, err := s.requireSessionFor(ctx, sessionID); err != nil {
		return TimelinePage{}, err
	}
	page, err := timelineprojection.PageTimeline(s.readSessionTimeline(sessionID), timelineprojection.PageRequest{
		Limit: req.Limit, Cursor: req.Cursor, Types: req.Types, Query: req.Query, JobID: req.JobID, TurnID: req.TurnID,
	})
	if err != nil {
		return TimelinePage{}, err
	}
	return TimelinePage{
		Items: page.Items, NextCursor: page.NextCursor, HasMore: page.HasMore, Total: page.Total,
	}, nil
}

// ListSubagents returns durable subagent jobs scoped to one session.
