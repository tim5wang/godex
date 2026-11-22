package llm

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// GoDexGatewayEndpoint validates the endpoint and model credential shared by
// model calls and provider diagnostics.
func GoDexGatewayEndpoint(baseURL, key string) (string, error) {
	endpoint, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.ForceQuery || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return "", fmt.Errorf("GoDex Provider gateway requires a base URL without credentials, query, or fragment")
	}
	if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && net.ParseIP(endpoint.Hostname()).IsLoopback()) {
		return "", fmt.Errorf("GoDex Provider gateway requires HTTPS or HTTP on a loopback IP")
	}
	if key = strings.TrimSpace(key); !strings.HasPrefix(key, "gdx_") || len(key) <= len("gdx_") {
		return "", fmt.Errorf("GoDex Provider gateway requires a gdx_ model key")
	}
	return strings.TrimRight(endpoint.String(), "/"), nil
}
