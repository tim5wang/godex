// Package ptcpoc is the programmatic tool calling (PTC) engine for GoDex: the
// model writes one short script, the script invokes existing tools N times
// inside a process-local sandbox, and the host returns one aggregated result
// instead of N model round-trips.
//
// The directory name is historical: it started as a measurement-only prototype
// (docs/plans/ptc-poc-2026-12-03.md, commit a4dce831) whose measured conclusion
// was that general PTC is not worth the cost — read-only chains are only 2.11%
// of all round-trips. That measurement is preserved unchanged. Production
// wiring now exists anyway, by explicit user decision, and the honest benefit
// boundary is documented in docs/ptc-programmatic-tool-calling.md. This package
// is the engine; internal/core/ptc holds the opt-in `ptc` tool that exposes it.
//
// Semantics follow OpenAI's programmatic tool calling guide:
//   - Every run gets a fresh, isolated interpreter. Nothing survives between
//     runs: no globals, no module cache, no host state.
//   - The script has no network, no filesystem, no subprocess, no package
//     installation, and no Node.js APIs. Its only channel to the outside world
//     is the tool functions the host exposes plus text(...) for output.
//   - Only host-declared read-only tools are callable, and only when the host
//     also declares them program-eligible. Both declarations are host-side, so
//     nothing the model writes can widen the surface.
//   - Tool errors are values, not exceptions: a missing file returns
//     {ok:false, error:...} and the script decides what to do. Only budget and
//     timeout violations abort the script, because those must be visible.
//   - All output is bounded: per call, per run, and for the final returned value.
//
// Design constraints carried over from the prototype:
//   - It reuses the production tool path verbatim: every script call goes
//     through toolruntime.ToolHandler, so schema validation, active-tool
//     gating, permission interceptors and the real tool body all apply. The
//     engine never re-implements a tool and never bypasses the interceptor
//     chain.
//   - The static allowlist is a second gate on top of the host declarations, so
//     a name mistake here cannot turn the sandbox into a write path.
//
// Difference from OpenAI that the model must know about: the sandbox is
// synchronous (no top-level await, no event loop). Host tool calls are blocking,
// so `await` buys nothing; use `return` or text(...) to produce output.
package ptcpoc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dop251/goja"
	"github.com/tim5wang/godex/internal/toolruntime"
)

// Invoker is the narrow slice of the production tool runtime this prototype
// needs. *toolruntime.ToolHandler satisfies it as-is.
type Invoker interface {
	Handle(ctx context.Context, name string, args map[string]interface{}) (string, error)
}

// readOnlyPreparer is implemented by *toolruntime.ToolHandler and is the only
// correct reuse point for the read-only gate: PrepareReadOnlyResult re-checks
// the host declaration (ToolSpec.ParallelReadOnly) under the lookup lock and
// rejects anything not declared safe for parallel reads. Using it means the
// engine does not duplicate, and cannot drift from, the production declaration.
type readOnlyPreparer interface {
	PrepareReadOnlyResult(ctx context.Context, name string, args map[string]interface{}) (func(context.Context) (toolruntime.ToolResult, error), error)
}

// programReadOnlyPreparer is the production path: it enforces the read-only
// declaration AND the per-tool program eligibility declaration in one place.
// A host that implements it always wins over the plain readOnlyPreparer.
type programReadOnlyPreparer interface {
	PrepareProgramReadOnlyResult(ctx context.Context, name string, args map[string]interface{}) (func(context.Context) (toolruntime.ToolResult, error), error)
}

// ReadOnlyTools is the engine allowlist. It is intentionally a static set: PTC's
// only measured upside lives in read-only exploration, and a static list cannot
// be widened by anything the model writes. Membership here is necessary but not
// sufficient — the host must also declare the tool ParallelReadOnly and
// program-eligible.
//
// No write tool may ever be added. A name present here but not declared by the
// host is exposed as a function that returns an {ok:false, error} value when
// called, never as an abort: that keeps the prototype's measured behavior
// (glob is the live example — allowlisted, but with no ParallelReadOnly
// declaration, so its 3 replayed calls returned refusal values rather than
// killing the script) and it keeps a mis-declaration visible to the script
// instead of turning it into an undefined-function TypeError.
var ReadOnlyTools = map[string]struct{}{
	"read_file": {},
	"grep":      {},
	"find":      {},
	"ls":        {},
	"glob":      {},
}

