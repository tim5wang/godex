// Package ptc exposes the programmatic tool calling (PTC) engine as a
// production, opt-in tool.
//
// Activation model: the `ptc` tool lives in its own `ptc` bundle and is NOT
// default-active, so a session only sees it after an explicit tool_exchange
// call (or a template that pins the bundle). An inactive tool is invisible to
// the model — the tool runtime refuses the call before the tool body runs.
//
// Security model (none of it is optional):
//   - The script can only reach tools that are (a) in the engine's static
//     read-only allowlist, (b) declared ParallelReadOnly by the host, and
//     (c) declared program-eligible by the host. All three are host-side
//     declarations; nothing the model writes can widen them.
//   - No write tool is ever reachable. bash, write_file, edit_file,
//     background, node_exec and friends are not in the allowlist and are not
//     program-eligible.
//   - Every nested call goes through
//     toolruntime.ToolHandler.PrepareProgramReadOnlyResult, so the active-tool
//     check, input schema validation, permission interceptors and the real tool
//     body all still apply. The script cannot bypass them.
//   - The sandbox has no network, no filesystem, no subprocess, no package
//     installation and no host bindings beyond the exposed tool functions and
//     text(...).
package ptc

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/ptcpoc"
	"github.com/tim5wang/godex/internal/toolruntime"
)

// Bundle is the opt-in bundle name that carries the ptc tool. It is deliberately
// its own bundle (not core_code) so that enabling PTC is a separate, explicit
// decision rather than an accident of enabling file access.
const Bundle = "ptc"

// ToolName is the model-facing tool name.
const ToolName = "ptc"

// maxTimeoutSeconds caps a model-supplied run timeout so a script cannot occupy
// a turn indefinitely.
const maxTimeoutSeconds = 120

// Description is the model-facing contract. It states the isolation guarantees
// and the error semantics explicitly, because a model that assumes Node.js or
// persistent state writes a broken script on the first try.
const Description = "" +
	"Run one read-only exploration script (JavaScript) that calls tools directly, folding N tool round-trips into one call. " +
	"Isolation: every run gets a fresh, empty interpreter — no state, variables or module cache survives between calls, and you cannot resume a previous script. " +
	"Unavailable inside a script: network, filesystem, subprocesses, package installation, Node.js APIs, require/import, and top-level await (the sandbox is synchronous, so host calls block and `await` is unnecessary). " +
	"Available: the read-only tools listed below, `console.log` (debug log, not shown to you), and `text(...)` to emit output. " +
	"Only read-only tools are callable; write tools (write_file, edit_file, bash, background, node_exec, …) are refused and cannot be reached. " +
	"Tools callable from a script in this session: {TOOLS}. Each returns {ok, tool, output, bytes, truncated}; a truncated output ends with an explicit '…[truncated N bytes]' marker. " +
	"Error semantics: a tool error is a VALUE, not an exception — a missing file returns {ok:false, error:'...'} and the script keeps running, so branch on `r.ok` instead of relying on try/catch. " +
	"Only a budget violation (call or emit limit), a timeout, or a cancelled turn aborts the script, and then the whole run reports an error. " +
	"Output: call text(summary) to return only what matters (the joined text(...) becomes the result and the return value is ignored), or return a value directly. " +
	"Limits: 50 tool calls per run, 32 KiB per tool result, 128 KiB of tool output per run, 96 KiB returned to you, 30s per run. " +
	"Use this for predictable control flow over several read-only lookups (gather, filter, count, summarize). " +
	"Prefer a normal direct tool call when one call is enough, when you must inspect each result before deciding the next step, or when approval/artifact semantics matter."

// Args is the tool input.
type Args struct {
	Script         string `json:"script"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

// NewTool builds the ptc tool bound to the session's tool handler. The handler is
// the only execution path: nested calls reuse it instead of reimplementing
// anything.
func NewTool(handler *toolruntime.ToolHandler) toolruntime.Tool {
	surface := scriptToolSurface(handler)

	spec := toolruntime.NewToolSpec(ToolName, strings.Replace(Description, "{TOOLS}", surface, 1), map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"script": map[string]interface{}{
				"type":        "string",
				"description": "JavaScript body. Call tools.<name>({...}) for read-only tools; use text(...) to emit the summary the model will see, or `return` a value. The body runs synchronously inside a fresh interpreter.",
			},
			"timeout_seconds": map[string]interface{}{
				"type":        "integer",
				"minimum":     1,
				"maximum":     maxTimeoutSeconds,
				"description": fmt.Sprintf("Optional per-run timeout in seconds (max %d). Default: the engine's 30s budget.", maxTimeoutSeconds),
			},
		},
		"required": []string{"script"},
	}, nil)
	// The tool is called by the model directly, and must never be reachable from
	// inside another script (it is not in the engine allowlist, so that is
	// structurally true; the declaration makes it explicit).
	spec.CallEligibility = toolruntime.EligibilityDirect

	return toolruntime.NewTypedTool(spec, func(ctx context.Context, args Args) (toolruntime.ToolResult, error) {
		script := strings.TrimSpace(args.Script)
		if script == "" {
			return toolruntime.ToolResult{}, fmt.Errorf("ptc: script is required")
		}

		opts := ptcpoc.RunOptions{}
		if args.TimeoutSeconds > 0 {
			clamped := args.TimeoutSeconds
			if clamped > maxTimeoutSeconds {
				clamped = maxTimeoutSeconds
			}
			opts.Timeout = time.Duration(clamped) * time.Second
			// A single nested call must fit inside the run budget, otherwise a
			// slow tool could consume the whole run and report a timeout instead
			// of its own error.
			opts.CallTimeout = opts.Timeout
		}

		engine, err := ptcpoc.New(handler, opts)
		if err != nil {
			return toolruntime.ToolResult{}, err
		}
		result, err := engine.Run(ctx, script)
		if err != nil {
			return toolruntime.ToolResult{}, err
		}
		return renderResult(result)
	})
}

// renderResult turns the engine result into the model-visible tool result. The
// payload is the engine's own JSON: it already carries the truncation markers and
// the call log, so nothing here can hide a clamp or a failed call.
func renderResult(result ptcpoc.RunResult) (toolruntime.ToolResult, error) {
	data, err := json.Marshal(result)
	if err != nil {
		return toolruntime.ToolResult{}, fmt.Errorf("ptc: encode result: %w", err)
	}
	return toolruntime.ToolResult{Text: string(data)}, nil
}

// scriptToolSurface lists the tools this session actually exposes to scripts, for
// the description. An empty list is stated explicitly instead of leaving the
// model to guess why every call fails.
func scriptToolSurface(handler *toolruntime.ToolHandler) string {
	names := make([]string, 0, len(ptcpoc.ReadOnlyTools))
	for name := range ptcpoc.ReadOnlyTools {
		if handler.ProgramEligible(name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		// Deterministic and honest: the static allowlist exists but the host has
		// declared nothing program-eligible in this session.
		return "(none — no read-only tool is currently program-eligible)"
	}
	sortStrings(names)
	return strings.Join(names, ", ")
}

// sortStrings keeps the description stable across runs (and therefore cacheable).
func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}
