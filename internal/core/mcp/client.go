package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Resource describes one discoverable MCP resource or resource template.
type Resource struct {
	Server      string `json:"server"`
	URI         string `json:"uri"`
	Name        string `json:"name"`
	MIMEType    string `json:"mime_type,omitempty"`
	Description string `json:"description,omitempty"`
	Size        int64  `json:"size,omitempty"`
	Binary      bool   `json:"binary,omitempty"`
	// Template marks a resource template (a parameterized URI pattern) rather
	// than a concrete resource. Callers can read one by filling in the URI.
	Template bool `json:"template,omitempty"`
}

// ReadResult is the outcome of reading one resource.
type ReadResult struct {
	Server   string `json:"server"`
	URI      string `json:"uri"`
	MIMEType string `json:"mime_type,omitempty"`
	Binary   bool   `json:"binary,omitempty"`
	Text     string `json:"text,omitempty"`
	// Blob is the base64 payload of a binary resource. Path is set when the
	// payload was also materialized to a file the caller can open.
	Blob     string `json:"blob,omitempty"`
	BlobMIME string `json:"blob_mime,omitempty"`
	Path     string `json:"path,omitempty"`
	Summary  string `json:"summary,omitempty"`
}

// Tool is one tool exposed by an MCP server.
//
// Title and the annotation flags come straight from the server's declaration so
// a host can decide whether a call needs confirmation instead of treating every
// remote tool as equally safe.
type Tool struct {
	Server      string          `json:"server"`
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	// OutputSchema is the JSON Schema of the tool's structured result, when the
	// server declares one.
	OutputSchema json.RawMessage `json:"output_schema,omitempty"`
	// ReadOnly reports that the tool only reads state. Idempotent reports that a
	// repeat call with the same arguments has no additional effect.
	ReadOnly   bool `json:"read_only,omitempty"`
	Idempotent bool `json:"idempotent,omitempty"`
	// Destructive reports that the tool may perform destructive updates, and
	// OpenWorld that it interacts with an external system. Both are pointers so
	// an unset hint stays distinguishable from an explicit false.
	Destructive *bool `json:"destructive,omitempty"`
	OpenWorld   *bool `json:"open_world,omitempty"`
}

// CallResult is the outcome of calling one MCP tool.
type CallResult struct {
	Server  string `json:"server"`
	Tool    string `json:"tool"`
	Text    string `json:"text,omitempty"`
	IsError bool   `json:"is_error,omitempty"`
	Raw     string `json:"raw,omitempty"`
	// Structured is the JSON encoding of the server's structuredContent, when it
	// returned one. It is kept separate from Text so a model can be given the
	// machine-readable result without re-parsing prose.
	Structured string `json:"structured,omitempty"`
	// Images are the image content blocks returned by the tool. They are kept
	// separate from Text so callers can persist them as artifacts instead of
	// forcing base64 into the model-visible transcript.
	Images []ImageContent `json:"images,omitempty"`
}

// ImageContent is one image content block returned by an MCP tool.
type ImageContent struct {
	MimeType string `json:"mime_type,omitempty"`
	Data     string `json:"data"` // standard base64
}

// Prompt is one prompt template exposed by an MCP server.
type Prompt struct {
	Server      string          `json:"server"`
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	Arguments   json.RawMessage `json:"arguments,omitempty"`
}

// PromptMessage is one message in a rendered prompt.
type PromptMessage struct {
	Role    string `json:"role"`
	Content string `json:"content,omitempty"`
}

// GetPromptResult is the outcome of rendering one MCP prompt.
type GetPromptResult struct {
	Server   string          `json:"server"`
	Prompt   string          `json:"prompt"`
	Messages []PromptMessage `json:"messages"`
	Raw      string          `json:"raw,omitempty"`
}

// toolsListCacheTTL bounds how long a per-server tools/list result is reused
// without re-probing the server. Session open and tool registration call
// tools/list on every open; caching the (rarely changing) tool declarations
// avoids cold-starting a stdio daemon on every session.
const toolsListCacheTTL = 5 * time.Minute

// clientIdleTTL bounds how long a persistent MCP client is kept alive after
// its last use. stdio daemons (e.g. codebase-memory-mcp) exit when their last
// client disconnects, so godex closes idle clients to let them stop and free
// memory while keeping them warm across bursts of activity.
const clientIdleTTL = 90 * time.Second

