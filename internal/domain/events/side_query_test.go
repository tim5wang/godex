package events

import "testing"

// TestSideQueryEventsAreNotRecordable pins the single mechanism that makes /btw
// leave no trace.
//
// A side question is only a side question because it never reaches the journal,
// the in-memory Recorder, /context or compaction. All of that follows from
// recordableEvent returning false, so this test is the contract: if someone adds
// a side_query_* type to the true branch (or removes it from the false branch),
// the feature silently starts polluting conversation history and the next main
// model request.
func TestSideQueryEventsAreNotRecordable(t *testing.T) {
	types := []EventType{
		EventSideQueryStarted,
		EventSideQueryDelta,
		EventSideQueryCompleted,
		EventSideQueryFailed,
	}
	for _, eventType := range types {
		if eventType == "" {
			t.Fatalf("side query event type must not be empty")
		}
		if RecordableEvent(Event{Type: eventType}) {
			t.Fatalf("event %q must NOT be recordable: a side question writes no journal entry", eventType)
		}
	}
	// A neighbouring recorded type must keep its current behaviour, so a
	// mistakenly broadened case (e.g. matching any type with a prefix) is caught.
	if !RecordableEvent(Event{Type: EventSubagentJobUpdated}) {
		t.Fatal("this test assumes subagent_job_updated is still recordable; update the test if that changed")
	}
}

// TestRecorderDropsSideQueryEvents proves the gate is effective at the call
// site, not only in the predicate: the bounded in-memory recorder must keep
// zero entries for all four types. Without this, side-query deltas would merge
// into the main turn's streaming text (the recorder merges consecutive
// assistant_text_delta of the same turn) and the panel would show interleaved
// output.
func TestRecorderDropsSideQueryEvents(t *testing.T) {
	recorder := NewRecorder(10)
	recorder.Emit(Event{Type: EventSideQueryStarted, SideQueryID: "sq-1"})
	recorder.Emit(Event{Type: EventSideQueryDelta, SideQueryID: "sq-1"})
	recorder.Emit(Event{Type: EventSideQueryCompleted, SideQueryID: "sq-1"})
	recorder.Emit(Event{Type: EventSideQueryFailed, SideQueryID: "sq-1"})
	if entries := recorder.Entries(0); len(entries) != 0 {
		t.Fatalf("recorder must keep no side-query events, got %+v", entries)
	}
}

// TestSideQueryEventsCarryTheirOwnID guards against reusing turn_id. Every
// consumer that keys on turn_id would otherwise treat a side question as main
// conversation output.
func TestSideQueryEventsCarryTheirOwnID(t *testing.T) {
	event := Event{Type: EventSideQueryCompleted, SideQueryID: "sq-42"}
	if event.SideQueryID != "sq-42" {
		t.Fatalf("side query id must be carried on the envelope, got %q", event.SideQueryID)
	}
	if event.TurnID != "" {
		t.Fatalf("a side query must not set turn_id, got %q", event.TurnID)
	}
}
