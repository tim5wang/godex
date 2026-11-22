package protocol

// DeliveryRef identifies a saved result within its owning resource.
// The transport resolves it using the viewer's current authorization.
type DeliveryRef struct {
	Kind       string `json:"kind"`
	ResourceID string `json:"resource_id"`
	ID         string `json:"id"`
}

// ExecutionBudget projects the scheduler's existing limit and usage. Unit
// describes the measured quantity, for example milliseconds or iterations.
type ExecutionBudget struct {
	Unit  string `json:"unit"`
	Limit int64  `json:"limit,omitempty"`
	Used  int64  `json:"used"`
}
