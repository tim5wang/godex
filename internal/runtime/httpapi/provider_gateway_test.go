package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/llm"
	coreproviders "github.com/tim5wang/godex/internal/core/providers"
	"github.com/tim5wang/godex/internal/services/usage"
)

func TestProviderGatewayPlacementStreamsAndEnforcesScope(t *testing.T) {
	var modelCalls atomic.Int32
	allowCompletion := make(chan struct{}, 1)
	upstreamCancelled := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var req protocol.Request
		if err := json.Unmarshal(body, &req); err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "sk-test" ||
			r.Header.Get(protocol.ProviderCallIDHeader) != "" || req.Model != "stub-model" || !req.Stream {
			t.Errorf("upstream request does not match the local profile and stream mode")
		}
		if strings.Contains(string(body), "cache_control") || strings.Contains(string(body), "prompt_cache_key") {
			t.Error("unsupported cache directives reached the upstream")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		providerSSE(w, `{"type":"message_start","message":{"role":"assistant","content":[],"usage":{"input_tokens":22,"cache_read_input_tokens":8}}}`)
		providerSSE(w, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		providerSSE(w, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"live reply"}}`)
		switch {
		case strings.Contains(string(body), "cancel-fixture"):
			<-r.Context().Done()
			upstreamCancelled <- struct{}{}
		case strings.Contains(string(body), "fail-fixture"):
			providerSSE(w, `{"type":"error","error":{"type":"api_error","message":"fixture upstream secret sk-test"}}`)
		default:
			select {
			case <-allowCompletion:
			case <-r.Context().Done():
				return
			}
			providerSSE(w, `{"type":"content_block_stop","index":0}`)
			providerSSE(w, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`)
			providerSSE(w, `{"type":"message_stop"}`)
		}
	}))
	t.Cleanup(upstream.Close)
	handler, ledger, gatewayKey := responsesStubSetup(t, upstream.URL)
	callIDs := make(chan string, 6)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			handler.ServeHTTP(w, r)
			return
		}
		if _, err := uuid.Parse(r.Header.Get(protocol.ProviderCallIDHeader)); err != nil {
			t.Error("missing valid remote call identifier")
		}
		select {
		case callIDs <- r.Header.Get(protocol.ProviderCallIDHeader):
		default:
			t.Error("more than six gateway attempts")
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(provider.Close)
	profile := config.ModelProfileConfig{Provider: config.ProviderGoDexGateway, Model: "M3", BaseURL: provider.URL, APIKey: gatewayKey}
	caller := conversation.NewCallerForProfile(profile).(conversation.StreamCaller)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	request := protocol.Request{
		Model: "the configured alias wins", MaxTokens: 32, System: "fixed prefix",
		Messages:       []protocol.APIMessage{{Role: "user", Content: []protocol.Block{protocol.TextBlock("success-fixture")}}},
		PromptCacheKey: "fixture-cache-key", PromptCacheRetention: protocol.CacheRetentionLong,
	}
	var delta string
	resp, err := caller.Stream(ctx, request, conversation.StreamHandler{OnTextDelta: func(fragment string) {
		delta += fragment
		allowCompletion <- struct{}{}
	}})
	if err != nil || resp == nil || resp.Usage == nil || delta != "live reply" || resp.StopReason != "end_turn" {
		t.Fatalf("stream result: delta=%q response=%+v err=%v", delta, resp, err)
	}
	if resp.Usage.InputTokens != 22 || resp.Usage.OutputTokens != 3 || resp.Usage.CacheReadTokens != 8 {
		t.Fatalf("unexpected provider usage: %+v", resp.Usage)
	}
	calls, err := ledger.GetCalls("", "")
	if err != nil || len(calls) != 1 || calls[0].CacheReadTokens != 8 || calls[0].Status != "success" {
		t.Fatalf("Provider usage ledger = %+v, err=%v", calls, err)
	}

	request.Messages[0].Content = []protocol.Block{protocol.TextBlock("fail-fixture")}
	resp, err = caller.Stream(ctx, request, conversation.StreamHandler{})
	if err == nil || resp != nil || strings.Contains(err.Error(), "sk-test") ||
		!strings.Contains(err.Error(), "Upstream Provider model call failed") || conversation.ClassifyTurnError(err) != conversation.TurnErrorNonRetryable {
		t.Fatalf("Provider stream error = %v, response=%+v", err, resp)
	}

	request.Messages[0].Content = []protocol.Block{protocol.TextBlock("cancel-fixture")}
	callCtx, cancelCall := context.WithCancel(ctx)
	defer cancelCall()
	_, err = caller.Stream(callCtx, request, conversation.StreamHandler{OnTextDelta: func(string) { cancelCall() }})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel error = %v", err)
	}
	select {
	case <-upstreamCancelled:
	case <-ctx.Done():
		t.Fatal("Provider cancellation did not reach its upstream")
	}

	unrestricted, err := ledger.CreateKey(usage.KeyCreateRequest{Name: "unrestricted fixture"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ key, model, want string }{
		{"gdx_revoked", "M3", "401"},
		{gatewayKey, "another-model", "403"},
		{unrestricted.Secret, "M3", "403"},
	} {
		denied := profile
		denied.APIKey, denied.Model = tt.key, tt.model
		resp, err := conversation.NewCallerForProfile(denied).Call(ctx, request)
		if err == nil || resp != nil || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("wanted denial %s for alias %q, response=%+v err=%v", tt.want, tt.model, resp, err)
		}
	}
	if got := modelCalls.Load(); got != 3 {
		t.Fatalf("upstream executed %d calls, want the three authorized attempts", got)
	}
	if len(callIDs) != 6 {
		t.Fatalf("observed %d Provider HTTP attempts, want six", len(callIDs))
	}
	seen := make(map[string]bool)
	for range 6 {
		id := <-callIDs
		if seen[id] {
			t.Fatalf("duplicate attempt %q", id)
		}
		seen[id] = true
	}
	if _, err := ledger.CreateModel(usage.ModelCreateRequest{
		PublicModel: "other-alias", TargetProfileID: "stub.stub-model", CreditWeight: 1,
	}); err != nil {
		t.Fatal(err)
	}
	remoteConfig := &config.Config{LLMProviders: map[string]llm.ProviderConfig{
		"remote":  {Type: config.ProviderGoDexGateway, BaseURL: provider.URL, APIKey: gatewayKey},
		"invalid": {Type: config.ProviderGoDexGateway, BaseURL: provider.URL, APIKey: "gdx_revoked"},
	}}
	models := coreproviders.DiscoverModels(ctx, remoteConfig, "remote")
	if !models.OK || len(models.Models) != 1 || models.Models[0].ID != "M3" {
		t.Fatalf("model discovery crossed the gateway allowlist: %+v", models)
	}
	if probe := coreproviders.Test(ctx, remoteConfig, "invalid"); probe.OK || !strings.Contains(probe.Error, "401") {
		t.Fatalf("invalid model gateway key passed the connectivity check: %+v", probe)
	}
}

func providerSSE(w http.ResponseWriter, data string) {
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
	w.(http.Flusher).Flush()
}
