package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/placement"
)

// NewRemoteWorkspaceTool lists an explicitly exported directory on a configured
// tool node or retrieves a prior result by ID through the same relay.
func NewRemoteWorkspaceTool(center, node string) Tool {
	center, configErr := placement.SecureBaseURL(placement.CenterBase(center))
	client := &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return NewTypedTool(ToolSpec{
		Name:             "remote_workspace_list",
		Description:      "List names and types in the configured remote node's exported workspace directory. Use a receipt ID to check or replay an earlier read.",
		ParallelReadOnly: true,
		InputSchema: map[string]interface{}{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]interface{}{
				"receipt_id": map[string]interface{}{
					"type":        "string",
					"description": "Prior receipt UUID. Omit to start a read. If the connection is interrupted, look up the returned receipt ID before starting another read.",
				},
			},
		},
	}, func(ctx context.Context, args map[string]string) (ToolResult, error) {
		receiptID, lookup := args["receipt_id"]
		if len(args) > 1 || (len(args) == 1 && !lookup) {
			return ToolResult{}, fmt.Errorf("remote workspace accepts only receipt_id")
		}
		if configErr != nil {
			return ToolResult{}, fmt.Errorf("remote workspace center %w", configErr)
		}
		if node == "" || node == "." || node == ".." || strings.ContainsAny(node, "/\\%") {
			return ToolResult{}, fmt.Errorf("invalid remote workspace node ID")
		}
		ctx, token, cleanup, err := placement.AuthorizeRelay(ctx, center)
		if err != nil {
			return ToolResult{}, err
		}
		defer cleanup()

		method := http.MethodPost
		var id uuid.UUID
		if !lookup {
			id = uuid.New()
		} else {
			method = http.MethodGet
			id, err = uuid.Parse(receiptID)
			if err != nil || id == uuid.Nil {
				return ToolResult{}, fmt.Errorf("receipt_id must be a nonzero UUID")
			}
		}
		endpoint := center + "/api/control/nodes/" + url.PathEscape(node) + protocol.WorkspaceToolRoute
		req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
		if err != nil {
			return ToolResult{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(protocol.WorkspaceToolCallIDHeader, id.String())
		resp, err := client.Do(req)
		if err != nil {
			return ToolResult{}, fmt.Errorf("remote workspace response interrupted. Look up receipt_id %s: %w", id, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return ToolResult{}, fmt.Errorf("remote workspace relay returned HTTP %d for receipt_id %s", resp.StatusCode, id)
		}
		const maxReceiptBytes = 256 << 10
		var receipt protocol.WorkspaceToolReceipt
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxReceiptBytes+1))
		if err != nil || len(body) > maxReceiptBytes || json.Unmarshal(body, &receipt) != nil || receipt.ID != id.String() {
			return ToolResult{}, fmt.Errorf("remote workspace receipt unavailable. Look up receipt_id %s", id)
		}
		return ToolResult{Structured: receipt}, nil
	})
}
