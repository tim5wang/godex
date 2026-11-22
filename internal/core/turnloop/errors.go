package turnloop

import (
	"context"
	"errors"
	"io"
	"net"
)

// TurnErrorClass classifies a turn-level failure by retryability.
//
// It mirrors the QM reference (`temp/qm/src/core/turn-error.ts`), which
// distinguishes errors that must not be retried from everything else, and
// extends it with the roadmap's Retryable / Transient split so the runner can
// route each failure appropriately.
type TurnErrorClass int

const (
	// TurnErrorUnknown is the default for errors without a classification.
	TurnErrorUnknown TurnErrorClass = iota
	// TurnErrorRetryable means the request itself is safe to re-send (e.g. a
	// 5xx provider error or a dropped connection).
	TurnErrorRetryable
	// TurnErrorTransient means the failure is momentary and likely resolves
	// with a short backoff (429 rate limit, gateway timeout, deadline).
	TurnErrorTransient
	// TurnErrorNonRetryable means retrying the same request cannot succeed
	// (e.g. a 4xx client error, an invalid request shape, or user cancel).
	TurnErrorNonRetryable
)

func (c TurnErrorClass) String() string {
	switch c {
	case TurnErrorRetryable:
		return "retryable"
	case TurnErrorTransient:
		return "transient"
	case TurnErrorNonRetryable:
		return "non_retryable"
	default:
		return "unknown"
	}
}

// ClassifyTurnError handles provider-neutral errors before consulting a host adapter.
func ClassifyTurnError(err error, fallback func(error) TurnErrorClass) TurnErrorClass {
	if err == nil {
		return TurnErrorUnknown
	}
	var classified interface{ Class() TurnErrorClass }
	if errors.As(err, &classified) {
		return classified.Class()
	}
	if errors.Is(err, context.Canceled) {
		return TurnErrorNonRetryable
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return TurnErrorTransient
	}
	var netErr net.Error
	if errors.As(err, &netErr) && (netErr.Timeout() || netErr.Temporary()) {
		return TurnErrorTransient
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return TurnErrorRetryable
	}
	if fallback != nil {
		return fallback(err)
	}
	return TurnErrorUnknown
}