// Defaults bound a single script run.
const (
	DefaultMaxCalls       = 50
	DefaultMaxCallBytes   = 32 << 10  // 32 KiB per tool result
	DefaultMaxTotalBytes  = 128 << 10 // 128 KiB of tool output per run
	DefaultMaxResultBytes = 96 << 10  // 96 KiB for the value handed back to the model
	DefaultTimeout        = 30 * time.Second
	DefaultCallTimeout    = 15 * time.Second

	// maxEmits bounds how many times a script may call text(...). A summary
	// emitter is for conclusions, not for streaming partial state.
	maxEmits = 32
)

// RunOptions bounds one script execution. Zero values fall back to defaults.
type RunOptions struct {
	MaxCalls       int
	MaxCallBytes   int
	MaxTotalBytes  int
	MaxResultBytes int
	Timeout        time.Duration
	CallTimeout    time.Duration
}

func (o RunOptions) withDefaults() RunOptions {
	if o.MaxCalls <= 0 {
		o.MaxCalls = DefaultMaxCalls
	}
	if o.MaxCallBytes <= 0 {
		o.MaxCallBytes = DefaultMaxCallBytes
	}
	if o.MaxTotalBytes <= 0 {
		o.MaxTotalBytes = DefaultMaxTotalBytes
	}
	if o.MaxResultBytes <= 0 {
		o.MaxResultBytes = DefaultMaxResultBytes
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.CallTimeout <= 0 {
		o.CallTimeout = DefaultCallTimeout
	}
	return o
}

// CallLog is one tool invocation performed inside the script.
type CallLog struct {
	Index      int    `json:"i"`
	Tool       string `json:"tool"`
	OK         bool   `json:"ok"`
	Bytes      int    `json:"bytes"`
	Truncated  bool   `json:"truncated,omitempty"`
	DurationMS int64  `json:"ms"`
	Error      string `json:"error,omitempty"`
}

// RunResult is what the model receives for the whole script, in place of the N
// tool results it would otherwise receive across N round-trips.
type RunResult struct {
	OK bool `json:"ok"`
	// Result is the script's return value, or the joined text(...) output when
	// the script emitted text.
	Result          any       `json:"result,omitempty"`
	ResultBytes     int       `json:"result_bytes"`
	ResultTruncated bool      `json:"result_truncated,omitempty"`
	Calls           []CallLog `json:"calls,omitempty"`
	CallsTotal      int       `json:"calls_total"`
	CallsFailed     int       `json:"calls_failed"`
	// Emitted is the number of text(...) calls the script made. When it is
	// non-zero, Result is the emitted summary and the return value is ignored.
	Emitted     int      `json:"emitted,omitempty"`
	OutputBytes int      `json:"output_bytes"`
	Logs        []string `json:"logs,omitempty"`
	DurationMS  int64    `json:"duration_ms"`
	Error       string   `json:"error,omitempty"`
}

// Engine executes PTC scripts against a tool invoker.
type Engine struct {
	inv  Invoker
	opts RunOptions
}

// New builds an engine. It returns an error only for unusable wiring; script
// failures are reported inside RunResult so the model can read them.
func New(inv Invoker, opts RunOptions) (*Engine, error) {
	if inv == nil {
		return nil, errors.New("ptcpoc: tool invoker is required")
	}
	return &Engine{inv: inv, opts: opts.withDefaults()}, nil
}

// Run executes script as the body of a function and returns the aggregated
// result. The returned error is reserved for host wiring problems.
func (e *Engine) Run(ctx context.Context, script string) (RunResult, error) {
	started := time.Now()
	out := RunResult{OK: false}
	if strings.TrimSpace(script) == "" {
		return out, errors.New("ptcpoc: script is empty")
	}

	runCtx, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()

	var (
		callLog  []CallLog
		logs     []string
		emitted  []string
		totalOut int
		failures int
		abortErr error
	)

	vm := goja.New()
	_ = vm.Set("console", map[string]any{
		"log": func(call goja.FunctionCall) goja.Value {
			e.pushLog(&logs, joinArgs(call.Arguments))
			return goja.Undefined()
		},
		"error": func(call goja.FunctionCall) goja.Value {
			e.pushLog(&logs, "error: "+joinArgs(call.Arguments))
			return goja.Undefined()
		},
	})

	// abort terminates the script from inside a tool call. Budget and timeout
	// violations are not recoverable states the model can paper over.
	abort := func(msg string) goja.Value {
		abortErr = errors.New(msg)
		panic(vm.ToValue(msg))
	}

	// text is the PTC output emitter, matching OpenAI's text(...) emitter: the
	// program decides how much of its intermediate work the model ever sees.
	// Each call contributes one line; the joined output replaces the return
	// value, so a script can explore broadly and hand back only a summary.
	// Emitting more than maxEmits times is a script bug, not a data condition.
	_ = vm.Set("text", func(call goja.FunctionCall) goja.Value {
		if abortErr != nil {
			return goja.Undefined()
		}
		if len(emitted) >= maxEmits {
			return abort(fmt.Sprintf("emit budget exceeded (max %d text() calls)", maxEmits))
		}
		emitted = append(emitted, joinArgs(call.Arguments))
		return goja.Undefined()
	})

	invoke := func(tool string, call goja.FunctionCall) goja.Value {
		if abortErr != nil {
			return goja.Undefined()
		}
		if len(callLog) >= e.opts.MaxCalls {
			return abort(fmt.Sprintf("call budget exceeded (max %d calls)", e.opts.MaxCalls))
		}
		args, err := exportArgs(call.Argument(0))
		if err != nil {
			return abort(err.Error())
		}
		entry := CallLog{Index: len(callLog) + 1, Tool: tool}
		startedCall := time.Now()
		callCtx, cancelCall := context.WithTimeout(runCtx, e.opts.CallTimeout)
		output, callErr := e.callTool(callCtx, tool, args)
		cancelCall()
		entry.DurationMS = time.Since(startedCall).Milliseconds()

		if callErr != nil {
			entry.Error = callErr.Error()
			failures++
			callLog = append(callLog, entry)
			return vm.ToValue(map[string]any{"ok": false, "tool": tool, "error": entry.Error})
		}

		budget := e.opts.MaxTotalBytes - totalOut
		if budget <= 0 {
			entry.Error = "output budget exhausted"
			entry.OK = false
			failures++
			callLog = append(callLog, entry)
			return vm.ToValue(map[string]any{"ok": false, "tool": tool, "error": entry.Error})
		}
		limit := e.opts.MaxCallBytes
		if budget < limit {
			limit = budget
		}
		output, truncated := clampString(output, limit)
		entry.OK = true
		entry.Bytes = len(output)
		entry.Truncated = truncated
		totalOut += len(output)
		callLog = append(callLog, entry)
		return vm.ToValue(map[string]any{
			"ok":        true,
			"tool":      tool,
			"output":    output,
			"bytes":     entry.Bytes,
			"truncated": truncated,
		})
	}

	toolsObj := map[string]any{}
	for name := range ReadOnlyTools {
		name := name
		toolsObj[name] = func(call goja.FunctionCall) goja.Value {
			if err := e.checkAllowed(name); err != nil {
				return abort(err.Error())
			}
			return invoke(name, call)
		}
	}
	_ = vm.Set("tools", toolsObj)

	var (
		scriptVal goja.Value
		scriptErr error
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				if ae, ok := r.(error); ok && abortErr != nil && ae.Error() == abortErr.Error() {
					scriptErr = abortErr
					return
				}
				scriptErr = fmt.Errorf("%v", r)
			}
		}()
		scriptVal, scriptErr = vm.RunString("(function(){\n" + script + "\n})()")
	}()

	timer := time.NewTimer(e.opts.Timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		vm.Interrupt(errors.New("script timeout"))
		<-done
		scriptErr = fmt.Errorf("script exceeded %s", e.opts.Timeout)
	case <-ctx.Done():
		vm.Interrupt(ctx.Err())
		<-done
		scriptErr = ctx.Err()
	}

	out.DurationMS = time.Since(started).Milliseconds()
	out.Calls = callLog
	out.CallsTotal = len(callLog)
	out.CallsFailed = failures
	out.Emitted = len(emitted)
	out.OutputBytes = totalOut
	out.Logs = logs

	if scriptErr != nil {
		out.Error = scriptErr.Error()
		return out, nil
	}

	// An emitted summary wins over the return value: a script that called
	// text(...) deliberately chose what the model should see. A script that
	// only returned a value keeps the return-value behavior.
	var value any
	if len(emitted) > 0 {
		value = strings.Join(emitted, "\n")
	} else if scriptVal != nil && !goja.IsUndefined(scriptVal) && !goja.IsNull(scriptVal) {
		value = scriptVal.Export()
	}
	if value != nil {
		clamped, size, truncated := clampResult(value, e.opts.MaxResultBytes)
		out.Result = clamped
		out.ResultBytes = size
		out.ResultTruncated = truncated
	}
	out.OK = true
	return out, nil
}

