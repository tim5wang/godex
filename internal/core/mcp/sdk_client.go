package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tim5wang/godex/internal/version"
)

// errConnClosed marks a dead transport so the manager can drop the cached
// client and reconnect on the next call. The official SDK reports the same
// condition with its own sentinel, so alias it here and keep one name in the
// manager.
var errConnClosed = sdkmcp.ErrConnectionClosed

// stdioTerminateDuration bounds how long closing a stdio server waits after
// stdin closes before escalating to SIGTERM/SIGKILL.
const stdioTerminateDuration = 5 * time.Second

// ElicitationRequest is one round of user input a server asked for through
// Elicitation. Servers use it to confirm a destructive action or collect a
// missing parameter mid-call.
type ElicitationRequest struct {
	Server  string          `json:"server"`
	Message string          `json:"message"`
	Mode    string          `json:"mode,omitempty"`
	URL     string          `json:"url,omitempty"`
	Schema  json.RawMessage `json:"schema,omitempty"`
}

// ElicitationResponse is the answer handed back to the server. Action is
// "accept", "decline" or "cancel"; Content carries the form values when the
// action is accept.
type ElicitationResponse struct {
	Action  string         `json:"action"`
	Content map[string]any `json:"content,omitempty"`
}

// ElicitationHandler answers one ElicitationRequest. Returning an error makes
// the client report "cancel" to the server instead of dropping the request.
type ElicitationHandler func(ctx context.Context, req ElicitationRequest) (*ElicitationResponse, error)

// SetElicitationHandler installs the process-wide handler used when a server
// asks for user input. Without one, godex still answers every request (with
// "decline") so a modern server never blocks on a client that cannot reply.
func (m *Manager) SetElicitationHandler(h ElicitationHandler) {
	m.mu.Lock()
	m.elicitationHandler = h
	m.mu.Unlock()
}

// sdkClient is the rpcClient implementation for every external MCP server
// (stdio and streamable-http). The wire protocol — version negotiation,
// per-request metadata, pagination, subscriptions, cancellation — belongs to
// the official Go SDK; this type only maps SDK values onto godex's stable
// public types and applies godex's own error semantics.
type sdkClient struct {
	server  ServerConfig
	session *sdkmcp.ClientSession
}

// sdkTransportFor builds the SDK transport for one configured server.
func sdkTransportFor(server ServerConfig, handler ElicitationHandler) (sdkmcp.Transport, error) {
	switch server.Type {
	case ServerTypeStdio:
		if strings.TrimSpace(server.Command) == "" {
			return nil, fmt.Errorf("mcp server %s missing command", server.Name)
		}
		cmd := exec.Command(server.Command, server.Args...)
		cmd.Env = envForServer(server)
		return &sdkmcp.CommandTransport{Command: cmd, TerminateDuration: stdioTerminateDuration}, nil
	case ServerTypeHTTP:
		if strings.TrimSpace(server.URL) == "" {
			return nil, fmt.Errorf("mcp server %s missing url", server.Name)
		}
		client := &http.Client{}
		if len(server.Headers) > 0 {
			// Static headers (typically Authorization) are merged into every
			// request without overriding the headers the SDK sets itself.
			client.Transport = &staticHeaderTransport{base: http.DefaultTransport, headers: server.Headers}
		}
		return &sdkmcp.StreamableClientTransport{
			Endpoint:   server.URL,
			HTTPClient: client,
			MaxRetries: 3,
		}, nil
	}
	return nil, fmt.Errorf("unsupported MCP server type %q", server.Type)
}

// startSDKClient connects one MCP session and returns it as an rpcClient.
func startSDKClient(ctx context.Context, server ServerConfig, handler ElicitationHandler) (*sdkClient, error) {
	transport, err := sdkTransportFor(server, handler)
	if err != nil {
		return nil, err
	}
	opts := &sdkmcp.ClientOptions{}
	// Advertise elicitation and answer every request. A nil handler would make
	// the SDK reply "method not supported", which some servers surface as a
	// hard tool failure; declining is the cooperative default.
	opts.ElicitationHandler = func(ctx context.Context, req *sdkmcp.ElicitRequest) (*sdkmcp.ElicitResult, error) {
		return answerElicitation(ctx, server.Name, handler, req)
	}
	client := sdkmcp.NewClient(&sdkmcp.Implementation{
		Name:    "godex",
		Version: version.Version,
	}, opts)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("mcp %s connect: %w", server.Name, err)
	}
	return &sdkClient{server: server, session: session}, nil
}

