package agent

import (
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
)

// freeHandMeter belongs to one RunWithOptions call. It updates the volatile
// tail without writing status messages into the conversation.
//
// record is fed once per model round with the response usage. recordTool is fed
// once per completed tool call from OnToolFinished; the callback runs serially
// after parallel reads, so no mutex is needed.
type freeHandMeter struct {
	started                           time.Time
	rounds, reported                  int
	tools, errors, writes             int
	input, output, cached, cacheWrite int64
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
	m.cacheWrite += int64(u.CacheWriteTokens)
	m.output += int64(u.OutputTokens)
}

// recordTool counts one completed tool call. A call is an error when it
// carries an error string, timed out, or exited non-zero. Successful
// edit_file/write_file calls are counted as writes.
func (m *freeHandMeter) recordTool(tool conversation.ExecutedTool) {
	m.tools++
	if strings.TrimSpace(tool.Error) != "" || tool.TimedOut || (tool.ExitCode != nil && *tool.ExitCode != 0) {
		m.errors++
		return
	}
	switch strings.TrimSpace(tool.Name) {
	case "edit_file", "write_file":
		m.writes++
	}
}

func (m *freeHandMeter) status(estimate, window int) string {
	line := fmt.Sprintf("[run] round %d | context ~%d/%d tokens | elapsed %s", m.rounds+1, estimate, window, time.Since(m.started).Round(time.Second))
	if m.reported > 0 {
		line += fmt.Sprintf(" | reported input %d (cached %d) output %d", m.input, m.cached, m.output)
		if m.input > 0 {
			line += fmt.Sprintf(" | cache write %d | read %d%%", m.cacheWrite, m.cached*100/m.input)
		}
		if m.reported < m.rounds {
			line += fmt.Sprintf(" (%d/%d rounds)", m.reported, m.rounds)
		}
	}
	if m.tools > 0 {
		line += fmt.Sprintf(" | tools %d (errors %d, writes %d)", m.tools, m.errors, m.writes)
	}
	return line
}
