package llm

import (
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/core/placement"
)

// GoDexGatewayEndpoint validates the endpoint and model credential shared by
// model calls and provider diagnostics.
func GoDexGatewayEndpoint(baseURL, key string) (string, error) {
	endpoint, err := placement.SecureBaseURL(baseURL)
	if err != nil {
		return "", fmt.Errorf("GoDex Provider gateway %w", err)
	}
	if key = strings.TrimSpace(key); !strings.HasPrefix(key, "gdx_") || len(key) <= len("gdx_") {
		return "", fmt.Errorf("GoDex Provider gateway requires a gdx_ model key")
	}
	return endpoint, nil
}

// GoDexProviderRelay reports whether the configured endpoint is the center's
// dedicated Provider route and returns the center base it belongs to.
func GoDexProviderRelay(endpoint string) (string, bool) {
	base, route, found := strings.Cut(endpoint, "/api/control/nodes/")
	node, foundNode := strings.CutSuffix(route, "/provider")
	if !found || !foundNode || node == "" || node == "." || node == ".." || strings.ContainsAny(node, "/%\\") {
		return "", false
	}
	return base, true
}
