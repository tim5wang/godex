package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
)

func TestFreeHandMeterStatusRoundAndContext(t *testing.T) {
	m := &freeHandMeter{started: time.Now()}
	got := m.status(1234, 8000)
	want := "[run] round 1 | context ~1234/8000 tokens"
	if !strings.HasPrefix(got, want) {
		t.Fatalf("status prefix = %q, want prefix %q", got, want)
	}

	m.record(&protocol.Response{Usage: &protocol.Usage{InputTokens: 1, OutputTokens: 1}})
	if got := m.status(1, 2); !strings.Contains(got, "[run] round 2 | context ~") {
		t.Fatalf("status = %q, want round 2 marker", got)
	}
}

func TestFreeHandMeterReportsCumulativeUsage(t *testing.T) {
	m := &freeHandMeter{started: time.Now()}
	m.record(&protocol.Response{Usage: &protocol.Usage{
		InputTokens:      80,
		CacheReadTokens:  15,
		CacheWriteTokens: 5,
		OutputTokens:     7,
	}})

	got := m.status(100, 200)
	if !strings.Contains(got, "reported input 100 (cached 15) output 7") {
		t.Fatalf("status = %q, want reported usage substring", got)
	}
	if !strings.Contains(got, "cache write 5") {
		t.Fatalf("status = %q, want cache write tokens", got)
	}
	if !strings.Contains(got, "read 15%") {
		t.Fatalf("status = %q, want read percentage", got)
	}

	m.record(&protocol.Response{Usage: &protocol.Usage{
		InputTokens:      20,
		CacheReadTokens:  15,
		CacheWriteTokens: 5,
		OutputTokens:     3,
	}})
	got = m.status(100, 200)
	if !strings.Contains(got, "reported input 140 (cached 30) output 10") {
		t.Fatalf("status = %q, want cumulative reported usage", got)
	}
}

func TestFreeHandMeterSkipsEstimatedUsage(t *testing.T) {
	m := &freeHandMeter{started: time.Now()}
	m.record(&protocol.Response{})
	m.record(&protocol.Response{Usage: &protocol.Usage{Estimated: true, InputTokens: 1000, OutputTokens: 500}})

	got := m.status(10, 20)
	if strings.Contains(got, "reported input") {
		t.Fatalf("status = %q, must not report input without reported usage", got)
	}
	if !strings.Contains(got, "[run] round 3 | context ~") {
		t.Fatalf("status = %q, want round 3 marker", got)
	}
}

func TestFreeHandMeterRecordToolCounts(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	m := &freeHandMeter{started: time.Now()}
	m.recordTool(conversation.ExecutedTool{Name: "read_file"})
	m.recordTool(conversation.ExecutedTool{Name: "write_file"})
	m.recordTool(conversation.ExecutedTool{Name: "edit_file"})
	m.recordTool(conversation.ExecutedTool{Name: "write_file", Error: "boom"})
	m.recordTool(conversation.ExecutedTool{Name: "edit_file", TimedOut: true})
	m.recordTool(conversation.ExecutedTool{Name: "edit_file", ExitCode: intPtr(2)})
	m.recordTool(conversation.ExecutedTool{Name: "write_file", ExitCode: intPtr(0)})

	if m.tools != 7 {
		t.Fatalf("tools = %d, want 7", m.tools)
	}
	if m.errors != 3 {
		t.Fatalf("errors = %d, want 3", m.errors)
	}
	if m.writes != 3 {
		t.Fatalf("writes = %d, want 3", m.writes)
	}

	got := m.status(1, 2)
	if !strings.Contains(got, "tools 7 (errors 3, writes 3)") {
		t.Fatalf("status = %q, want tool counters", got)
	}
}

func TestFreeHandMeterNoToolCountersBeforeTools(t *testing.T) {
	m := &freeHandMeter{started: time.Now()}
	if got := m.status(1, 2); strings.Contains(got, "tools ") {
		t.Fatalf("status = %q, must not report tools before any tool ran", got)
	}
}