// toolsCacheEntry is one cached tools/list result for a server.
type toolsCacheEntry struct {
	tools     []Tool
	fetchedAt time.Time
	// sig is the server config signature the tools were fetched under; a
	// config change makes the entry a cache miss automatically.
	sig string
}

// clientEntry is a persistent per-server rpcClient shared across calls. gate
// serializes operations on the underlying client so concurrent callers never
// interleave writes on the same stdio pipe.
type clientEntry struct {
	sig    string
	client rpcClient
	// lastUsed is the unix-nano timestamp of the last completed operation.
	lastUsed atomic.Int64
	gate     chan struct{}
}

// Manager is the read-only MCP resource entrypoint.
type Manager struct {
	configPath   string
	workspaceDir string
	tempDir      string

	mu sync.RWMutex
	// toolsCache caches the tools/list result per server (see
	// toolsListCacheTTL) so session open / tool registration do not spawn a
	// stdio daemon on every call.
	toolsCache      map[string]*toolsCacheEntry
	toolDiscoveries map[string]*toolDiscovery
	toolFailures    map[string]*toolDiscoveryFailure
	closed          bool
	// clients holds persistent per-server rpcClient instances (see
	// clientIdleTTL) so a stdio daemon stays warm across tool calls instead
	// of being spawned and torn down per request.
	clients map[string]*clientEntry
	// transientServers contains process-local server definitions supplied by
	// an integration such as ACP. They are deliberately never written to the
	// user's MCP config file.
	transientServers map[string]ServerConfig
	// elicitationHandler answers server-initiated user-input requests. A nil
	// handler still answers (with "decline") so a modern server never hangs.
	elicitationHandler ElicitationHandler
}

// UpsertTransientServer registers a process-local MCP server. The server is
// available to the normal discovery/call paths but is never persisted.
func (m *Manager) UpsertTransientServer(server ServerConfig) error {
	if err := validateServer(server); err != nil {
		return err
	}
	server.Name = strings.TrimSpace(server.Name)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.transientServers == nil {
		m.transientServers = map[string]ServerConfig{}
	}
	if prior, ok := m.transientServers[server.Name]; !ok || serverSignature(prior) != serverSignature(server) {
		m.invalidateServerLocked(server.Name)
	}
	m.transientServers[server.Name] = cloneServerConfig(server)
	return nil
}

// DeleteTransientServer removes a process-local MCP server and closes its
// cached client. Missing names are ignored.
func (m *Manager) DeleteTransientServer(name string) {
	name = strings.TrimSpace(name)
	m.mu.Lock()
	delete(m.transientServers, name)
	m.invalidateServerLocked(name)
	m.mu.Unlock()
}

// DeleteTransientServers removes every process-local server whose name has
// prefix and returns the removed names for owner cleanup.
func (m *Manager) DeleteTransientServers(prefix string) []string {
	m.mu.Lock()
	var removed []string
	for name := range m.transientServers {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		removed = append(removed, name)
		delete(m.transientServers, name)
		m.invalidateServerLocked(name)
	}
	m.mu.Unlock()
	sort.Strings(removed)
	return removed
}

func cloneServerConfig(server ServerConfig) ServerConfig {
	server.Args = append([]string(nil), server.Args...)
	server.Env = cloneStringMap(server.Env)
	server.Headers = cloneStringMap(server.Headers)
	return server
}

func cloneStringMap(input map[string]string) map[string]string {
	if len(input) == 0 {
		return nil
	}
	out := make(map[string]string, len(input))
	for key, value := range input {
		out[key] = value
	}
	return out
}

func (m *Manager) serverByName(name string) (ServerConfig, bool, error) {
	m.mu.RLock()
	server, ok := m.transientServers[name]
	m.mu.RUnlock()
	if ok {
		return cloneServerConfig(server), true, nil
	}
	cfg, err := LoadConfig(m.configPath)
	if err != nil {
		return ServerConfig{}, false, err
	}
	for _, server := range cfg.Servers {
		if server.Name == name {
			return server, true, nil
		}
	}
	return ServerConfig{}, false, nil
}

// NewManager creates a new read-only MCP manager.
func NewManager(configPath, workspaceDir, tempDir string) *Manager {
	return &Manager{
		configPath:   configPath,
		workspaceDir: workspaceDir,
		tempDir:      tempDir,
	}
}

