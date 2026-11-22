package conversation

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/packages/ssestream"
	"github.com/tim5wang/godex/internal/core/turnloop"
)

type TurnErrorClass = turnloop.TurnErrorClass

const (
	TurnErrorUnknown      = turnloop.TurnErrorUnknown
	TurnErrorRetryable    = turnloop.TurnErrorRetryable
	TurnErrorTransient    = turnloop.TurnErrorTransient
	TurnErrorNonRetryable = turnloop.TurnErrorNonRetryable
)

// TurnError is an error that carries an explicit retryability classification.
type TurnError interface {
	error
	Class() TurnErrorClass
}

// RetryableTurnError marks a failure that is safe to retry as-is.
type RetryableTurnError struct {
	msg string
}

func (e *RetryableTurnError) Error() string { return e.msg }
func (e *RetryableTurnError) Class() TurnErrorClass {
	return TurnErrorRetryable
}

// TransientTurnError marks a momentary failure that likely clears on retry.
type TransientTurnError struct {
	msg string
}

func (e *TransientTurnError) Error() string { return e.msg }
func (e *TransientTurnError) Class() TurnErrorClass {
	return TurnErrorTransient
}

// NonRetryableTurnError marks a permanent failure; retrying cannot succeed.
type NonRetryableTurnError struct {
	msg string
}

func (e *NonRetryableTurnError) Error() string { return e.msg }
func (e *NonRetryableTurnError) Class() TurnErrorClass {
	return TurnErrorNonRetryable
}

// NewRetryableTurnError builds a RetryableTurnError.
func NewRetryableTurnError(msg string) *RetryableTurnError { return &RetryableTurnError{msg: msg} }

// NewTransientTurnError builds a TransientTurnError.
func NewTransientTurnError(msg string) *TransientTurnError { return &TransientTurnError{msg: msg} }

// NewNonRetryableTurnError builds a NonRetryableTurnError.
func NewNonRetryableTurnError(msg string) *NonRetryableTurnError {
	return &NonRetryableTurnError{msg: msg}
}

// ClassifyTurnError inspects an error and returns its retryability class.
//
// Explicit TurnError implementations win. Otherwise it infers from transport
// and HTTP status semantics, reusing the same signals as shouldRetryError so
// the runner-level routing agrees with the client-level retry budget.
func ClassifyTurnError(err error) TurnErrorClass {
	return turnloop.ClassifyTurnError(err, classifyProviderTurnError)
}

func classifyProviderTurnError(err error) TurnErrorClass {
	var streamErr *ssestream.StreamError
	if errors.As(err, &streamErr) {
		var event struct {
			Error struct {
				Code    string `json:"code"`
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(streamErr.Event.Data, &event) == nil {
			code := event.Error.Code
			if code == "" {
				code = event.Error.Type
			}
			return classifyProviderStreamError(code, event.Error.Message)
		}
	}
	var sdkErr *openai.Error
	if errors.As(err, &sdkErr) {
		return classifyHTTPStatus(sdkErr.StatusCode)
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return ClassifyTurnError(urlErr.Err)
	}
	var statusErr *apiStatusError
	if errors.As(err, &statusErr) {
		return classifyHTTPStatus(statusErr.StatusCode)
	}
	return TurnErrorUnknown
}

func classifyHTTPStatus(status int) TurnErrorClass {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return TurnErrorTransient
	}
	if status >= 500 {
		return TurnErrorRetryable
	}
	if status >= 400 {
		return TurnErrorNonRetryable
	}
	return TurnErrorUnknown
}

func classifyProviderStreamError(code, message string) TurnErrorClass {
	switch strings.ToLower(code) {
	case "rate_limit_error", "rate_limit_exceeded", "overloaded_error":
		return TurnErrorTransient
	case "server_error", "internal_error", "api_error":
		return TurnErrorRetryable
	case "stream_error":
		text := strings.ToLower(message)
		if strings.Contains(text, "eof") || strings.Contains(text, "connection reset") || strings.Contains(text, "connection closed") {
			return TurnErrorRetryable
		}
	case "invalid_request_error", "invalid_request", "authentication_error", "permission_error", "context_length_exceeded":
		return TurnErrorNonRetryable
	}
	return TurnErrorUnknown
}

func newProviderStreamError(code, message string) error {
	text := "provider stream error (" + code + "): " + message
	switch classifyProviderStreamError(code, message) {
	case TurnErrorRetryable:
		return NewRetryableTurnError(text)
	case TurnErrorTransient:
		return NewTransientTurnError(text)
	case TurnErrorNonRetryable:
		return NewNonRetryableTurnError(text)
	default:
		return errors.New(text)
	}
}

const genericTurnFailureMessage = "That turn failed and couldn't be completed. The details are in the operator error log."

// IsContextLengthError reports whether the provider rejected the request
// because the context is too long (HTTP 400/422 with a context-length marker).
// Such failures are recoverable by compacting the history and retrying the
// request (Phase 4.2 overflow recovery); the runner routes them to
// OnContextOverflow instead of treating them as terminal.
func IsContextLengthError(err error) bool {
	var gatewayErr *gatewayCallError
	if errors.As(err, &gatewayErr) {
		return false
	}
	var statusErr *apiStatusError
	if !errors.As(err, &statusErr) {
		return false
	}
	if statusErr.StatusCode != http.StatusBadRequest && statusErr.StatusCode != http.StatusUnprocessableEntity {
		return false
	}
	msg := strings.ToLower(statusErr.Message)
	for _, marker := range []string{
		"context_length_exceeded",
		"maximum context length",
		"context length exceeded",
		"context window",
		"too many tokens",
		"token limit",
		"prompt is too long",
		"input is too long",
		"reduce the length",
		"max context",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// TurnFailureMessage returns the user-facing message for a failed turn.
//
// Mirrors `turnFailureMessage` in the QM reference: a NonRetryableTurnError
// with a real message is surfaced verbatim; every other failure gets the
// generic line so provider internals never leak to the user.
func TurnFailureMessage(err error) string {
	var nonRetryable *NonRetryableTurnError
	if errors.As(err, &nonRetryable) && strings.TrimSpace(nonRetryable.msg) != "" {
		return nonRetryable.msg
	}
	return genericTurnFailureMessage
}
