package conversation

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/placement"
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

func TestGatewayCallerBindsRelayCredentialToCenter(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/api/control/nodes/model-node/provider/v1/messages" || r.Header.Get("Authorization") != "Bearer center-login" {
			t.Error("caller did not target its authenticated center")
		}
		if _, err := uuid.Parse(r.Header.Get(protocol.ProviderCallIDHeader)); err != nil {
			t.Error("caller did not send a valid call identifier")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	caller := NewCallerForProfile(config.ModelProfileConfig{
		Provider: config.ProviderGoDexGateway, Model: "fixture",
		BaseURL: server.URL + "/api/control/nodes/model-node/provider", APIKey: "gdx_fixture",
	})
	for _, ctx := range []context.Context{t.Context(), placement.WithRelayAuth(t.Context(), "https://different.example", "center-login")} {
		if _, err := caller.Call(ctx, protocol.Request{}); err == nil {
			t.Fatal("call succeeded without credential for the configured center")
		}
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("unauthorized attempts sent %d HTTP requests", got)
	}
	ctx := placement.WithRelayAuth(t.Context(), server.URL+"/api/", "center-login")
	ctx, closeGrant := placement.BindRelayAuth(ctx)
	defer closeGrant()
	if _, err := caller.Call(ctx, protocol.Request{}); err != nil {
		t.Fatal(err)
	}
	closeGrant()
	if _, err := caller.Call(context.WithoutCancel(ctx), protocol.Request{}); !errors.Is(err, context.Canceled) || calls.Load() != 1 {
		t.Fatalf("detached caller retained an expired grant: calls=%d err=%v", calls.Load(), err)
	}
}