// serverSignature returns a stable hash of the transport-relevant fields of a
// ServerConfig. It is used to invalidate the tools/list cache and the
// persistent client pool when a server's configuration changes.
func serverSignature(server ServerConfig) string {
	h := sha256.New()
	io.WriteString(h, server.Name)
	io.WriteString(h, "\x00"+server.Type)
	io.WriteString(h, "\x00"+server.Command)
	for _, arg := range server.Args {
		io.WriteString(h, "\x00arg:"+arg)
	}
	envKeys := make([]string, 0, len(server.Env))
	for k := range server.Env {
		envKeys = append(envKeys, k)
	}
	sort.Strings(envKeys)
	for _, k := range envKeys {
		io.WriteString(h, "\x00env:"+k+"="+server.Env[k])
	}
	io.WriteString(h, "\x00url:"+server.URL)
	hdrKeys := make([]string, 0, len(server.Headers))
	for k := range server.Headers {
		hdrKeys = append(hdrKeys, k)
	}
	sort.Strings(hdrKeys)
	for _, k := range hdrKeys {
		io.WriteString(h, "\x00hdr:"+k+"="+server.Headers[k])
	}
	io.WriteString(h, "\x00root:"+server.Root)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// acquireClient returns the persistent client for server, creating one when
// none exists (or the existing one is stale: config changed or idle past
// clientIdleTTL). The returned client is owned by the Manager until
// invalidateClient closes it; callers serialize operations via entry.mu.
func (m *Manager) acquireClient(ctx context.Context, server ServerConfig) (*clientEntry, error) {
	sig := serverSignature(server)
	now := time.Now()

	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return nil, fmt.Errorf("mcp manager closed")
	}
	e := m.clients[server.Name]
	m.mu.RUnlock()
	if e != nil && e.sig == sig && now.Sub(time.Unix(0, e.lastUsed.Load())) < clientIdleTTL {
		e.lastUsed.Store(now.UnixNano())
		return e, nil
	}

	// Slow path: create outside the manager lock (a cold stdio start can take
	// seconds and must not block other Manager operations).
	client, err := m.clientFor(ctx, server)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if m.closed || ctx.Err() != nil {
		m.mu.Unlock()
		_ = client.close()
		return nil, fmt.Errorf("mcp client initialization cancelled or manager closed")
	}
	// Another goroutine may have created a matching, non-idle entry meanwhile;
	// prefer it and discard ours.
	if existing, ok := m.clients[server.Name]; ok && existing.sig == sig && time.Since(time.Unix(0, existing.lastUsed.Load())) < clientIdleTTL {
		m.mu.Unlock()
		_ = client.close()
		existing.lastUsed.Store(time.Now().UnixNano())
		return existing, nil
	}
	if old, ok := m.clients[server.Name]; ok {
		delete(m.clients, server.Name)
		go old.client.close()
	}
	if m.clients == nil {
		m.clients = map[string]*clientEntry{}
	}
	e = &clientEntry{sig: sig, client: client, gate: make(chan struct{}, 1)}
	e.lastUsed.Store(now.UnixNano())
	m.clients[server.Name] = e
	m.mu.Unlock()
	return e, nil
}