// checkAllowed enforces the static allowlist. The host declarations (read-only
// and program eligibility) are enforced separately, by callTool going through
// PrepareProgramReadOnlyResult whenever the invoker supports it.
func (e *Engine) checkAllowed(name string) error {
	if _, ok := ReadOnlyTools[name]; !ok {
		return fmt.Errorf("tool %q is not allowed in this sandbox (read-only: %s)", name, strings.Join(allowlistNames(), ", "))
	}
	return nil
}

// callTool executes one script call through the production runtime.
//
// With a *toolruntime.ToolHandler this runs the full production chain: active
// registration check, input schema validation, permission interceptors, the real
// tool body, plus the host read-only and program-eligibility declaration checks.
// The Invoker fallback exists only so tests and future hosts can supply a
// narrower double.
func (e *Engine) callTool(ctx context.Context, name string, args map[string]interface{}) (string, error) {
	if p, ok := e.inv.(programReadOnlyPreparer); ok {
		body, err := p.PrepareProgramReadOnlyResult(ctx, name, args)
		if err != nil {
			return "", err
		}
		if body == nil {
			return "", fmt.Errorf("tool %q produced no execution body", name)
		}
		res, err := body(ctx)
		if err != nil {
			return "", err
		}
		return res.OutputString()
	}
	if p, ok := e.inv.(readOnlyPreparer); ok {
		body, err := p.PrepareReadOnlyResult(ctx, name, args)
		if err != nil {
			return "", err
		}
		if body == nil {
			return "", fmt.Errorf("tool %q produced no execution body", name)
		}
		res, err := body(ctx)
		if err != nil {
			return "", err
		}
		return res.OutputString()
	}
	return e.inv.Handle(ctx, name, args)
}

