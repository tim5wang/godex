package conversation

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/platform/logger"
)

// OpenAIClient sends OpenAI-compatible Chat Completions requests.
type OpenAIClient struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
	// requestGzip gzip-compresses the request body (Content-Encoding: gzip).
	// Enable it for providers known to accept gzip request bodies (such as a
	// godex usage gateway) to slash cross-network traffic; plain third-party
	// endpoints must stay off.
	requestGzip bool
	// maxCompletionTokens is learned from providers that explicitly reject
	// max_tokens and require max_completion_tokens instead.
	maxCompletionTokens atomic.Bool
	// Learned per client only after an explicit unsupported-field error.
	cacheFieldsUnsupported atomic.Bool
}

// NewOpenAIClient creates an OpenAI-compatible conversation client.
func NewOpenAIClient(baseURL, apiKey string, timeout time.Duration) *OpenAIClient {
	httpClient := &http.Client{Transport: newDefaultTransport()}
	if timeout > 0 {
		httpClient.Timeout = timeout
	}
	return &OpenAIClient{
		baseURL:    strings.TrimRight(baseURL, "/"),
		apiKey:     apiKey,
		httpClient: httpClient,
	}
}

// SetRequestGzip toggles request-body gzip compression.
func (c *OpenAIClient) SetRequestGzip(enabled bool) {
	c.requestGzip = enabled
}

func (c *OpenAIClient) Call(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
	start := time.Now()
	var finalResp *protocol.Response
	var finalErr error
	defer func() {
		notifyUsage(ctx, UsageEvent{Request: req, Response: finalResp, Error: finalErr, Latency: time.Since(start)})
	}()
	httpResp, body, errorBody, err := c.doOpenAIRequest(ctx, req, false, false)
	if err != nil {
		finalErr = err
		return nil, err
	}
	defer httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusOK {
		finalErr = formatAPIError(httpResp.StatusCode, errorBody)
		return nil, finalErr
	}
	var decoded openAIResponse
	if err := json.NewDecoder(httpResp.Body).Decode(&decoded); err != nil {
		finalErr = err
		return nil, err
	}
	if logger.LevelEnabled(logger.LevelDebug) {
		logger.Debugf("OpenAI-compatible LLM Call: %s", string(body))
	}
	response := openAIResponseToProtocol(decoded)
	finalResp = response
	if logger.LevelEnabled(logger.LevelDebug) {
		debug, _ := json.Marshal(response)
		logger.Debugf("OpenAI-compatible LLM Response: %s", string(debug))
	}
	return response, nil
}

func (c *OpenAIClient) Stream(ctx context.Context, req protocol.Request, handler StreamHandler) (*protocol.Response, error) {
	start := time.Now()
	var finalResp *protocol.Response
	var finalErr error
	defer func() {
		notifyUsage(ctx, UsageEvent{Request: req, Response: finalResp, Error: finalErr, Latency: time.Since(start), Stream: true})
	}()
	httpResp, body, errorBody, err := c.doOpenAIRequest(ctx, req, true, true)
	if err != nil {
		finalErr = err
		return nil, err
	}
	if httpResp.StatusCode != http.StatusOK {
		// Some OpenAI-compatible providers reject stream_options with HTTP
		// 400. Retry once without it so they keep working; the only loss is
		// usage observability (the previous behavior) for such providers.
		if httpResp.StatusCode == http.StatusBadRequest && bodyHasStreamOptions(body) {
			httpResp.Body.Close()
			retried, _, retryErrorBody, retryErr := c.doOpenAIRequest(ctx, req, true, false)
			if retryErr != nil {
				finalErr = retryErr
				return nil, retryErr
			}
			httpResp = retried
			errorBody = retryErrorBody
			if httpResp.StatusCode == http.StatusOK {
				defer httpResp.Body.Close()
				finalResp, finalErr = parseOpenAIStream(httpResp.Body, handler)
				return finalResp, finalErr
			}
		}
		defer httpResp.Body.Close()
		finalErr = formatAPIError(httpResp.StatusCode, errorBody)
		return nil, finalErr
	}
	defer httpResp.Body.Close()
	finalResp, finalErr = parseOpenAIStream(httpResp.Body, handler)
	return finalResp, finalErr
}

func (c *OpenAIClient) buildRequest(req protocol.Request, stream bool) ([]byte, error) {
	return c.buildRequestBody(req, stream, true)
}

