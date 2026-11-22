package conversation

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
)

func TestGatewayCallerDoesNotRepeatOrMoveAnAttempt(t *testing.T) {
	var fallbackCalls atomic.Int32
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackCalls.Add(1)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))
	defer fallback.Close()
	var requests atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			http.Redirect(w, r, fallback.URL, http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"type":"message_start","message":{"role":"assistant","content":[]}}`+"\n\n")
	}))
	profile := config.ModelProfileConfig{
		ID: "remote.model", Provider: config.ProviderGoDexGateway, BaseURL: gateway.URL, APIKey: "gdx_fixture", Model: "model",
	}
	caller := NewFallbackCallerForProfiles([]config.ModelProfileConfig{profile, {
		ID: "local.model", BaseURL: fallback.URL, Model: "fallback",
	}}).(StreamCaller)
	req := protocol.Request{MaxTokens: 10}
	if resp, err := caller.Stream(t.Context(), req, StreamHandler{}); err == nil || resp != nil {
		t.Fatalf("redirect unexpectedly succeeded: response=%+v err=%v", resp, err)
	}
	if resp, err := caller.Stream(t.Context(), req, StreamHandler{}); !errors.Is(err, io.ErrUnexpectedEOF) || resp != nil {
		t.Fatalf("truncated response not rejected: response=%+v err=%v", resp, err)
	}
	gateway.Close()
	if resp, err := caller.Stream(t.Context(), req, StreamHandler{}); err == nil || resp != nil {
		t.Fatalf("offline gateway unexpectedly succeeded: response=%+v err=%v", resp, err)
	}
	if requests.Load() != 2 || fallbackCalls.Load() != 0 {
		t.Fatalf("unexpected placement: gateway calls=%d fallback calls=%d", requests.Load(), fallbackCalls.Load())
	}
}