// answerElicitation converts an SDK elicitation request into godex's shape and
// back, defaulting to "decline" when no handler is installed.
func answerElicitation(ctx context.Context, serverName string, handler ElicitationHandler, req *sdkmcp.ElicitRequest) (*sdkmcp.ElicitResult, error) {
	if req == nil || req.Params == nil {
		return &sdkmcp.ElicitResult{Action: "cancel"}, nil
	}
	if handler == nil {
		return &sdkmcp.ElicitResult{Action: "decline"}, nil
	}
	ask := ElicitationRequest{
		Server:  serverName,
		Message: req.Params.Message,
		Mode:    req.Params.Mode,
		URL:     req.Params.URL,
	}
	if req.Params.RequestedSchema != nil {
		if raw, err := json.Marshal(req.Params.RequestedSchema); err == nil {
			ask.Schema = raw
		}
	}
	resp, err := handler(ctx, ask)
	if err != nil || resp == nil {
		return &sdkmcp.ElicitResult{Action: "cancel"}, nil
	}
	action := strings.TrimSpace(resp.Action)
	switch action {
	case "accept", "decline", "cancel":
	default:
		action = "cancel"
	}
	return &sdkmcp.ElicitResult{Action: action, Content: resp.Content}, nil
}

// staticHeaderTransport applies configured headers to every outgoing request.
type staticHeaderTransport struct {
	base    http.RoundTripper
	headers map[string]string
}