// withClient runs fn against the persistent client for server, serialized per
// server. If fn fails because the underlying connection is dead
// (errConnClosed), the stale client is dropped so the next call recreates it;
// application-level JSON-RPC errors leave the connection intact.
func withClient[T any](m *Manager, ctx context.Context, server ServerConfig, fn func(rpcClient) (T, error)) (T, error) {
	var zero T
	e, err := m.acquireClient(ctx, server)
	if err != nil {
		return zero, err
	}
	select {
	case e.gate <- struct{}{}:
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	result, opErr := fn(e.client)
	if opErr == nil {
		e.lastUsed.Store(time.Now().UnixNano())
	}
	<-e.gate
	invalidated := false
	if opErr != nil && errors.Is(opErr, errConnClosed) {
		invalidated = m.invalidateClient(server.Name, e)
	}
	// If this entry was replaced while the operation ran (rare: a concurrent
	// caller created a fresh client after this one looked idle), close the
	// orphaned client so its daemon does not leak. When invalidateClient
	// already removed and closed this entry, there is nothing left to close.
	m.mu.RLock()
	current := m.clients[server.Name]
	m.mu.RUnlock()
	if !invalidated && current != e {
		go e.client.close()
	}
	return result, opErr
}

// invalidateClient closes and removes the persistent client for server, but
// only when the current entry is still e. This lets a caller drop a client
// that it knows is dead without racing a concurrent caller that may have
// replaced the entry with a fresh one. It reports whether the entry was
// actually removed (and thus closed). Callers may hold no manager lock.
func (m *Manager) invalidateClient(name string, e *clientEntry) bool {
	m.mu.Lock()
	current, ok := m.clients[name]
	if !ok || current != e {
		m.mu.Unlock()
		return false
	}
	delete(m.clients, name)
	delete(m.toolsCache, name)
	go e.client.close()
	m.mu.Unlock()
	return true
}

// invalidateServerLocked drops the tools cache and closes the persistent
// client for one server. The manager lock must be held.
func (m *Manager) invalidateServerLocked(name string) {
	delete(m.toolsCache, name)
	delete(m.toolFailures, name)
	if flight := m.toolDiscoveries[name]; flight != nil {
		flight.cancel()
		delete(m.toolDiscoveries, name)
	}
	if e, ok := m.clients[name]; ok {
		delete(m.clients, name)
		go e.client.close()
	}
}

// Close closes every persistent MCP client (stdio processes / http clients),
// letting daemons that stop on last-committed-client-disconnect exit. It is
// safe to call multiple times. Discovery is cancelled and child processes are
// reaped before returning, so a short-lived TUI cannot orphan a starting MCP.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	var flights []*toolDiscovery
	for _, flight := range m.toolDiscoveries {
		flight.cancel()
		flights = append(flights, flight)
	}
	var clients []rpcClient
	for name, e := range m.clients {
		delete(m.clients, name)
		clients = append(clients, e.client)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, client := range clients {
		wg.Add(1)
		go func(c rpcClient) { defer wg.Done(); _ = c.close() }(client)
	}
	for _, flight := range flights {
		<-flight.done
	}
	wg.Wait()
}

// HasConfiguredServers reports whether the local MCP config contains any servers.
func (m *Manager) HasConfiguredServers() bool {
	cfg, err := LoadConfig(m.configPath)
	return err == nil && len(cfg.Servers) > 0
}

// ListResources lists resources from every configured MCP server: local
// filesystem providers as well as remote servers that publish concrete
// resources or resource templates.
func (m *Manager) ListResources(ctx context.Context) ([]Resource, error) {
	cfg, err := LoadConfig(m.configPath)
	if err != nil {
		return nil, err
	}

	var resources []Resource
	var firstErr error
	for _, server := range cfg.Servers {
		items, err := withClient(m, ctx, server, func(c rpcClient) ([]Resource, error) {
			return c.listResources(ctx)
		})
		if err != nil {
			// One unreachable server must not hide the rest, mirroring how
			// Statuses reports offline servers individually.
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		resources = append(resources, items...)
	}
	if len(resources) == 0 && firstErr != nil {
		return nil, firstErr
	}

	sort.Slice(resources, func(i, j int) bool {
		if resources[i].Server == resources[j].Server {
			return resources[i].URI < resources[j].URI
		}
		return resources[i].Server < resources[j].Server
	})
	return resources, nil
}

// ReadResource reads one resource by server name and URI.
func (m *Manager) ReadResource(ctx context.Context, serverName, uri string) (*ReadResult, error) {
	server, ok, err := m.serverByName(serverName)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("mcp server not found: %s", serverName)
	}
	result, err := withClient(m, ctx, server, func(c rpcClient) (*ReadResult, error) {
		return c.readResource(ctx, uri)
	})
	if err != nil {
		return nil, err
	}
	return m.materializeBinary(server.Name, result)
}

// ListTools lists tools exposed by all configured MCP servers (stdio or
// streamable-http). Tools are discovered once per call via the MCP tools/list
// protocol.
func (m *Manager) ListTools(ctx context.Context) ([]Tool, error) {
	cfg, err := LoadConfig(m.configPath)
	if err != nil {
		return nil, err
	}
	var tools []Tool
	for _, server := range cfg.Servers {
		if server.Type != ServerTypeStdio && server.Type != ServerTypeHTTP {
			continue
		}
		items, err := m.listServerTools(ctx, server)
		if err != nil {
			return nil, err
		}
		tools = append(tools, items...)
	}
	sort.Slice(tools, func(i, j int) bool {
		if tools[i].Server == tools[j].Server {
			return tools[i].Name < tools[j].Name
		}
		return tools[i].Server < tools[j].Server
	})
	return tools, nil
}

// ListToolServers returns the configured MCP server names that expose tools
// (stdio or streamable-http), used for per-server dynamic tool registration.
func (m *Manager) ListToolServers() []string {
	cfg, err := LoadConfig(m.configPath)
	if err != nil {
		return nil
	}
	var names []string
	for _, server := range cfg.Servers {
		if server.Type != ServerTypeStdio && server.Type != ServerTypeHTTP {
			continue
		}
		names = append(names, server.Name)
	}
	sort.Strings(names)
	return names
}

// ListStdioServers returns the configured stdio MCP server names (used for
// per-server dynamic tool registration).
func (m *Manager) ListStdioServers() []string {
	cfg, err := LoadConfig(m.configPath)
	if err != nil {
		return nil
	}
	var names []string
	for _, server := range cfg.Servers {
		if server.Type != ServerTypeStdio {
			continue
		}
		names = append(names, server.Name)
	}
	sort.Strings(names)
	return names
}

// rpcClient is the per-server MCP session surface. The wire protocol lives in
// the official SDK (see sdk_client.go); this interface is the seam the manager
// pools, gates and invalidates, and it keeps the manager testable without a
// real server.
type rpcClient interface {
	initialize(ctx context.Context) (string, error)
	listTools(ctx context.Context) ([]Tool, error)
	callTool(ctx context.Context, name string, args map[string]any) (*CallResult, error)
	listPrompts(ctx context.Context) ([]Prompt, error)
	getPrompt(ctx context.Context, name string, arguments map[string]any) (*GetPromptResult, error)
	listResources(ctx context.Context) ([]Resource, error)
	readResource(ctx context.Context, uri string) (*ReadResult, error)
	close() error
}

// clientFor opens one MCP session for the given server config. Every transport —
// stdio, streamable-http and the local filesystem provider — is presented to the
// manager as an ordinary MCP session, so version negotiation, framing and
// pagination are never decided here.
func (m *Manager) clientFor(ctx context.Context, server ServerConfig) (rpcClient, error) {
	if server.Type == "" || server.Type == ServerTypeFilesystem {
		return startFilesystemClient(ctx, server, m.workspaceDir)
	}
	return startSDKClient(ctx, server, m.elicitation())
}

// elicitation returns the currently installed elicitation handler.
func (m *Manager) elicitation() ElicitationHandler {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.elicitationHandler
}

// ListServerTools lists the tools of one MCP server by name (stdio or
// streamable-http).
func (m *Manager) ListServerTools(ctx context.Context, serverName string) ([]Tool, error) {
	server, ok, err := m.serverByName(serverName)
	if err != nil {
		return nil, err
	}
	if ok {
		return m.listServerTools(ctx, server)
	}
	return nil, fmt.Errorf("mcp server not found: %s", serverName)
}

// CallTool calls one tool on an MCP server (stdio or streamable-http) via the
// MCP tools/call protocol. Text content is concatenated; structured content is
// preserved raw. The underlying client is reused across calls (see
// clientIdleTTL) so a stdio daemon stays warm instead of cold-starting per call.
func (m *Manager) CallTool(ctx context.Context, serverName, toolName string, args map[string]any) (*CallResult, error) {
	server, ok, err := m.serverByName(serverName)
	if err != nil {
		return nil, err
	}
	if ok {
		return withClient(m, ctx, server, func(c rpcClient) (*CallResult, error) {
			return c.callTool(ctx, toolName, args)
		})
	}
	return nil, fmt.Errorf("mcp server not found: %s", serverName)
}

// listServerTools lists the tools of one server (stdio or streamable-http).
// The result is cached per server (see toolsListCacheTTL) so repeated session
// opens / tool registrations do not spawn a stdio daemon on every call; the
// cache is keyed by the server config signature so a config change refetches.
func (m *Manager) listServerTools(ctx context.Context, server ServerConfig) ([]Tool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	flight, err := m.discoverToolsLocked(server)
	if flight == nil {
		var items []Tool
		if entry := m.toolsCache[server.Name]; err == nil && entry != nil {
			items = cloneTools(entry.tools)
		}
		m.mu.Unlock()
		return items, err
	}
	m.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-flight.done:
		return cloneTools(flight.tools), flight.err
	}
}

