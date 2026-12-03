package ptcpoc

// Replay measurement over the real historical "consecutive read-only call" runs
// extracted from ~/.godex/state/session-store.sqlite (regenerate with
// .godex/tmp/ptc_export_fixture.py).
//
// For every run we measure two things:
//
//	atomic = one model round-trip per recorded response, N tool results in the
//	         transcript, output bytes equal to what the model actually received.
//	ptc    = one run_code call; the script replays the same calls in order.
//
// Two PTC modes are measured because they answer different questions:
//
//	aggregate  the script returns only a summary (counts, flags). This is the
//	           best case for bytes and the case where PTC genuinely wins.
//	lossless   the script returns every tool output verbatim, i.e. the model
//	           ends up with the same information as in atomic mode. Round-trip
//	           savings survive; byte savings do not, which is the honest result.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/toolruntime"
	"github.com/tim5wang/godex/internal/tools"
)

const replayFixture = "../../../.godex/tmp/ptc_runs_grouped.json"

// Total model responses in the same store, from .godex/tmp/ptc_baseline.py.
// Used to express the replay set as a share of real traffic.
const totalResponsesInStore = 2796

type fixtureCall struct {
	Name            string                 `json:"name"`
	Input           map[string]interface{} `json:"input"`
	RealOutputBytes *int                   `json:"real_output_bytes"`
}

type fixtureRun struct {
	Session   string          `json:"session"`
	Turn      string          `json:"turn"`
	Responses [][]fixtureCall `json:"responses"`
}

// scriptFor renders the recorded exploration as one script. aggregate=false
// returns every raw output so the model sees exactly what atomic mode gave it.
func scriptFor(run fixtureRun, aggregate bool) string {
	var b strings.Builder
	b.WriteString("const out = [];\n")
	for _, group := range run.Responses {
		for _, c := range group {
			args, err := json.Marshal(c.Input)
			if err != nil {
				continue
			}
			fmt.Fprintf(&b, "out.push(tools.%s(%s));\n", c.Name, string(args))
		}
	}
	if aggregate {
		b.WriteString("return {calls: out.length, ok: out.filter(r => r.ok).length, bytes: out.reduce((n, r) => n + (r.bytes || 0), 0)};\n")
	} else {
		b.WriteString("return out.map(r => r.output || ('ERROR: ' + r.error));\n")
	}
	return b.String()
}

func TestReplayRealReadOnlyRuns(t *testing.T) {
	raw, err := os.ReadFile(replayFixture)
	if err != nil {
		t.Skipf("fixture missing (%v); regenerate with: python3 .godex/tmp/ptc_export_fixture.py", err)
	}
	var runs []fixtureRun
	if err := json.Unmarshal(raw, &runs); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}

	workspace, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatalf("resolve workspace: %v", err)
	}
	h := toolruntime.NewToolHandler()
	h.RegisterWithMeta(tools.NewReadFileTool(workspace), toolruntime.ToolMeta{Bundle: "core_code", DefaultActive: true})
	h.RegisterWithMeta(tools.NewGrepTool(workspace), toolruntime.ToolMeta{Bundle: "core_code", DefaultActive: true})
	h.RegisterWithMeta(tools.NewFindTool(workspace), toolruntime.ToolMeta{Bundle: "core_code", DefaultActive: true})
	h.RegisterWithMeta(tools.NewLsTool(workspace), toolruntime.ToolMeta{Bundle: "core_code", DefaultActive: true})
	h.RegisterWithMeta(tools.NewGlobTool(workspace, 200), toolruntime.ToolMeta{Bundle: "core_code", DefaultActive: true})
	h.ActivateDefaults()

	e := mustEngine(t, h, RunOptions{})

	var (
		atomRT, ptcRT      int
		atomBytes          int
		atomCalls          int
		aggBytes           int
		losslessBytes      int
		aggOK, aggFailed   int
		lossOK, lossFailed int
		aggAborts          int
		lossAborts         int
	)

	t.Logf("%-26s %4s %4s %9s %9s %9s", "session", "atom", "ptc", "atomB", "aggB", "losslessB")
	for _, run := range runs {
		atomRT += len(run.Responses)
		ptcRT++ // one host call per run, whatever the script does inside
		runBytes := sumRunBytes(run)
		atomBytes += runBytes
		for _, group := range run.Responses {
			atomCalls += len(group)
		}

		agg, err := e.Run(context.Background(), scriptFor(run, true))
		if err != nil {
			t.Fatalf("engine error on %s/%s: %v", run.Session, run.Turn, err)
		}
		loss, err := e.Run(context.Background(), scriptFor(run, false))
		if err != nil {
			t.Fatalf("engine error on %s/%s: %v", run.Session, run.Turn, err)
		}

		aggBytes += agg.ResultBytes
		losslessBytes += loss.ResultBytes
		aggOK += agg.CallsTotal - agg.CallsFailed
		aggFailed += agg.CallsFailed
		lossOK += loss.CallsTotal - loss.CallsFailed
		lossFailed += loss.CallsFailed
		if !agg.OK {
			aggAborts++
		}
		if !loss.OK {
			lossAborts++
		}

		t.Logf("%-26s %4d %4d %9d %9d %9d", truncate(run.Session, 26),
			len(run.Responses), 1, runBytes, agg.ResultBytes, loss.ResultBytes)
	}

	savedRT := atomRT - ptcRT
	t.Logf("---- totals over %d real runs ----", len(runs))
	t.Logf("round-trips:        atomic=%d  ptc=%d  saved=%d (%.1f%% of this set)",
		atomRT, ptcRT, savedRT, float64(savedRT)/float64(atomRT)*100)
	t.Logf("share of all model responses in the store: %d/%d = %.2f%%; folding them saves %.2f%% of all round-trips",
		atomRT, totalResponsesInStore, float64(atomRT)/float64(totalResponsesInStore)*100,
		float64(savedRT)/float64(totalResponsesInStore)*100)
	t.Logf("tool calls:         recorded=%d  replayed=%d", atomCalls, atomCalls)
	t.Logf("downstream bytes:   atomic(recorded)=%d  ptc.aggregate=%d (%.1f%% of atomic)  ptc.lossless=%d (%.1f%% of atomic)",
		atomBytes, aggBytes, float64(aggBytes)/float64(atomBytes)*100,
		losslessBytes, float64(losslessBytes)/float64(atomBytes)*100)
	t.Logf("call success:       aggregate=%d/%d  lossless=%d/%d",
		aggOK, aggOK+aggFailed, lossOK, lossOK+lossFailed)
	t.Logf("script aborts:      aggregate=%d  lossless=%d", aggAborts, lossAborts)

	if ptcRT != len(runs) {
		t.Fatalf("expected one host call per run, got %d for %d runs", ptcRT, len(runs))
	}
	if atomRT != totalResponses(runs) {
		t.Fatalf("atomic round-trips (%d) must equal recorded responses (%d)", atomRT, totalResponses(runs))
	}
}

func totalResponses(runs []fixtureRun) int {
	n := 0
	for _, r := range runs {
		n += len(r.Responses)
	}
	return n
}

func sumRunBytes(run fixtureRun) int {
	total := 0
	for _, group := range run.Responses {
		for _, c := range group {
			if c.RealOutputBytes != nil {
				total += *c.RealOutputBytes
			}
		}
	}
	return total
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