func (e *Engine) pushLog(logs *[]string, msg string) {
	if len(*logs) >= 50 {
		return
	}
	*logs = append(*logs, msg)
}

func allowlistNames() []string {
	names := make([]string, 0, len(ReadOnlyTools))
	for name := range ReadOnlyTools {
		names = append(names, name)
	}
	// Stable order keeps the error text (and tests) deterministic.
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
	return names
}

// exportArgs converts the script argument into the map the tool runtime expects.
// goja exports JS objects as map[string]any, which json-based schema coercion
// already accepts.
func exportArgs(v goja.Value) (map[string]interface{}, error) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return map[string]interface{}{}, nil
	}
	exported := v.Export()
	switch typed := exported.(type) {
	case map[string]interface{}:
		return typed, nil
	default:
		return nil, fmt.Errorf("tool arguments must be an object, got %T", exported)
	}
}

func joinArgs(args []goja.Value) string {
	parts := make([]string, 0, len(args))
	for _, a := range args {
		if a == nil || goja.IsUndefined(a) || goja.IsNull(a) {
			continue
		}
		parts = append(parts, a.String())
	}
	return strings.Join(parts, " ")
}

// clampString truncates text to at most limit bytes on a rune boundary and
// appends an explicit marker, so a clamped result can never be mistaken for a
// complete one.
func clampString(text string, limit int) (string, bool) {
	if limit < 0 {
		limit = 0
	}
	if len(text) <= limit {
		return text, false
	}
	head := text[:limit]
	for len(head) > 0 && !utf8.ValidString(head) {
		head = head[:len(head)-1]
	}
	marker := fmt.Sprintf("\n…[truncated %d bytes]", len(text)-len(head))
	return head + marker, true
}

// clampResult bounds the value handed back to the model. Structured values keep
// their type until they exceed the budget; past that they degrade to a truncated
// JSON string with a marker, because a partially valid object would be worse
// than an obviously cut one.
func clampResult(v any, limit int) (any, int, bool) {
	if v == nil {
		return nil, 0, false
	}
	if s, ok := v.(string); ok {
		clamped, truncated := clampString(s, limit)
		return clamped, len(clamped), truncated
	}
	data, err := json.Marshal(v)
	if err != nil {
		s := fmt.Sprintf("%v", v)
		return s, len(s), false
	}
	if len(data) <= limit {
		return v, len(data), false
	}
	clamped, _ := clampString(string(data), limit)
	return clamped, len(clamped), true
}