func (m *Manager) fetchServerTools(ctx context.Context, server ServerConfig) ([]Tool, error) {
	return withClient(m, ctx, server, func(c rpcClient) ([]Tool, error) {
		if _, err := c.initialize(ctx); err != nil {
			return nil, err
		}
		return c.listTools(ctx)
	})
}

// ListPrompts lists prompts exposed by all configured stdio MCP servers via
// the MCP prompts/list protocol.
func (m *Manager) ListPrompts(ctx context.Context) ([]Prompt, error) {
	cfg, err := LoadConfig(m.configPath)
	if err != nil {
		return nil, err
	}
	var prompts []Prompt
	for _, server := range cfg.Servers {
		if server.Type != ServerTypeStdio {
			continue
		}
		items, err := m.listServerPrompts(ctx, server)
		if err != nil {
			return nil, err
		}
		prompts = append(prompts, items...)
	}
	sort.Slice(prompts, func(i, j int) bool {
		if prompts[i].Server == prompts[j].Server {
			return prompts[i].Name < prompts[j].Name
		}
		return prompts[i].Server < prompts[j].Server
	})
	return prompts, nil
}

// GetPrompt renders one prompt on a stdio MCP server via the MCP prompts/get
// protocol. Text content is concatenated per message; raw output preserved.
func (m *Manager) GetPrompt(ctx context.Context, serverName, promptName string, arguments map[string]any) (*GetPromptResult, error) {
	cfg, err := LoadConfig(m.configPath)
	if err != nil {
		return nil, err
	}
	for _, server := range cfg.Servers {
		if server.Name != serverName {
			continue
		}
		if server.Type != ServerTypeStdio {
			return nil, fmt.Errorf("mcp server %s is not a stdio server", serverName)
		}
		return withClient(m, ctx, server, func(c rpcClient) (*GetPromptResult, error) {
			return c.getPrompt(ctx, promptName, arguments)
		})
	}
	return nil, fmt.Errorf("mcp server not found: %s", serverName)
}

