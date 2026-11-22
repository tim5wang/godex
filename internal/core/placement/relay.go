package placement

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
)

type relayAuthKey struct{}

type relayAuth struct {
	center, token string
	lifetime      context.Context
}

// WithRelayAuth attaches the bearer verified by the live turn adapter.
func WithRelayAuth(ctx context.Context, center, token string) context.Context {
	return context.WithValue(ctx, relayAuthKey{}, relayAuth{center: CenterBase(center), token: token})
}

// CarryRelayAuth moves only the in-memory grant into an admitted turn.
func CarryRelayAuth(ctx, turn context.Context) context.Context {
	if auth, ok := ctx.Value(relayAuthKey{}).(relayAuth); ok {
		return context.WithValue(turn, relayAuthKey{}, auth)
	}
	return turn
}

// BindRelayAuth lets a turn close its grant even for detached descendants.
func BindRelayAuth(turn context.Context) (context.Context, context.CancelFunc) {
	auth, ok := turn.Value(relayAuthKey{}).(relayAuth)
	if !ok {
		return turn, nil
	}
	lifetime, closeGrant := context.WithCancel(turn)
	auth.lifetime = lifetime
	return context.WithValue(turn, relayAuthKey{}, auth), closeGrant
}

// AuthorizeRelay binds one outgoing resource call to the verified center and
// to the lifetime of the grant. The returned cleanup must be called.
func AuthorizeRelay(ctx context.Context, center string) (context.Context, string, func(), error) {
	auth, _ := ctx.Value(relayAuthKey{}).(relayAuth)
	if center == "" || auth.center != center || auth.token == "" {
		return nil, "", nil, fmt.Errorf("resource relay requires a live authenticated turn from the configured center")
	}
	if auth.lifetime == nil {
		return ctx, auth.token, func() {}, nil
	}
	if err := auth.lifetime.Err(); err != nil {
		return nil, "", nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(auth.lifetime, cancel)
	return ctx, auth.token, func() { stop(); cancel() }, nil
}

func CenterBase(center string) string {
	return strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(center), "/"), "/api")
}

// SecureBaseURL is shared by resource callers and their connection probes.
func SecureBaseURL(raw string) (string, error) {
	endpoint, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.ForceQuery || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return "", fmt.Errorf("requires a base URL without credentials, query, or fragment")
	}
	if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && net.ParseIP(endpoint.Hostname()).IsLoopback()) {
		return "", fmt.Errorf("requires HTTPS or HTTP on a loopback IP")
	}
	return strings.TrimRight(endpoint.String(), "/"), nil
}
