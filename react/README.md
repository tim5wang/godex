# GoDex ReAct embedding

`github.com/tim5wang/godex/react` is the P01 embedding pilot for Go 1.26.4. Supply a `Caller` to translate requests to your model, register the exact tools your host has authorized, and connect an optional event sink. GoDex uses the same assistant/tool loop through its existing Provider and Harness adapters.

Run the [minimal calculator](../examples/react-minimal/main.go) from this checkout with `go run ./examples/react-minimal`. Its caller is a local fixture. `make react-check` copies the example into a fresh module, exercises it with network module resolution disabled, checks its dependency closure, and builds a stripped program.

`Run` returns a versioned JSON snapshot after a completed turn, a cancellation, or an execution error. Resume an interrupted snapshot by passing it with an empty `Turn.Input`. Pass a completed snapshot with the next user input to continue a conversation. Each tool batch in a snapshot includes its call IDs and results. Persist the snapshot and provide idempotency for external effects in the host. Model and tool callbacks receive the turn context and should respect its cancellation.

Snapshot version 1 is the prototype format. Its message and tool shapes are scoped to the embedding API. GoDex's persisted sessions and Harness checkpoints have their own compatibility contracts. Pin the GoDex revision when embedding during the pilot.

The external consumer dependency check covers the Go standard library and the GoDex packages used for the loop, message contracts, and bounded context. The Go runtime and standard library are distributed under the Go project license. [Go license](https://go.dev/LICENSE)