// Learn each compatibility switch at most once per request. A provider
// may reject both max_tokens and cache routing fields in separate responses.
func (c *OpenAIClient) doOpenAIRequest(ctx context.Context, req protocol.Request, stream, includeUsage bool) (*http.Response, []byte, []byte, error) {
	var retriedTokens, retriedCache bool
	for {
		body, err := c.buildRequestBody(req, stream, includeUsage)
		if err != nil {
			return nil, nil, nil, err
		}
		resp, err := c.do(ctx, body, stream)
		if err != nil {
			return nil, body, nil, err
		}
		if resp.StatusCode == http.StatusOK {
			return resp, body, nil, nil
		}
		errorBody, _ := io.ReadAll(resp.Body)
		switch {
		case !retriedTokens && shouldUseMaxCompletionTokens(resp.StatusCode, body, errorBody):
			retriedTokens = true
			c.maxCompletionTokens.Store(true)
		case !retriedCache && shouldDropPromptCacheFields(resp.StatusCode, body, errorBody):
			retriedCache = true
			c.cacheFieldsUnsupported.Store(true)
		default:
			return resp, body, errorBody, nil
		}
		resp.Body.Close()
	}
}

// buildRequestBody builds the wire payload. includeUsage controls whether a
// streaming request asks the provider to emit a final usage chunk via
// stream_options; the 400-fallback in Stream passes false to retry without it
// for providers that reject the field.
func (c *OpenAIClient) buildRequestBody(req protocol.Request, stream, includeUsage bool) ([]byte, error) {
	msgs := openAIMessagesFromProtocol(req)
	msgs = applyRuntimeTail(msgs, req.RuntimeTail)
	tools := openAIToolsFromProtocol(req.Tools)

	// Anthropic-style cache_control breakpoints for OpenRouter / Anthropic routing.
	// Only apply when:
	// 1. We have a PromptCacheKey (caching is desired)
	// 2. The model name starts with "anthropic/" (meaning OpenRouter routing to Anthropic)
	// 3. We have tools or messages to annotate
	//
	// Other OpenAI-compatible providers (DeepSeek, etc.) don't understand
	// Anthropic-style content array format, so they are safely skipped.
	useAnthropicCache := req.PromptCacheKey != "" && strings.HasPrefix(req.Model, "anthropic/")
	if useAnthropicCache {
		cacheCtrl := cacheControlValueOpenAI(req.PromptCacheRetention)

		// Mark the last tool definition with cache_control.
		if cacheCtrl != nil && len(tools) > 0 {
			lastTool := tools[len(tools)-1]
			lastTool.CacheControl = cacheCtrl
			tools[len(tools)-1] = lastTool
		}

		// Convert the last message's string content to array format with cache_control.
		if cacheCtrl != nil && len(msgs) > 0 {
			lastMsg := msgs[len(msgs)-1]
			if lastMsg.Content != "" {
				lastMsg.ContentParts = []openAIContentPart{
					{Type: "text", Text: lastMsg.Content, CacheControl: cacheCtrl},
				}
				lastMsg.Content = ""
				msgs[len(msgs)-1] = lastMsg
			}
		}
	}

	wire := openAIRequest{
		Model:           req.Model,
		Stream:          stream,
		Messages:        msgs,
		Tools:           tools,
		StreamOptions:   streamOptionsFor(stream, includeUsage),
		ReasoningEffort: normalizeOpenAIReasoningEffort(req.ReasoningEffort),
	}
	if !c.cacheFieldsUnsupported.Load() {
		wire.PromptCacheKey = req.PromptCacheKey
		wire.PromptCacheRetention = req.PromptCacheRetention
	}
	if c.maxCompletionTokens.Load() {
		wire.MaxCompletionTokens = req.MaxTokens
	} else {
		wire.MaxTokens = req.MaxTokens
	}
	if strings.TrimSpace(req.System) != "" {
		sysMsg := openAIMessage{Role: "system", Content: req.System}
		// For OpenRouter + Anthropic models, add cache_control to system prompt.
		if useAnthropicCache {
			cacheCtrl := cacheControlValueOpenAI(req.PromptCacheRetention)
			if cacheCtrl != nil {
				sysMsg.ContentParts = []openAIContentPart{
					{Type: "text", Text: req.System, CacheControl: cacheCtrl},
				}
				sysMsg.Content = ""
			}
		}
		wire.Messages = append([]openAIMessage{sysMsg}, wire.Messages...)
	}
	return json.Marshal(wire)
}

