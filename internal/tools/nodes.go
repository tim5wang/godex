// godex-feature: nodes
// 节点观测与远程执行：node_list / node_get 经 center 的 /api/control/nodes 读取已登记节点，
// 输出只经过 nodeSummary，不含 credential_hash / proxy_token_hash；node_exec 经 center 的
// relay 代理在远端节点执行一条 shell 命令，鉴权用当前 turn 的 relay grant（绝不使用全局
// 提权 token），且每次调用都要走交互式审批。
// 入口：nodes 工具 bundle（node_list、node_get、node_exec）
// 文档：docs/node-mesh-design.md、docs/node-center-bridge-design.md
package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/placement"
	"github.com/tim5wang/godex/internal/platform/tooling"
)

// nodeRelayGrantError marks a missing live center grant as opposed to a
// transport or registry failure: the model can only fix it by running in a
// relay-bound session, not by retrying with different arguments.
type nodeRelayGrantError struct{ err error }

func (e nodeRelayGrantError) Error() string { return e.err.Error() }

func (e nodeRelayGrantError) Unwrap() error { return e.err }

// nodeObservationMaxBytes bounds one center node read.
const nodeObservationMaxBytes = 1 << 20

// nodeSummary is the ONLY shape a node may take on its way to the model.
//
// noderegistry.NodeView carries CredentialHash and ProxyTokenHash, and the
// center's GET /control/nodes returns those fields. Decoding straight into
// NodeView and re-marshalling would publish both digests to the model, so the
// tools decode into this redacted DTO instead: unknown JSON fields are dropped
// at decode time, which means the hashes are never even materialized here.
//
// Fields are limited to identity and health facts a read-only observer needs.
// Endpoint / WorkspaceDir / GodexHome / Metadata / TenantID / OwnerUserID are
// deliberately absent: they describe topology and ownership rather than
// "does this node exist and is it online", and Metadata is free-form.
type nodeSummary struct {
	ID           string   `json:"id"`
	Name         string   `json:"name,omitempty"`
	Status       string   `json:"status"`
	RelayStatus  string   `json:"relay_status,omitempty"`
	Kind         string   `json:"kind,omitempty"`
	TrustLevel   string   `json:"trust_level,omitempty"`
	Version      string   `json:"version,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	Source       string   `json:"source,omitempty"`
	LastSeen     string   `json:"last_seen,omitempty"`
	RegisteredAt string   `json:"registered_at,omitempty"`
}

// nodeObservation is one configured center plus the HTTP client used to read it.
type nodeObservation struct {
	center string
	client *http.Client
	// configErr is non-nil when the center is missing or unusable, or the
	// configured value is not an acceptable base URL (no credentials, no
	// query/fragment, HTTPS or loopback HTTP).
	configErr error
}

func newNodeObservation(center string) nodeObservation {
	observation := nodeObservation{
		client: &http.Client{
			Timeout:       20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if strings.TrimSpace(center) == "" {
		observation.configErr = fmt.Errorf("未配置 center：control.center_url 为空")
		return observation
	}
	base, err := placement.SecureBaseURL(placement.CenterBase(center))
	if err != nil {
		observation.configErr = fmt.Errorf("control.center_url %w", err)
		return observation
	}
	observation.center = base
	return observation
}

// unconfiguredMessage is returned as ordinary tool text (not an error) so the
// model reads it as "this session has no control plane" instead of retrying.
func (n nodeObservation) unconfiguredMessage() string {
	return "未配置 center，无法读取已登记节点：" + n.configErr.Error() +
		"。node_list / node_get 需要 control.center_url 指向已认证的 center；本地节点自身的信息不从这里读取。"
}

// read issues one authenticated GET against the center's node surface and
// returns the raw body.
func (n nodeObservation) read(ctx context.Context, route string) ([]byte, error) {
	ctx, token, cleanup, err := placement.AuthorizeRelay(ctx, n.center)
	if err != nil {
		return nil, nodeRelayGrantError{err: err}
	}
	defer cleanup()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, n.center+"/api"+route, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := n.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("读取 center 节点数据失败：%w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, nodeObservationMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取 center 节点数据失败：%w", err)
	}
	if len(body) > nodeObservationMaxBytes {
		return nil, fmt.Errorf("center 节点数据超过 %d 字节上限", nodeObservationMaxBytes)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("center 节点数据返回 HTTP %d: %s", resp.StatusCode, truncateNodeBody(body))
	}
	return body, nil
}

func truncateNodeBody(body []byte) string {
	const limit = 512
	text := strings.TrimSpace(string(body))
	if len(text) > limit {
		return text[:limit] + "…"
	}
	return text
}

// relayGrantMessage explains a missing live relay grant as tool text: it is a
// session-state fact, not a node-registry answer the model can act on by
// retrying with different arguments.
func (n nodeObservation) relayGrantMessage(err error) string {
	return "当前会话没有到 center 的实时授权，无法读取节点：" + err.Error() +
		"。请从绑定了 center 的 relay 会话调用；这不代表 center 上没有节点。"
}

// nodeExecMaxStreamBytes caps how much of one remote exec SSE stream is read.
// Output retention is bounded separately by tooling.OutputCapture (64KiB preview
// plus a 64KiB tail), so the cap here only stops a runaway stream from being
// read forever.
const nodeExecMaxStreamBytes = 8 << 20

const (
	// defaultNodeExecTimeout bounds one remote command. The client used by
	// node_exec has no http.Client.Timeout on purpose: a remote command can run
	// longer than a node read, so the deadline comes from the context.
	defaultNodeExecTimeout = 120 * time.Second
	maxNodeExecTimeout     = 900 * time.Second
)

// nodeExecArgs is the model-facing argument set. command is ONE string: the
// local process never parses or splits it, so nothing is ever run through a
// local shell here.
type nodeExecArgs struct {
	ID             string `json:"id"`
	Command        string `json:"command"`
	WorkspaceDir   string `json:"workspace_dir,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

// nodeExecResult is the structured result of one remote execution.
//
// StreamsMerged is always true: the node-side exec route wires stdout and stderr
// into a single accumulator and streams cumulative snapshots of it, so this tool
// cannot report them separately without changing the existing route.
type nodeExecResult struct {
	NodeID         string `json:"node_id"`
	ExitCode       int    `json:"exit_code"`
	Output         string `json:"output"`
	OutputBytes    int64  `json:"output_bytes"`
	Truncated      bool   `json:"truncated"`
	StreamComplete bool   `json:"stream_complete"`
	StreamsMerged  bool   `json:"streams_merged"`
	SpillPath      string `json:"spill_path,omitempty"`
}

// validateNodeID rejects ids that could escape the single-node route. Ids come
// from the model, so path separators and traversal segments are refused before
// the value is escaped into the URL path.
func validateNodeID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("node id 不能为空")
	}
	if id == "." || id == ".." || strings.ContainsAny(id, "/\\%") || len(id) > 256 {
		return "", fmt.Errorf("node id %q 不是合法的节点标识", id)
	}
	return id, nil
}

