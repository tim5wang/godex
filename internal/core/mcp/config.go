package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// ServerTypeFilesystem is a read-only local directory resource provider.
	ServerTypeFilesystem = "filesystem"
	// ServerTypeStdio is an external MCP server speaking JSON-RPC 2.0 over
	// stdio (the cross-runtime plugin bridge: any language can implement one).
	ServerTypeStdio = "stdio"
	// ServerTypeHTTP is a remote MCP server speaking JSON-RPC 2.0 over the
	// Streamable HTTP transport (a single POST endpoint). This is how business
	// systems register tools with the Agent Step Platform (Phase A).
	ServerTypeHTTP = "streamable-http"
)

// Config stores the MCP server registry for the local agent. Servers may be
// read-only filesystem resource providers, full stdio MCP servers (tools), or
// remote Streamable HTTP MCP servers (tools).
type Config struct {
	Servers []ServerConfig `json:"servers"`
}

// ServerConfig describes one configured MCP server.
type ServerConfig struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Root string `json:"root,omitempty"`
	// Command/Args/Env configure a stdio MCP server process. Command is
	// required for type "stdio"; Root is only used by filesystem servers.
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	// URL/Headers configure a remote Streamable HTTP server. URL is required
	// for type "streamable-http"; Headers are merged into every request (e.g.
	// Authorization).
	//
	// SessionRequired is advisory only: the client follows the server. When the
	// server returns an Mcp-Session-Id header it is echoed on every subsequent
	// request, and a server that omits the header is served session-free. The
	// field is kept so existing configs keep loading; it no longer gates
	// behaviour.
	URL             string            `json:"url,omitempty"`
	Headers         map[string]string `json:"headers,omitempty"`
	SessionRequired bool              `json:"session_required,omitempty"`
}

// ecosystemServerSpec is one entry under the ecosystem-standard "mcpServers"
// object (Claude Desktop / Cursor / most published MCP config snippets). It
// differs from ServerConfig: the name lives in the map key, and the transport
// type is usually inferred from which fields are present.
type ecosystemServerSpec struct {
	Type      string            `json:"type,omitempty"`
	Transport string            `json:"transport,omitempty"`
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Root      string            `json:"root,omitempty"`
}

// LoadConfig reads the MCP config file. Missing config is treated as empty.
//
// Two top-level shapes are accepted so a config snippet copied from a published
// MCP example works without editing:
//
//	{"servers":   [{"name":"x","type":"stdio","command":"npx"}, ...]}   // native
//	{"mcpServers": {"x": {"command":"npx","args":[...]}, ...}}          // ecosystem
//
// Unknown top-level keys are an error rather than being ignored: a config that
// silently parses to zero servers (a typo, or a shape this loader does not
// understand) looks exactly like "the agent decided not to use the tool", which
// is the hardest kind of setup failure to diagnose.
func LoadConfig(path string) (Config, error) {
	if path == "" {
		return Config{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Config{}, nil
		}
		return Config{}, err
	}
	return parseConfig(data, path)
}

// parseConfig decodes either accepted top-level shape. path is only used to
// make error messages point at the file the user edited.
func parseConfig(data []byte, path string) (Config, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "{}" || string(trimmed) == "null" {
		return Config{}, nil
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &top); err != nil {
		return Config{}, fmt.Errorf("mcp config %s: %w", path, err)
	}

	var (
		cfg     Config
		unknown []string
	)
	for key, raw := range top {
		switch key {
		case "servers":
			var servers []ServerConfig
			if err := json.Unmarshal(raw, &servers); err != nil {
				return Config{}, fmt.Errorf("mcp config %s: servers: %w", path, err)
			}
			cfg.Servers = append(cfg.Servers, servers...)
		case "mcpServers":
			servers, err := decodeEcosystemServers(raw)
			if err != nil {
				return Config{}, fmt.Errorf("mcp config %s: mcpServers: %w", path, err)
			}
			cfg.Servers = append(cfg.Servers, servers...)
		case "$schema", "description":
			// Editor hints, not server definitions.
		default:
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return Config{}, fmt.Errorf(
			"mcp config %s: unknown top-level key(s) %s; expected \"servers\" (godex) or \"mcpServers\" (ecosystem)",
			path, strings.Join(unknown, ", "),
		)
	}
	if err := ensureUniqueNames(cfg.Servers); err != nil {
		return Config{}, fmt.Errorf("mcp config %s: %w", path, err)
	}
	return cfg, nil
}

// decodeEcosystemServers converts the name-keyed "mcpServers" object into the
// internal list, inferring the transport from the fields that are present.
func decodeEcosystemServers(raw json.RawMessage) ([]ServerConfig, error) {
	var spec map[string]ecosystemServerSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(spec))
	for name := range spec {
		names = append(names, name)
	}
	// Stable order: map iteration is random and this list drives tool
	// registration, so a re-read must not reshuffle it.
	sort.Strings(names)

	out := make([]ServerConfig, 0, len(spec))
	for _, name := range names {
		item := spec[name]
		serverType, err := ecosystemServerType(name, item)
		if err != nil {
			return nil, err
		}
		out = append(out, ServerConfig{
			Name:    name,
			Type:    serverType,
			Root:    item.Root,
			Command: item.Command,
			Args:    item.Args,
			Env:     item.Env,
			URL:     item.URL,
			Headers: item.Headers,
		})
	}
	return out, nil
}

// ecosystemServerType maps an ecosystem "type"/"transport" value (or infers it
// from the fields present) onto godex's transport names.
func ecosystemServerType(name string, item ecosystemServerSpec) (string, error) {
	declared := strings.ToLower(strings.TrimSpace(item.Type))
	if declared == "" {
		declared = strings.ToLower(strings.TrimSpace(item.Transport))
	}
	switch declared {
	case "":
		// Infer: the published snippets almost never declare a type.
		switch {
		case strings.TrimSpace(item.Command) != "":
			return ServerTypeStdio, nil
		case strings.TrimSpace(item.URL) != "":
			return ServerTypeHTTP, nil
		case strings.TrimSpace(item.Root) != "":
			return ServerTypeFilesystem, nil
		default:
			return "", fmt.Errorf("server %q declares neither command, url nor root", name)
		}
	case "stdio":
		return ServerTypeStdio, nil
	case "http", "streamable-http", "streamablehttp", "streamable_http":
		return ServerTypeHTTP, nil
	case "sse":
		// SSE is a distinct long-lived transport this client does not speak.
		// Say so instead of registering a server that can never connect.
		return "", fmt.Errorf("server %q uses the SSE transport, which godex does not support; use its streamable-http endpoint if it offers one", name)
	case "filesystem":
		return ServerTypeFilesystem, nil
	default:
		return "", fmt.Errorf("server %q has unsupported type %q", name, declared)
	}
}

func ensureUniqueNames(servers []ServerConfig) error {
	seen := make(map[string]struct{}, len(servers))
	for _, server := range servers {
		name := strings.TrimSpace(server.Name)
		if name == "" {
			return fmt.Errorf("server entry with empty name")
		}
		if _, exists := seen[name]; exists {
			return fmt.Errorf("duplicate server name %q", name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

// SaveConfig atomically writes the MCP config file, creating its directory if
// needed. It is the write path used by the lifecycle-management manager so a
// newly registered server survives a process restart.
//
// The file is always written in the native {"servers": [...]} shape. A config
// originally authored in the ecosystem shape is therefore normalised the first
// time godex writes it (e.g. after adding a server through the manager).
func SaveConfig(path string, cfg Config) error {
	if path == "" {
		return fmt.Errorf("mcp config path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
