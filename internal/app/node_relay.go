package app

import (
	"context"
	"path/filepath"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/services/noderegistry"
	"github.com/tim5wang/godex/internal/services/relay"
	"github.com/tim5wang/godex/internal/version"
)

// NodeRelay groups local node registration with the center-side relay state.
type NodeRelay struct {
	Registry       *noderegistry.Registry
	SelfNode       noderegistry.NodeInput
	Hub            *relay.Hub
	EventStore     *relay.EventStore
	LocalHeartbeat *noderegistry.LocalHeartbeat
}

// NewNodeRelay registers the serving node and wires the hub's registry and
// observation hooks. ServeRuntime manages the hub and local heartbeat.
func NewNodeRelay(ctx context.Context, cfg *config.Config, addr string) (NodeRelay, error) {
	registry, err := noderegistry.New(
		filepath.Join(cfg.HomeDir, "control", "nodes.json"),
		time.Duration(cfg.Control.OfflineAfterSeconds)*time.Second,
	)
	if err != nil {
		return NodeRelay{}, err
	}
	if err := registry.SeedConfigured(ctx, noderegistry.ConfiguredNodes(cfg.Control.Nodes)); err != nil {
		return NodeRelay{}, err
	}
	// Per-node exec policies declared in config. Applied AFTER the nodes exist,
	// and only for nodes that actually DECLARE a value: an absent key means the
	// config says nothing about a node, so a policy the owner chose in the Nodes
	// panel survives a restart.
	if err := registry.SeedConfiguredExecApprovals(ctx, noderegistry.ConfiguredExecApprovals(cfg.Control.Nodes)); err != nil {
		return NodeRelay{}, err
	}
	selfNode, err := noderegistry.SelfNodeWithVersion(cfg, noderegistry.EndpointForAddr(addr), version.Current().Version)
	if err != nil {
		return NodeRelay{}, err
	}
	if _, err := registry.Register(ctx, selfNode); err != nil {
		return NodeRelay{}, err
	}
	// The serving node is reachable directly without a relay connection.
	_ = registry.SetRelayStatus(ctx, selfNode.ID, "connected")

	hub := relay.NewHub(func(nodeID, credential string) bool {
		node, err := registry.Get(context.Background(), nodeID)
		if err != nil {
			return false
		}
		return relay.ValidateCredential(credential, node.CredentialHash)
	})
	hub.SetStatusHook(func(nodeID string, online bool) {
		status := "disconnected"
		if online {
			status = "connected"
		}
		_ = registry.SetRelayStatus(context.Background(), nodeID, status)
	})
	// Pongs also keep relay-only nodes current in the registry.
	hub.SetActivityHook(func(nodeID string) {
		_ = registry.Touch(context.Background(), nodeID)
	})

	eventStore := relay.NewEventStore()
	eventStore.SetIncludeTitles(cfg.Relay.Observation.IncludeTitles)
	hub.SetEventSink(relay.StoreEvents(eventStore))

	return NodeRelay{
		Registry:       registry,
		SelfNode:       selfNode,
		Hub:            hub,
		EventStore:     eventStore,
		LocalHeartbeat: noderegistry.NewLocalHeartbeat(registry, selfNode, time.Duration(cfg.Control.HeartbeatSeconds)*time.Second),
	}, nil
}
