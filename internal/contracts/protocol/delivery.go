package protocol

// DeliveryRef identifies a saved result within its owning resource.
// The transport resolves it using the viewer's current authorization.
type DeliveryRef struct {
	Kind       string `json:"kind"`
	ResourceID string `json:"resource_id"`
	ID         string `json:"id"`
}
