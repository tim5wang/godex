package conversation

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/llm"
	"github.com/tim5wang/godex/internal/platform/logger"
)

type gatewayRelayAuthKey struct{}

type gatewayRelayAuth struct {
	center   string
	token    string
	lifetime context.Context
}

// WithGatewayRelayAuth attaches credentials from a trusted HTTP turn adapter.
// The caller uses them only for its configured center's Provider route.
func WithGatewayRelayAuth(ctx context.Context, center, token string) context.Context {
	return context.WithValue(ctx, gatewayRelayAuthKey{}, gatewayRelayAuth{
		center: strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(center), "/"), "/api"),
		token:  token,
	})
}

// CarryGatewayRelayAuth moves only the in-memory grant into an admitted turn.
func CarryGatewayRelayAuth(ctx, turn context.Context) context.Context {
	if auth, ok := ctx.Value(gatewayRelayAuthKey{}).(gatewayRelayAuth); ok {
		return context.WithValue(turn, gatewayRelayAuthKey{}, auth)
	}
	return turn
}

// BindGatewayRelayAuth lets the turn close the grant even if a descendant
// detaches from the turn's cancellation context.
func BindGatewayRelayAuth(turn context.Context) (context.Context, context.CancelFunc) {
	auth, ok := turn.Value(gatewayRelayAuthKey{}).(gatewayRelayAuth)
	if !ok {
		return turn, nil
	}
	lifetime, closeGrant := context.WithCancel(turn)
	auth.lifetime = lifetime
	return context.WithValue(turn, gatewayRelayAuthKey{}, auth), closeGrant
}

type gatewayCallError struct{ error }

func (e *gatewayCallError) Class() TurnErrorClass { return TurnErrorNonRetryable }
func (e *gatewayCallError) Unwrap() error         { return e.error }

// gatewayCaller places a model call on another GoDex instance using its
// existing model gateway. The request has no execution authority on that node.
type gatewayCaller struct {
	client    *Client
	model     string
	center    string
	configErr error
}

func newGatewayCaller(profile config.ModelProfileConfig, timeout time.Duration) *gatewayCaller {
	key := strings.TrimSpace(profile.APIKey)
	model := strings.TrimSpace(profile.Model)
	caller := &gatewayCaller{model: model}
	endpoint, err := llm.GoDexGatewayEndpoint(profile.BaseURL, key)
	if err != nil {
		caller.configErr = err
		return caller
	}
	if model == "" {
		caller.configErr = fmt.Errorf("GoDex Provider gateway requires a published model alias")
		return caller
	}
	caller.client = NewClient(endpoint, key, timeout)
	caller.center, _ = llm.GoDexProviderRelay(endpoint)
	caller.client.SetRequestGzip(profile.RequestGzip)
	// A redirect changes the placement and may send a scoped credential and
	// prompt to a different host.
	caller.client.httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return caller
}

func (c *gatewayCaller) Call(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
	return c.invoke(ctx, req, nil)
}

func (c *gatewayCaller) Stream(ctx context.Context, req protocol.Request, handler StreamHandler) (*protocol.Response, error) {
	return c.invoke(ctx, req, &handler)
}

func (c *gatewayCaller) invoke(ctx context.Context, req protocol.Request, handler *StreamHandler) (resp *protocol.Response, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.configErr != nil {
		return nil, NewNonRetryableTurnError(c.configErr.Error())
	}
	client := *c.client
	if c.center != "" {
		auth, _ := ctx.Value(gatewayRelayAuthKey{}).(gatewayRelayAuth)
		if auth.center != c.center || auth.token == "" {
			return nil, NewNonRetryableTurnError("GoDex Provider relay requires a live authenticated turn from the configured center")
		}
		if auth.lifetime != nil {
			if err := auth.lifetime.Err(); err != nil {
				return nil, err
			}
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			stop := context.AfterFunc(auth.lifetime, cancel)
			defer func() {
				stop()
				cancel()
			}()
		}
		client.providerRelayToken = auth.token
	}
	req.Model = c.model
	req.Stream = handler != nil
	// The Anthropic-compatible gateway does not negotiate cache pinning. Upstream
	// providers can still use their own caching and report the observed usage.
	req.AnthropicNative = false
	req.PromptCacheKey = ""
	req.PromptCacheRetention = ""
	body, err := marshalAnthropicBody(req)
	if err != nil {
		return nil, NewNonRetryableTurnError(fmt.Sprintf("encode GoDex Provider request: %v", err))
	}
	id := uuid.NewString()
	client.providerCallID = id
	start := time.Now()
	defer func() {
		usage, _ := UsageContextFromContext(ctx)
		logger.Infof("provider gateway result: call_id=%s attempt=1 session=%q turn=%q model=%q success=%t",
			id, usage.SessionID, usage.TurnID, req.Model, err == nil)
		notifyUsage(ctx, UsageEvent{Request: req, Response: resp, Error: err, Latency: time.Since(start), Stream: req.Stream})
	}()
	if handler == nil {
		resp, _, err = client.callOnce(ctx, body)
	} else {
		resp, _, _, err = client.streamOnce(ctx, body, *handler)
	}
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		// The Provider may already have received the request. Leave the attempt
		// terminal for automatic retry/fallback while preserving the error cause.
		return nil, &gatewayCallError{fmt.Errorf("GoDex Provider call %s: %w", id, err)}
	}
	return resp, nil
}
