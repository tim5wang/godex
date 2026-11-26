package backend

import (
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/core/flow"
	"github.com/tim5wang/godex/internal/platform/logger"
)

func (s *flowSessionScheduler) syncPeriodicLanes(ref flowSessionRef, spec *flow.SessionWorkflowSpec) {
	desired := make(map[flowSessionJobKey]flowSessionPeriodicLane)
	if spec != nil {
		lanes := make(map[string]flow.SessionLane, len(spec.Lanes))
		for _, lane := range spec.Lanes {
			if lane.Cadence == flow.SessionLaneCadencePeriodic || lane.Cadence == flow.SessionLaneCadenceHybrid {
				lanes[lane.ID] = lane
			}
		}
		for _, trigger := range spec.Triggers {
			lane, exists := lanes[trigger.LaneID]
			if !exists {
				continue
			}
			key := flowSessionJobKey{flowSessionRef: ref, laneID: lane.ID}
			desired[key] = flowSessionPeriodicLane{
				key: key, eventType: trigger.EventType, lane: lane,
				next:    time.Now().Add(time.Duration(lane.IntervalMS) * time.Millisecond),
				enabled: true,
			}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.periodic {
		if key.flowSessionRef == ref {
			if _, keep := desired[key]; !keep {
				delete(s.periodic, key)
			}
		}
	}
	for key, initial := range desired {
		if s.periodic[key] == nil {
			s.periodic[key] = &initial
		} else {
			s.periodic[key].enabled = true
		}
	}
}

func (s *flowSessionScheduler) setPeriodicActive(ref flowSessionRef, active bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, scheduled := range s.periodic {
		if key.flowSessionRef != ref {
			continue
		}
		scheduled.enabled = active
		if active {
			scheduled.next = time.Now().Add(time.Duration(scheduled.lane.IntervalMS) * time.Millisecond)
		}
	}
}

func (s *flowSessionScheduler) periodicLaneKeys(ref flowSessionRef, spec *flow.SessionWorkflowSpec) map[flowSessionJobKey]struct{} {
	keys := make(map[flowSessionJobKey]struct{})
	if spec == nil {
		return keys
	}
	lanes := make(map[string]struct{}, len(spec.Lanes))
	for _, lane := range spec.Lanes {
		if lane.Cadence == flow.SessionLaneCadencePeriodic || lane.Cadence == flow.SessionLaneCadenceHybrid {
			lanes[lane.ID] = struct{}{}
		}
	}
	for _, trigger := range spec.Triggers {
		if _, exists := lanes[trigger.LaneID]; exists {
			keys[flowSessionJobKey{flowSessionRef: ref, laneID: trigger.LaneID}] = struct{}{}
		}
	}
	return keys
}

func (s *flowSessionScheduler) wakePendingSignals() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, signals := range s.signals {
		if len(signals) > 0 {
			s.scheduleLocked(key)
		}
	}
}

func (s *flowSessionScheduler) schedulePendingSignals(ref flowSessionRef) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.schedulePendingSignalsLocked(ref)
}

func (s *flowSessionScheduler) schedulePendingSignalsLocked(ref flowSessionRef) {
	for key, signals := range s.signals {
		if key.flowSessionRef == ref && len(signals) > 0 {
			s.scheduleLocked(key)
		}
	}
}

func (s *flowSessionScheduler) dispatchDuePeriodicLanes() {
	type dueSignal struct {
		ref   flowSessionRef
		input agent.FlowSessionEventInput
	}
	now := time.Now()
	var due []dueSignal
	s.mu.Lock()
	for _, scheduled := range s.periodic {
		if !scheduled.enabled || now.Before(scheduled.next) {
			continue
		}
		interval := time.Duration(scheduled.lane.IntervalMS) * time.Millisecond
		missed := now.Sub(scheduled.next)/interval + 1
		scheduled.next = scheduled.next.Add(missed * interval)
		scheduled.sequence++
		lane := scheduled.lane
		due = append(due, dueSignal{
			ref: scheduled.key.flowSessionRef,
			input: agent.FlowSessionEventInput{
				Source:         "godex-lane:" + lane.ID,
				SourceSequence: scheduled.sequence,
				Type:           scheduled.eventType,
				Payload:        []byte(`{}`),
				LaneID:         lane.ID,
				LaneClass:      lane.Class,
				DeadlineMS:     lane.DeadlineMS,
				OverloadPolicy: lane.OverloadPolicy,
			},
		})
	}
	s.mu.Unlock()
	for _, item := range due {
		if _, err := s.publishSignal(item.ref, item.input); err != nil && s.ctx.Err() == nil {
			logger.Warnf("Flow session periodic lane enqueue failed flow=%s session=%s lane=%s: %v",
				item.ref.flowID, item.ref.sessionID, item.input.LaneID, err)
		}
	}
}