// NewNodeListTool lists center-registered nodes as redacted summaries.
func NewNodeListTool(center string) Tool {
	observation := newNodeObservation(center)
	return NewTypedTool(ToolSpec{
		Name:             "node_list",
		Description:      "List nodes registered in the configured control center as redacted summaries (id, name, status, relay status, kind, trust level, capabilities, last seen). Read-only: no exec, no tunnels.",
		ParallelReadOnly: true,
		InputSchema: map[string]interface{}{
			"type":                 "object",
			"additionalProperties": false,
			"properties":           map[string]interface{}{},
		},
	}, func(ctx context.Context, args struct{}) (ToolResult, error) {
		_ = args
		if observation.configErr != nil {
			return ToolResult{Text: observation.unconfiguredMessage()}, nil
		}
		body, err := observation.read(ctx, "/control/nodes")
		if err != nil {
			var grant nodeRelayGrantError
			if errors.As(err, &grant) {
				return ToolResult{Text: observation.relayGrantMessage(err)}, nil
			}
			return ToolResult{}, err
		}
		var nodes []nodeSummary
		if err := json.Unmarshal(body, &nodes); err != nil {
			return ToolResult{}, fmt.Errorf("解析 center 节点列表失败：%w", err)
		}
		if nodes == nil {
			nodes = []nodeSummary{}
		}
		return ToolResult{Structured: map[string]interface{}{
			"status": "ok",
			"count":  len(nodes),
			"nodes":  nodes,
		}}, nil
	})
}