func (t *staticHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for key, value := range t.headers {
		if clone.Header.Get(key) == "" {
			clone.Header.Set(key, value)
		}
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func (c *sdkClient) close() error {
	if c.session == nil {
		return nil
	}
	return c.session.Close()
}

// initialize reports the negotiated protocol version. The SDK performs the
// handshake inside Connect, so nothing is sent here.
func (c *sdkClient) initialize(context.Context) (string, error) {
	if res := c.session.InitializeResult(); res != nil {
		return res.ProtocolVersion, nil
	}
	return "", nil
}

// ProtocolVersion reports the version negotiated with this server.
func (c *sdkClient) ProtocolVersion() string {
	if res := c.session.InitializeResult(); res != nil {
		return res.ProtocolVersion
	}
	return ""
}

// listTools lists every tool, following pagination automatically.
func (c *sdkClient) listTools(ctx context.Context) ([]Tool, error) {
	var out []Tool
	for tool, err := range c.session.Tools(ctx, nil) {
		if err != nil {
			return nil, wrapSDKError("tools/list", err)
		}
		out = append(out, c.convertTool(tool))
	}
	return out, nil
}

func (c *sdkClient) convertTool(tool *sdkmcp.Tool) Tool {
	if tool == nil {
		return Tool{}
	}
	converted := Tool{
		Server:      c.server.Name,
		Name:        tool.Name,
		Title:       tool.Title,
		Description: tool.Description,
		InputSchema: marshalSchema(tool.InputSchema),
	}
	if tool.OutputSchema != nil {
		converted.OutputSchema = marshalSchema(tool.OutputSchema)
	}
	if a := tool.Annotations; a != nil {
		converted.Title = firstNonEmpty(converted.Title, a.Title)
		converted.ReadOnly = a.ReadOnlyHint
		converted.Idempotent = a.IdempotentHint
		converted.Destructive = a.DestructiveHint
		converted.OpenWorld = a.OpenWorldHint
	}
	return converted
}

// marshalSchema normalizes an SDK schema value (any JSON-schema-shaped value on
// the client side) back into the raw JSON godex passes to the model.
func marshalSchema(schema any) json.RawMessage {
	if schema == nil {
		return nil
	}
	if raw, ok := schema.(json.RawMessage); ok {
		return append(json.RawMessage(nil), raw...)
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil
	}
	return raw
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// callTool invokes one tool and flattens its result into godex's CallResult.
func (c *sdkClient) callTool(ctx context.Context, name string, args map[string]any) (*CallResult, error) {
	result, err := c.session.CallTool(ctx, &sdkmcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return nil, wrapSDKError("tools/call", err)
	}
	out := &CallResult{Server: c.server.Name, Tool: name, IsError: result.IsError}
	var lines []string
	for _, content := range result.Content {
		switch block := content.(type) {
		case *sdkmcp.TextContent:
			lines = append(lines, block.Text)
		case *sdkmcp.ImageContent:
			// SDK decodes the base64 wire value into raw bytes; godex keeps
			// base64 so images can be persisted as artifacts downstream.
			out.Images = append(out.Images, ImageContent{
				MimeType: block.MIMEType,
				Data:     base64.StdEncoding.EncodeToString(block.Data),
			})
		case *sdkmcp.EmbeddedResource:
			if block.Resource != nil {
				if block.Resource.Text != "" {
					lines = append(lines, block.Resource.Text)
				} else if len(block.Resource.Blob) > 0 {
					out.Images = append(out.Images, ImageContent{
						MimeType: block.Resource.MIMEType,
						Data:     base64.StdEncoding.EncodeToString(block.Resource.Blob),
					})
				}
			}
		case *sdkmcp.ResourceLink:
			lines = append(lines, fmt.Sprintf("[resource: %s]", block.URI))
		}
	}
	if result.StructuredContent != nil {
		if raw, err := json.Marshal(result.StructuredContent); err == nil {
			out.Structured = string(raw)
		}
	}
	out.Text = strings.Join(lines, "\n")
	if raw, err := json.Marshal(result); err == nil {
		out.Raw = string(raw)
	}
	return out, nil
}

// listPrompts lists every prompt template, following pagination.
func (c *sdkClient) listPrompts(ctx context.Context) ([]Prompt, error) {
	var out []Prompt
	for prompt, err := range c.session.Prompts(ctx, nil) {
		if err != nil {
			return nil, wrapSDKError("prompts/list", err)
		}
		if prompt == nil {
			continue
		}
		converted := Prompt{
			Server:      c.server.Name,
			Name:        prompt.Name,
			Title:       prompt.Title,
			Description: prompt.Description,
		}
		if len(prompt.Arguments) > 0 {
			if raw, err := json.Marshal(prompt.Arguments); err == nil {
				converted.Arguments = raw
			}
		}
		out = append(out, converted)
	}
	return out, nil
}

// getPrompt renders one prompt template.
func (c *sdkClient) getPrompt(ctx context.Context, name string, arguments map[string]any) (*GetPromptResult, error) {
	// The protocol types prompt arguments as strings.
	stringArgs := make(map[string]string, len(arguments))
	for key, value := range arguments {
		stringArgs[key] = fmt.Sprintf("%v", value)
	}
	result, err := c.session.GetPrompt(ctx, &sdkmcp.GetPromptParams{Name: name, Arguments: stringArgs})
	if err != nil {
		return nil, wrapSDKError("prompts/get", err)
	}
	out := &GetPromptResult{Server: c.server.Name, Prompt: name}
	for _, message := range result.Messages {
		if message == nil {
			continue
		}
		text := ""
		if content, ok := message.Content.(*sdkmcp.TextContent); ok {
			text = content.Text
		} else if content, ok := message.Content.(*sdkmcp.EmbeddedResource); ok && content.Resource != nil {
			text = content.Resource.Text
		}
		out.Messages = append(out.Messages, PromptMessage{Role: string(message.Role), Content: text})
	}
	if raw, err := json.Marshal(result); err == nil {
		out.Raw = string(raw)
	}
	return out, nil
}

// listResources lists every resource the server publishes, following
// pagination. Templates are reported alongside concrete resources so a caller
// can tell "enumerate" from "construct a URI".
func (c *sdkClient) listResources(ctx context.Context) ([]Resource, error) {
	var out []Resource
	for resource, err := range c.session.Resources(ctx, nil) {
		if err != nil {
			return nil, wrapSDKError("resources/list", err)
		}
		if resource == nil {
			continue
		}
		out = append(out, Resource{
			Server:      c.server.Name,
			URI:         resource.URI,
			Name:        firstNonEmpty(resource.Title, resource.Name),
			MIMEType:    resource.MIMEType,
			Description: resource.Description,
			Size:        resource.Size,
			Binary:      isBinaryMIME(resource.MIMEType),
		})
	}
	for template, err := range c.session.ResourceTemplates(ctx, nil) {
		if err != nil {
			return nil, wrapSDKError("resources/templates/list", err)
		}
		if template == nil {
			continue
		}
		out = append(out, Resource{
			Server:      c.server.Name,
			URI:         template.URITemplate,
			Name:        firstNonEmpty(template.Title, template.Name),
			MIMEType:    template.MIMEType,
			Description: template.Description,
			Template:    true,
		})
	}
	return out, nil
}

// readResource reads one resource by URI.
func (c *sdkClient) readResource(ctx context.Context, uri string) (*ReadResult, error) {
	result, err := c.session.ReadResource(ctx, &sdkmcp.ReadResourceParams{URI: uri})
	if err != nil {
		return nil, wrapSDKError("resources/read", err)
	}
	out := &ReadResult{Server: c.server.Name, URI: uri}
	for _, content := range result.Contents {
		if content == nil {
			continue
		}
		if out.MIMEType == "" {
			out.MIMEType = content.MIMEType
		}
		if content.Text != "" {
			if out.Text != "" {
				out.Text += "\n"
			}
			out.Text += content.Text
			continue
		}
		if len(content.Blob) > 0 {
			out.Binary = true
			out.Blob = base64.StdEncoding.EncodeToString(content.Blob)
			out.BlobMIME = content.MIMEType
		}
	}
	if out.MIMEType == "" {
		out.MIMEType = detectMIMETypeFromURI(uri)
	}
	if out.Binary {
		out.Summary = fmt.Sprintf("Binary resource %s returned by %s", uri, c.server.Name)
	} else {
		out.Summary = fmt.Sprintf("Loaded text resource %s from %s", uri, c.server.Name)
	}
	return out, nil
}

// wrapSDKError keeps the sentinel chain intact (so a dead connection can be
// detected and the client recycled) while naming the failing method.
func wrapSDKError(method string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sdkmcp.ErrConnectionClosed) {
		return fmt.Errorf("mcp %s: %w: %v", method, errConnClosed, err)
	}
	return fmt.Errorf("mcp %s: %w", method, err)
}

// envForServer renders the configured environment for a stdio server.
func envForServer(server ServerConfig) []string {
	out := make([]string, 0, len(server.Env))
	for key, value := range server.Env {
		out = append(out, key+"="+value)
	}
	return out
}

// detectMIMETypeFromURI derives a MIME type from a resource URI's extension.
func detectMIMETypeFromURI(uri string) string {
	return detectMIMEType(strings.ToLower(uri))
}
