package turnloop

import (
	"context"

	"github.com/tim5wang/godex/internal/contracts/protocol"
)

// Caller sends protocol requests to the model provider.
type Caller interface {
	Call(ctx context.Context, req protocol.Request) (*protocol.Response, error)
}

// StreamCaller is implemented by providers that can stream assistant text
// deltas while still returning the final structured response for tool handling.
type StreamCaller interface {
	Stream(ctx context.Context, req protocol.Request, handler StreamHandler) (*protocol.Response, error)
}

// StreamHandler receives model-provider deltas during one streamed call.
type StreamHandler struct {
	OnStreamReset func()
	OnTextDelta   func(string)
	// OnStreamStarted is invoked once when the first stream event arrives. It
	// lets callers show a "thinking…" placeholder for providers (e.g. the
	// ChatGPT codex backend) that deliver reasoning only as encrypted content
	// with no plaintext reasoning deltas.
	OnStreamStarted func()
	// OnToolUse is invoked for every Anthropic tool_use block. It is
	// called three times per block:
	//   1. on content_block_start  (the block's id, name, type are set,
	//      partialJSON is empty),
	//   2. on each content_block_delta of type input_json_delta
	//      (partialJSON carries the accumulated fragment so far),
	//   3. on content_block_stop   (partialJSON carries the complete
	//      reassembled JSON arguments string).
	// The Anthropic-Messages usage gateway (routes_usage.go) translates
	// these callbacks back into the canonical
	// content_block_start / content_block_delta / content_block_stop
	// SSE events so that strict consumers (Pi's anthropic.ts:568-660
	// toolcall_* paths) can execute the requested tool.
	OnToolUse func(block protocol.Block, partialJSON string)
	// OnThinkingDelta is invoked for every Anthropic extended-
	// thinking content block delta. The parser calls it with
	// the chain-of-thought text fragment the upstream just
	// emitted (NOT the cumulative string — callers must
	// concatenate across deltas themselves, mirroring how
	// OnTextDelta is called per text chunk). The signature
	// argument is non-empty only on the trailing
	// signature_delta frame. Without this hook the gateway
	// can't tell a text_delta from a thinking_delta, and the
	// thinking chain-of-thought would be silently dropped.
	OnThinkingDelta func(thinking string, signature string)
	// OnMessageStart is invoked when parseMessageStream receives the
	// upstream's message_start SSE event. The usage parameter carries
	// the initial token counts (input_tokens, cache tokens) the upstream
	// provider reported. The Anthropic streaming gateway uses this to
	// emit a properly-initialised message_start event to the downstream
	// client (pi), without which the client sees input_tokens=0 and
	// displays 0% context usage indefinitely.
	OnMessageStart func(usage protocol.Usage)
}