// listServerPrompts lists the prompts of one MCP server.
func (m *Manager) listServerPrompts(ctx context.Context, server ServerConfig) ([]Prompt, error) {
	return withClient(m, ctx, server, func(c rpcClient) ([]Prompt, error) {
		return c.listPrompts(ctx)
	})
}

func resolveServerRoot(root, workspaceDir string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", fmt.Errorf("missing MCP server root")
	}
	if filepath.IsAbs(root) {
		return root, nil
	}
	if workspaceDir == "" {
		return "", fmt.Errorf("relative MCP server root requires workspace dir")
	}
	return filepath.Join(workspaceDir, filepath.FromSlash(root)), nil
}

func resolveFilesystemResourcePath(root, uri string) (string, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if filepath.IsAbs(filepath.FromSlash(uri)) {
		return "", fmt.Errorf("resource %q escapes MCP filesystem root", uri)
	}
	candidate := filepath.Join(rootAbs, filepath.Clean(filepath.FromSlash(uri)))
	rel, err := filepath.Rel(rootAbs, candidate)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("resource %q escapes MCP filesystem root", uri)
	}
	resolvedRoot, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", err
	}
	resolvedRel, err := filepath.Rel(resolvedRoot, resolved)
	if err != nil || resolvedRel == ".." || strings.HasPrefix(resolvedRel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("resource %q escapes MCP filesystem root through symbolic link", uri)
	}
	return candidate, nil
}

func detectMIMEType(filePath string) string {
	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".md":
		return "text/markdown"
	case ".txt", ".log", ".json", ".yaml", ".yml", ".xml", ".go", ".js", ".ts", ".tsx", ".jsx", ".css", ".html", ".sh":
		return "text/plain"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".pdf":
		return "application/pdf"
	default:
		return "application/octet-stream"
	}
}

func isBinaryMIME(mimeType string) bool {
	return !strings.HasPrefix(mimeType, "text/")
}

func isBinaryBytes(data []byte, mimeType string) bool {
	if !isBinaryMIME(mimeType) {
		return false
	}
	if len(data) == 0 {
		return false
	}
	return bytes.IndexByte(data, 0) >= 0 || mimeType != "application/octet-stream"
}

// MarshalConfig is a small helper for tests and fixtures.
func MarshalConfig(cfg Config) ([]byte, error) {
	return json.MarshalIndent(cfg, "", "  ")
}
