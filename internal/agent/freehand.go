package agent

import (
	"fmt"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
)

// freeHandMeter belongs to one RunWithOptions call. It updates the volatile
// tail without writing status messages into the conversation.
type freeHandMeter struct {
	started               time.Time
	rounds, reported      int
	input, output, cached int64
}

func (m *freeHandMeter) record(resp *protocol.Response) {
	if resp == nil {
		return
	}
	m.rounds++
	u := resp.Usage
	if u == nil || u.Estimated {
		return
	}
	m.reported++
	m.input += int64(u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens)
	m.cached += int64(u.CacheReadTokens)
	m.output += int64(u.OutputTokens)
}

func (m *freeHandMeter) status(estimate, window int) string {
	line := fmt.Sprintf("[run] round %d | context ~%d/%d tokens | elapsed %s", m.rounds+1, estimate, window, time.Since(m.started).Round(time.Second))
	if m.reported > 0 {
		line += fmt.Sprintf(" | reported input %d (cached %d) output %d", m.input, m.cached, m.output)
		if m.reported < m.rounds {
			line += fmt.Sprintf(" (%d/%d rounds)", m.reported, m.rounds)
		}
	}
	return line
}
