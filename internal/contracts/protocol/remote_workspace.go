package protocol

const (
	WorkspaceToolCallIDHeader = "X-Godex-Workspace-Tool-Call-ID"
	RelayedWorkspaceToolPath  = "/v1/relay/tools/workspace-list"
	WorkspaceToolRoute        = "/tools/workspace-list"

	WorkspaceToolMissing  = "missing"
	WorkspaceToolRunning  = "running"
	WorkspaceToolExpired  = "expired"
	WorkspaceToolComplete = "complete"
	WorkspaceToolFailed   = "failed"
)

// WorkspaceToolReceipt identifies one bounded read of a node's workspace export.
type WorkspaceToolReceipt struct {
	ID        string               `json:"receipt_id"`
	Attempt   int                  `json:"attempt"`
	Status    string               `json:"status"`
	Entries   []WorkspaceToolEntry `json:"entries,omitempty"`
	Truncated bool                 `json:"truncated,omitempty"`
}

type WorkspaceToolEntry struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}