// execUnconfiguredMessage is node_exec's variant of unconfiguredMessage: the
// advice differs because a missing center blocks execution, not observation.
func (n nodeObservation) execUnconfiguredMessage() string {
	return "未配置 center，无法在远端节点执行命令：" + n.configErr.Error() +
		"。node_exec 需要 control.center_url 指向已认证的 center，并且当前会话要绑定了该 center 的 relay；本地 shell 请用 bash。"
}

// execRelayGrantMessage explains a missing live relay grant for node_exec.
func (n nodeObservation) execRelayGrantMessage(err error) string {
	return "当前会话没有到 center 的实时授权，无法在远端节点执行命令：" + err.Error() +
		"。请从绑定了 center 的 relay 会话调用；这不代表目标节点不可达，也不代表命令已经执行过。"
}

// exec runs ONE command string on one remote node and returns its bounded
// output. The command travels as a JSON string field to the node's exec route:
// it is never concatenated into a local shell invocation.
func (n nodeObservation) exec(ctx context.Context, nodeID string, args nodeExecArgs) (nodeExecResult, error) {
	payload, err := json.Marshal(map[string]string{
		"command":       args.Command,
		"workspace_dir": strings.TrimSpace(args.WorkspaceDir),
	})
	if err != nil {
		return nodeExecResult{}, err
	}
	timeout := defaultNodeExecTimeout
	if args.TimeoutSeconds > 0 {
		timeout = time.Duration(args.TimeoutSeconds) * time.Second
	}
	if timeout > maxNodeExecTimeout {
		timeout = maxNodeExecTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Relay grant of the current turn, never a process-wide admin token.
	ctx, token, cleanup, err := placement.AuthorizeRelay(ctx, n.center)
	if err != nil {
		return nodeExecResult{}, nodeRelayGrantError{err: err}
	}
	defer cleanup()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		n.center+"/api/control/nodes/"+url.PathEscape(nodeID)+"/proxy/v1/exec", bytes.NewReader(payload))
	if err != nil {
		return nodeExecResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := n.client.Do(req)
	if err != nil {
		return nodeExecResult{}, fmt.Errorf("远端执行请求失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nodeExecResult{}, fmt.Errorf("远端执行返回 HTTP %d: %s", resp.StatusCode, truncateNodeBody(body))
	}

	// The route streams cumulative snapshots ({output, final, exit_code}), so
	// only the delta since the previous snapshot is written, and the bytes are
	// bounded by OutputCapture exactly like local bash output.
	capture := tooling.NewOutputCapture(tooling.CommandOutputOptions{SpillPrefix: "node-exec-"})
	defer capture.Close()
	result := nodeExecResult{NodeID: nodeID, StreamsMerged: true}
	printed, read := 0, 0
	scanner := bufio.NewScanner(io.LimitReader(resp.Body, nodeExecMaxStreamBytes+1))
	scanner.Buffer(make([]byte, 0, 64<<10), nodeExecMaxStreamBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		read += len(line)
		if read > nodeExecMaxStreamBytes {
			break
		}
		var event struct {
			Output   string `json:"output"`
			Final    bool   `json:"final"`
			ExitCode int    `json:"exit_code"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
			continue
		}
		if len(event.Output) > printed {
			_, _ = capture.Write([]byte(event.Output[printed:]))
			printed = len(event.Output)
		}
		if event.Final {
			result.ExitCode = event.ExitCode
			result.StreamComplete = true
			break
		}
	}
	if err := scanner.Err(); err != nil && !result.StreamComplete {
		return nodeExecResult{}, fmt.Errorf("读取远端执行输出失败：%w", err)
	}
	captured := capture.Result()
	// ExitCode is reported separately, so ModelText must not append it to output.
	captured.ExitCode = 0
	result.Output = captured.ModelText()
	result.OutputBytes = captured.Bytes
	result.Truncated = captured.Truncated
	result.SpillPath = captured.FilePath
	return result, nil
}

// NewNodeExecTool runs one shell command on a remote registered node through
// the center's relay proxy. It is NOT read-only and NOT default-active: the
// nodes bundle must be enabled explicitly, and every call requires a fresh
// interactive approval.
func NewNodeExecTool(center string) Tool {
	observation := newNodeObservation(center)
	// A remote command may legitimately run longer than a node read, so the
	// 20s read client is replaced by one bounded only by the per-call deadline.
	observation.client = &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return NewTypedTool(ToolSpec{
		Name: "node_exec",
		Description: "Run ONE shell command string on a remote node registered in the configured control center " +
			"and return its exit_code, merged output, and truncation flag. The command runs on the REMOTE machine, " +
			"not in this workspace, and the request needs a live relay grant for the current turn. " +
			"The nodes bundle is opt-in (enable it with tool_exchange) and every call requires interactive approval: " +
			"there is no per-command or session-wide allow. Use bash for local commands.",
		InputSchema: map[string]interface{}{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]interface{}{
				"id": map[string]interface{}{
					"type":        "string",
					"description": "Target node id, as returned by node_list.",
				},
				"command": map[string]interface{}{
					"type":        "string",
					"description": "The whole command line to run on the remote node. It is passed through as one string; nothing is expanded locally.",
				},
				"workspace_dir": map[string]interface{}{
					"type":        "string",
					"description": "Optional working directory ON THE REMOTE NODE. Omit to use the node's own workspace.",
				},
				"timeout_seconds": map[string]interface{}{
					"type":        "integer",
					"description": "Optional timeout for this remote command in seconds (default 120, max 900).",
				},
			},
			"required": []string{"id", "command"},
		},
	}, func(ctx context.Context, args nodeExecArgs) (ToolResult, error) {
		id, err := validateNodeID(args.ID)
		if err != nil {
			return ToolResult{}, err
		}
		if strings.TrimSpace(args.Command) == "" {
			return ToolResult{}, fmt.Errorf("node_exec 需要非空 command")
		}
		if observation.configErr != nil {
			return ToolResult{Text: observation.execUnconfiguredMessage()}, nil
		}
		result, err := observation.exec(ctx, id, args)
		if err != nil {
			var grant nodeRelayGrantError
			if errors.As(err, &grant) {
				return ToolResult{Text: observation.execRelayGrantMessage(err)}, nil
			}
			return ToolResult{}, err
		}
		metadata := map[string]interface{}{
			"node_id":          result.NodeID,
			"exit_code":        result.ExitCode,
			"output_bytes":     result.OutputBytes,
			"output_truncated": result.Truncated,
		}
		toolResult := ToolResult{Structured: result, Metadata: metadata}
		if result.SpillPath != "" {
			toolResult.ArtifactPaths = []string{result.SpillPath}
			metadata["output_path"] = result.SpillPath
		}
		return toolResult, nil
	})
}

// NewNodeGetTool reads one node by id as a redacted summary.
func NewNodeGetTool(center string) Tool {
	observation := newNodeObservation(center)
	return NewTypedTool(ToolSpec{
		Name:             "node_get",
		Description:      "Read one node registered in the configured control center by id, as a redacted summary. Read-only: no exec, no tunnels.",
		ParallelReadOnly: true,
		InputSchema: map[string]interface{}{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]interface{}{
				"id": map[string]interface{}{
					"type":        "string",
					"description": "Registered node id, as returned by node_list.",
				},
			},
			"required": []string{"id"},
		},
	}, func(ctx context.Context, args map[string]string) (ToolResult, error) {
		if len(args) > 1 {
			return ToolResult{}, fmt.Errorf("node_get 只接受 id 参数")
		}
		id, err := validateNodeID(args["id"])
		if err != nil {
			return ToolResult{}, err
		}
		if observation.configErr != nil {
			return ToolResult{Text: observation.unconfiguredMessage()}, nil
		}
		body, err := observation.read(ctx, "/control/nodes/"+url.PathEscape(id))
		if err != nil {
			var grant nodeRelayGrantError
			if errors.As(err, &grant) {
				return ToolResult{Text: observation.relayGrantMessage(err)}, nil
			}
			return ToolResult{}, err
		}
		var node nodeSummary
		if err := json.Unmarshal(body, &node); err != nil {
			return ToolResult{}, fmt.Errorf("解析 center 节点数据失败：%w", err)
		}
		if strings.TrimSpace(node.ID) == "" {
			return ToolResult{}, fmt.Errorf("center 返回的节点数据缺少 id")
		}
		return ToolResult{Structured: node}, nil
	})
}