// cacheControlValueOpenAI returns a cache_control object based on retention.
// Returns nil when retention is empty (caching disabled).
func cacheControlValueOpenAI(retention string) *openAICacheControl {
	switch strings.TrimSpace(retention) {
	case "":
		return nil
	case "short":
		return &openAICacheControl{Type: "ephemeral"}
	case "24h", "long":
		return &openAICacheControl{Type: "ephemeral", TTL: "24h"}
	default:
		return &openAICacheControl{Type: "ephemeral", TTL: strings.TrimSpace(retention)}
	}
}

func (c *OpenAIClient) do(ctx context.Context, body []byte, stream bool) (*http.Response, error) {
	endpoint := c.baseURL
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/v1/chat/completions"
	}
	var reader io.Reader = bytes.NewReader(body)
	if c.requestGzip {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		if _, err := zw.Write(body); err != nil {
			return nil, err
		}
		if err := zw.Close(); err != nil {
			return nil, err
		}
		reader = &buf
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, reader)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.requestGzip {
		httpReq.Header.Set("Content-Encoding", "gzip")
	}
	if stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	}
	if strings.TrimSpace(c.apiKey) != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	// Session affinity headers for cache-aware routing.
	if usage, ok := UsageContextFromContext(ctx); ok && strings.TrimSpace(usage.SessionID) != "" {
		sid := strings.TrimSpace(usage.SessionID)
		httpReq.Header.Set("session_id", sid)
		httpReq.Header.Set("x-client-request-id", sid)
		httpReq.Header.Set("x-session-affinity", sid)
	}
	return c.httpClient.Do(httpReq)
}

type openAIRequest struct {
	Model                string               `json:"model"`
	Messages             []openAIMessage      `json:"messages"`
	MaxTokens            int                  `json:"max_tokens,omitempty"`
	MaxCompletionTokens  int                  `json:"max_completion_tokens,omitempty"`
	Tools                []openAITool         `json:"tools,omitempty"`
	Stream               bool                 `json:"stream,omitempty"`
	StreamOptions        *openAIStreamOptions `json:"stream_options,omitempty"`
	ReasoningEffort      string               `json:"reasoning_effort,omitempty"`
	PromptCacheKey       string               `json:"prompt_cache_key,omitempty"`
	PromptCacheRetention string               `json:"prompt_cache_retention,omitempty"`
}

// openAIStreamOptions is the OpenAI-standard stream_options payload. Setting
// include_usage asks the provider to emit a final usage chunk (input/output
// and cached_tokens) at the end of the stream. Without it, endpoints like
// Volcengine ARK / GLM coding APIs omit usage from streaming responses
// entirely, so godex cannot observe cache hits and reports a 0% hit rate even
// though the server caches well.
type openAIStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// streamOptionsFor returns the stream_options payload for streaming requests
// that ask for usage. Non-streaming requests already carry usage in the
// response body, and the 400-fallback in Stream requests without it, so no
// stream_options is set in either case.
func streamOptionsFor(stream, includeUsage bool) *openAIStreamOptions {
	if !stream || !includeUsage {
		return nil
	}
	return &openAIStreamOptions{IncludeUsage: true}
}

// bodyHasStreamOptions reports whether a request body asked for stream usage.
func bodyHasStreamOptions(body []byte) bool {
	return bytes.Contains(body, []byte(`"stream_options"`))
}

func shouldUseMaxCompletionTokens(statusCode int, requestBody, errorBody []byte) bool {
	if statusCode != http.StatusBadRequest || !bytes.Contains(requestBody, []byte(`"max_tokens"`)) {
		return false
	}
	message := strings.ToLower(string(errorBody))
	if !strings.Contains(message, "max_tokens") || !strings.Contains(message, "max_completion_tokens") {
		return false
	}
	var apiError struct {
		Error struct {
			Code    string `json:"code"`
			Param   string `json:"param"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(errorBody, &apiError) == nil &&
		strings.EqualFold(apiError.Error.Param, "max_tokens") &&
		strings.EqualFold(apiError.Error.Code, "unsupported_parameter") &&
		strings.Contains(strings.ToLower(apiError.Error.Message), "max_completion_tokens") {
		return true
	}
	return strings.Contains(message, "'max_tokens' is not supported") ||
		strings.Contains(message, "`max_tokens` is not supported") ||
		strings.Contains(message, "max_tokens is not supported") ||
		strings.Contains(message, "unsupported parameter: 'max_tokens'") ||
		strings.Contains(message, "unsupported parameter: max_tokens") ||
		strings.Contains(message, "unsupported parameter max_tokens")
}

type openAIContentPart struct {
	Type         string              `json:"type"`
	Text         string              `json:"text,omitempty"`
	CacheControl *openAICacheControl `json:"cache_control,omitempty"`
}

type openAICacheControl struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

type openAIMessage struct {
	Role             string              `json:"role"`
	Content          string              `json:"content,omitempty"`
	ContentParts     []openAIContentPart `json:"-"`
	ReasoningContent string              `json:"reasoning_content,omitempty"`
	ToolCallID       string              `json:"tool_call_id,omitempty"`
	ToolCalls        []openAIToolCall    `json:"tool_calls,omitempty"`
}

// MarshalJSON supports both string content and array content with cache_control.
// The content field is ALWAYS emitted, even when empty: strict OpenAI-compatible
// gateways (Volcengine ARK, AIS/company gateways) reject messages whose content
// key is missing entirely with a 400 ("missing field `content`"). Pure tool-call
// assistant turns and empty tool results would otherwise omit it.
func (m openAIMessage) MarshalJSON() ([]byte, error) {
	payload := map[string]interface{}{
		"role":    m.Role,
		"content": m.Content,
	}
	if len(m.ContentParts) > 0 {
		payload["content"] = m.ContentParts
	}
	if m.ReasoningContent != "" {
		payload["reasoning_content"] = m.ReasoningContent
	}
	if m.ToolCallID != "" {
		payload["tool_call_id"] = m.ToolCallID
	}
	if len(m.ToolCalls) > 0 {
		payload["tool_calls"] = m.ToolCalls
	}
	return json.Marshal(payload)
}

type openAITool struct {
	Type         string              `json:"type"`
	Function     openAIFunction      `json:"function"`
	CacheControl *openAICacheControl `json:"cache_control,omitempty"`
}

type openAIFunction struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Parameters  map[string]interface{} `json:"parameters,omitempty"`
	Strict      bool                   `json:"strict,omitempty"`
}

type openAIToolCall struct {
	ID       string           `json:"id,omitempty"`
	Type     string           `json:"type,omitempty"`
	Function openAIToolCallFn `json:"function"`
	Index    int              `json:"index,omitempty"`
}

type openAIToolCallFn struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type openAIResponse struct {
	Error   *streamWireError `json:"error,omitempty"`
	Choices []openAIChoice   `json:"choices"`
	Usage   openAIUsage      `json:"usage,omitempty"`
}

func shouldDropPromptCacheFields(statusCode int, requestBody, errorBody []byte) bool {
	if statusCode != http.StatusBadRequest {
		return false
	}
	var failure struct {
		Error struct {
			Code    string
			Param   string
			Message string
		}
	}
	if json.Unmarshal(errorBody, &failure) != nil {
		return false
	}
	e := failure.Error
	if e.Param != "prompt_cache_key" && e.Param != "prompt_cache_retention" {
		return false
	}
	// Check the top-level request so matching text in a message or a tool
	// schema cannot trigger a second retry after the fields have been removed.
	var fields map[string]json.RawMessage
	if json.Unmarshal(requestBody, &fields) != nil || fields[e.Param] == nil {
		return false
	}
	msg := strings.ToLower(e.Message)
	return e.Code == "unknown_parameter" || e.Code == "unsupported_parameter" || strings.Contains(msg, "unknown parameter") || strings.Contains(msg, "unsupported parameter")
}

type openAIUsage struct {
	PromptTokens            int                     `json:"prompt_tokens,omitempty"`
	CompletionTokens        int                     `json:"completion_tokens,omitempty"`
	PromptTokensDetails     openAITokenUsageDetails `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails openAITokenUsageDetails `json:"completion_tokens_details,omitempty"`
	InputTokens             int                     `json:"input_tokens,omitempty"`
	OutputTokens            int                     `json:"output_tokens,omitempty"`
	InputTokensDetails      openAITokenUsageDetails `json:"input_tokens_details,omitempty"`
	OutputTokensDetails     openAITokenUsageDetails `json:"output_tokens_details,omitempty"`
	// DeepSeek-style providers report cache hit/miss as top-level fields
	// instead of the OpenAI *_details sub-object.
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens,omitempty"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens,omitempty"`
}

type openAITokenUsageDetails struct {
	CachedTokens     int `json:"cached_tokens,omitempty"`
	CacheReadTokens  int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  int `json:"reasoning_tokens,omitempty"`
}

type openAIChoice struct {
	Message      openAIMessage `json:"message"`
	Delta        openAIMessage `json:"delta"`
	FinishReason string        `json:"finish_reason"`
}

func openAIMessagesFromProtocol(req protocol.Request) []openAIMessage {
	out := make([]openAIMessage, 0, len(req.Messages))
	for _, msg := range req.Messages {
		switch msg.Role {
		case protocol.RoleAssistant:
			out = append(out, openAIAssistantMessage(msg, req.IncludeReasoningContent))
		default:
			out = append(out, openAIUserMessages(msg)...)
		}
	}
	return out
}

// applyRuntimeTail appends the volatile runtime tail to the request instead of
// emitting it as a fresh user turn. When the wire ends with a tool message
// (the common in-turn case), the tail rides inside that tool result and a
// constant continuation marker satisfies the provider's role alternation.
// When the wire ends with a user message (new user turn), the tail merges into
// it directly. This keeps the churn at the prompt tail for prefix caching
// without making the model interpret runtime state as a user instruction.
func applyRuntimeTail(msgs []openAIMessage, tail string) []openAIMessage {
	tail = strings.TrimSpace(tail)
	if tail == "" {
		return msgs
	}
	if len(msgs) == 0 {
		return []openAIMessage{{Role: "user", Content: tail}}
	}
	last := msgs[len(msgs)-1]
	switch last.Role {
	case "tool":
		sep := ""
		if strings.TrimSpace(last.Content) != "" {
			sep = "\n\n"
		}
		last.Content += sep + tail
		msgs[len(msgs)-1] = last
		// OpenAI-compatible providers expect a user/assistant message after
		// tool results; a constant continuation marker is byte-stable and does
		// not read as a new instruction.
		msgs = append(msgs, openAIMessage{Role: "user", Content: continueRuntimeTailMarker})
	case "user":
		sep := ""
		if strings.TrimSpace(last.Content) != "" {
			sep = "\n\n"
		}
		last.Content += sep + tail
		msgs[len(msgs)-1] = last
	default:
		msgs = append(msgs, openAIMessage{Role: "user", Content: tail})
	}
	return msgs
}

// continueRuntimeTailMarker is the constant user message appended after a
// tool-result tail so the request never ends on a tool role.
const continueRuntimeTailMarker = "Continue."

func openAIUserMessages(msg protocol.APIMessage) []openAIMessage {
	out := make([]openAIMessage, 0, 1)
	var text strings.Builder
	for _, block := range msg.Content {
		switch block.Type {
		case protocol.BlockToolResult:
			if strings.TrimSpace(text.String()) != "" {
				out = append(out, openAIMessage{Role: "user", Content: strings.TrimSpace(text.String())})
				text.Reset()
			}
			out = append(out, openAIMessage{Role: "tool", ToolCallID: block.ToolUseID, Content: toolResultWireContent(block.Content)})
		case protocol.BlockText:
			if block.Text != "" {
				if text.Len() > 0 {
					text.WriteString("\n")
				}
				text.WriteString(block.Text)
			}
		case protocol.BlockImage:
			if text.Len() > 0 {
				text.WriteString("\n")
			}
			mediaType := ""
			if block.Source != nil {
				mediaType = block.Source.MediaType
			}
			text.WriteString("[image attachment")
			if mediaType != "" {
				text.WriteString(": ")
				text.WriteString(mediaType)
			}
			text.WriteString("]")
		}
	}
	if strings.TrimSpace(text.String()) != "" || len(out) == 0 {
		out = append(out, openAIMessage{Role: "user", Content: strings.TrimSpace(text.String())})
	}
	return out
}

// toolResultWireContent returns the tool-result content to place on the wire.
// Empty tool output still needs non-empty content on the wire for strict
// OpenAI-compatible gateways (same guard DSH applies): a tool message whose
// content is an empty string can be rejected by serde that treats "" as
// "not provided".
func toolResultWireContent(content string) string {
	if strings.TrimSpace(content) == "" {
		return "(no output)"
	}
	return content
}

// normalizeOpenAIReasoningEffort validates a reasoning_effort hint before it
// goes on the openai_compatible wire. The OpenAI-compatible reasoning field
// is a plain string in the standard vocabulary (none|minimal|low|medium|high|
// xhigh); unknown values are dropped so a typo cannot be forwarded to the
// provider and rejected.
func normalizeOpenAIReasoningEffort(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "none", "minimal", "low", "medium", "high", "xhigh":
		return strings.ToLower(strings.TrimSpace(effort))
	default:
		return ""
	}
}

func openAIAssistantMessage(msg protocol.APIMessage, includeReasoning bool) openAIMessage {
	var text strings.Builder
	var calls []openAIToolCall
	for _, block := range msg.Content {
		switch block.Type {
		case protocol.BlockText:
			if block.Text != "" {
				if text.Len() > 0 {
					text.WriteString("\n")
				}
				text.WriteString(block.Text)
			}
		case protocol.BlockToolUse:
			input := block.Input
			if input == nil {
				input = map[string]interface{}{}
			}
			args, _ := json.Marshal(input)
			calls = append(calls, openAIToolCall{
				ID:   block.ID,
				Type: "function",
				Function: openAIToolCallFn{
					Name:      block.Name,
					Arguments: string(args),
				},
			})
		}
	}
	assistant := openAIMessage{Role: "assistant", Content: strings.TrimSpace(text.String()), ToolCalls: calls}
	if includeReasoning {
		assistant.ReasoningContent = msg.ReasoningContent
	}
	return assistant
}

func openAIToolsFromProtocol(tools []protocol.ToolSchema) []openAITool {
	out := make([]openAITool, 0, len(tools))
	for _, tool := range tools {
		params := openAIFunctionParameters(tool.InputSchema)
		out = append(out, openAITool{
			Type: "function",
			Function: openAIFunction{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  params,
				Strict:      openAIJSONSchemaStrictCompatible(params),
			},
		})
	}
	return out
}

func openAIFunctionParameters(schema map[string]interface{}) map[string]interface{} {
	params := map[string]interface{}{}
	for key, item := range schema {
		params[key] = normalizeOpenAIJSONSchemaValue(item)
	}
	if _, ok := params["type"]; !ok {
		params["type"] = "object"
	}
	return normalizeOpenAIJSONSchemaObject(params)
}

func normalizeOpenAIJSONSchemaObject(schema map[string]interface{}) map[string]interface{} {
	if schema == nil {
		return map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}
	}
	if schema["type"] == "object" {
		properties, ok := schema["properties"].(map[string]interface{})
		if !ok || properties == nil {
			schema["properties"] = map[string]interface{}{}
		} else {
			cloned := make(map[string]interface{}, len(properties))
			for name, property := range properties {
				cloned[name] = normalizeOpenAIJSONSchemaValue(property)
			}
			schema["properties"] = cloned
		}
		if _, ok := schema["additionalProperties"]; !ok {
			schema["additionalProperties"] = false
		}
	}
	if items, ok := schema["items"]; ok {
		schema["items"] = normalizeOpenAIJSONSchemaValue(items)
	}
	return schema
}

func openAIJSONSchemaStrictCompatible(schema map[string]interface{}) bool {
	if schema == nil {
		return true
	}
	if schema["type"] == "object" {
		if schema["additionalProperties"] != false {
			return false
		}
		properties, ok := schema["properties"].(map[string]interface{})
		if !ok {
			return false
		}
		required := openAIRequiredSet(schema["required"])
		for name, property := range properties {
			if _, ok := required[name]; !ok {
				return false
			}
			if !openAIJSONSchemaValueStrictCompatible(property) {
				return false
			}
		}
	}
	if items, ok := schema["items"]; ok {
		return openAIJSONSchemaValueStrictCompatible(items)
	}
	return true
}

func openAIJSONSchemaValueStrictCompatible(value interface{}) bool {
	switch typed := value.(type) {
	case map[string]interface{}:
		return openAIJSONSchemaStrictCompatible(typed)
	case []interface{}:
		for _, item := range typed {
			if !openAIJSONSchemaValueStrictCompatible(item) {
				return false
			}
		}
	}
	return true
}

func openAIRequiredSet(value interface{}) map[string]struct{} {
	required := map[string]struct{}{}
	switch typed := value.(type) {
	case []string:
		for _, item := range typed {
			required[item] = struct{}{}
		}
	case []interface{}:
		for _, item := range typed {
			if name, ok := item.(string); ok {
				required[name] = struct{}{}
			}
		}
	}
	return required
}

func normalizeOpenAIJSONSchemaValue(value interface{}) interface{} {
	switch typed := value.(type) {
	case map[string]interface{}:
		cloned := make(map[string]interface{}, len(typed))
		for key, item := range typed {
			cloned[key] = normalizeOpenAIJSONSchemaValue(item)
		}
		return normalizeOpenAIJSONSchemaObject(cloned)
	case []interface{}:
		cloned := make([]interface{}, len(typed))
		for i, item := range typed {
			cloned[i] = normalizeOpenAIJSONSchemaValue(item)
		}
		return cloned
	default:
		return value
	}
}

func openAIResponseToProtocol(resp openAIResponse) *protocol.Response {
	if len(resp.Choices) == 0 {
		return &protocol.Response{Usage: openAIUsageToProtocol(resp.Usage)}
	}
	choice := resp.Choices[0]
	blocks := make([]protocol.Block, 0, 1+len(choice.Message.ToolCalls))
	if text := strings.TrimSpace(choice.Message.Content); text != "" {
		blocks = append(blocks, protocol.TextBlock(text))
	}
	for _, call := range choice.Message.ToolCalls {
		blocks = append(blocks, openAIToolCallToBlock(call))
	}
	return &protocol.Response{Content: blocks, StopReason: choice.FinishReason, ReasoningContent: choice.Message.ReasoningContent, Usage: openAIUsageToProtocol(resp.Usage)}
}

func openAIUsageToProtocol(usage openAIUsage) *protocol.Usage {
	input := usage.PromptTokens
	if input == 0 {
		input = usage.InputTokens
	}
	output := usage.CompletionTokens
	if output == 0 {
		output = usage.OutputTokens
	}
	cacheRead := usage.PromptTokensDetails.CachedTokens + usage.PromptTokensDetails.CacheReadTokens + usage.InputTokensDetails.CachedTokens + usage.InputTokensDetails.CacheReadTokens
	cacheWrite := usage.PromptTokensDetails.CacheWriteTokens + usage.InputTokensDetails.CacheWriteTokens
	if usage.PromptCacheHitTokens > 0 {
		// DeepSeek reports cache hits only via the top-level field.
		cacheRead += usage.PromptCacheHitTokens
	}
	// Normalize InputTokens to the Anthropic convention: it counts only the
	// UNCACHED prompt tokens. OpenAI-style prompt_tokens / input_tokens
	// include the cached portion, so subtract it to keep the canonical
	// protocol.Usage comparable across providers (cache hit rate =
	// cache_read / (input + cache_read)). DeepSeek goes further and reports
	// the miss count directly, which is exactly the uncached input.
	if usage.PromptCacheMissTokens > 0 {
		input = usage.PromptCacheMissTokens
	} else if cacheRead > 0 && input >= cacheRead {
		input -= cacheRead
	}
	if input == 0 && output == 0 && cacheRead == 0 && cacheWrite == 0 {
		return nil
	}
	return &protocol.Usage{
		InputTokens:      input,
		OutputTokens:     output,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: cacheWrite,
	}
}

func openAIToolCallToBlock(call openAIToolCall) protocol.Block {
	input := parseToolArguments(call.Function.Arguments)
	block := protocol.ToolUseBlock(call.ID, call.Function.Name, input)
	// Forward the OpenAI tool_calls[].index so the gateway can emit
	// the same index on the wire and the OpenAI SDK's per-chunk
	// dedup (which keys on index) works for multiple tool calls in
	// a single assistant turn. Anthropic callers ignore this field.
	block.Index = call.Index
	return block
}

func parseOpenAIStream(reader io.Reader, handler StreamHandler) (*protocol.Response, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	streamStarted := false
	terminal := false
	var text strings.Builder
	calls := map[int]*openAIToolCall{}
	order := make([]int, 0)
	finishReason := ""
	var reasoning strings.Builder
	// Track the latest usage from the stream. OpenAI providers emit
	// usage in the final chunk (the one with finish_reason), and some
	// providers also include it in every chunk. We capture the last
	// non-empty usage so the gateway can surface input/output/cache
	// token counts to the downstream client (e.g. pi's context-usage
	// display). Without this, pi always shows 0% because the upstream
	// provider's token counts never reach the client.
	var lastUsage *protocol.Usage
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "data:") {
			continue
		}
		if !streamStarted {
			streamStarted = true
			// Mirrors the Responses/codex clients: the first streamed event
			// marks the start so TTFT is measured and the frontend can show a
			// "thinking..." placeholder instead of a blank wait.
			if handler.OnStreamStarted != nil {
				handler.OnStreamStarted()
			}
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			terminal = true
			continue
		}
		if payload == "" {
			continue
		}
		var event openAIResponse
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			return nil, err
		}
		if event.Error != nil {
			return nil, streamEventError(event.Error)
		}
		// Capture usage from the stream. OpenAI providers emit usage in
		// the final chunk (the one with finish_reason) and optionally in
		// every chunk. We convert the last non-empty usage payload to
		// protocol.Usage so the gateway can relay it to downstream
		// clients (e.g. pi for context usage display).
		if usage := openAIUsageToProtocol(event.Usage); usage != nil {
			lastUsage = usage
		}
		if len(event.Choices) == 0 {
			continue
		}
		choice := event.Choices[0]
		if choice.FinishReason != "" {
			finishReason = choice.FinishReason
			terminal = true
		}
		if choice.Delta.Content != "" {
			text.WriteString(choice.Delta.Content)
			if handler.OnTextDelta != nil {
				handler.OnTextDelta(choice.Delta.Content)
			}
		}
		if choice.Delta.ReasoningContent != "" {
			reasoning.WriteString(choice.Delta.ReasoningContent)
			// Forward reasoning deltas live so the frontend can show the
			// "thinking…" stream for openai_compatible providers (mirrors the
			// Responses client's reasoning_summary_text forwarding). Without
			// this the reasoning is only accumulated into the final response
			// and the runtime's OnAssistantThinkingDelta never fires, so
			// thinking is lost from both the live feed and the persisted
			// timeline.
			if handler.OnThinkingDelta != nil {
				handler.OnThinkingDelta(choice.Delta.ReasoningContent, "")
			}
		}
		for _, deltaCall := range choice.Delta.ToolCalls {
			idx := deltaCall.Index
			call := calls[idx]
			if call == nil {
				call = &openAIToolCall{Index: idx, Type: "function"}
				calls[idx] = call
				order = append(order, idx)
			}
			if deltaCall.ID != "" {
				call.ID = deltaCall.ID
			}
			if deltaCall.Type != "" {
				call.Type = deltaCall.Type
			}
			if deltaCall.Function.Name != "" {
				call.Function.Name = deltaCall.Function.Name
			}
			if deltaCall.Function.Arguments != "" {
				call.Function.Arguments += deltaCall.Function.Arguments
			}
			// Notify the StreamHandler that a tool_call delta arrived so the
			// OpenAI usage-gateway (routes_usage.go streamUsageGatewayChatCompletions)
			// can forward the delta.tool_calls chunk to the wire. OpenAI SDKs and
			// Codex-style clients depend on these deltas to assemble JSON arguments
			// in their tool loops. We pass deltaCall.Function.Arguments (the new
			// fragment that just arrived in this SSE frame) rather than
			// call.Function.Arguments (the cumulative string we accumulate
			// locally). OpenAI SDKs concatenate arguments across chunks, so
			// sending the cumulative string on every chunk would corrupt the
			// final JSON. Mirror of parseMessageStream's OnToolUse hook for the
			// Anthropic path (see internal/core/conversation/client.go).
			if handler.OnToolUse != nil {
				handler.OnToolUse(openAIToolCallToBlock(*call), deltaCall.Function.Arguments)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if !terminal {
		return nil, io.ErrUnexpectedEOF
	}
	blocks := make([]protocol.Block, 0, 1+len(order))
	// Surface OpenAI `reasoning_content` deltas as a thinking block
	// (alongside the consolidated `ReasoningContent` string the
	// OpenAI response shape expects). Pi's OpenAI provider does the
	// same — reasoning is just a thinking block with no signature —
	// so the gateway can round-trip to either OpenAI or Anthropic
	// shape without losing the model's chain-of-thought.
	if strings.TrimSpace(reasoning.String()) != "" {
		blocks = append(blocks, protocol.ThinkingBlock(reasoning.String(), "", false))
	}
	if strings.TrimSpace(text.String()) != "" {
		blocks = append(blocks, protocol.TextBlock(text.String()))
	}
	for _, idx := range order {
		if calls[idx] != nil {
			blocks = append(blocks, openAIToolCallToBlock(*calls[idx]))
		}
	}
	return &protocol.Response{Content: blocks, StopReason: finishReason, ReasoningContent: reasoning.String(), Usage: lastUsage}, nil
}
