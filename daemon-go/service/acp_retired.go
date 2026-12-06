package service

import (
	"context"
	"encoding/json"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// The ACP broker (experiments.acp_broker_client) is removed. These are the
// calls main.go still makes into it, kept as no-ops so this removal leaves
// main.go, a relay input, unchanged: changing it redeploys the relay. They go
// with the next change that touches main.go anyway (#999). The config key
// still loads and warns when set (config.LoadFile).

// EnableACP is a no-op: the ACP broker is removed.
func (t *WebSocketTransport) EnableACP(bool) {}

// CloseACP is a no-op: the ACP broker is removed.
func (t *WebSocketTransport) CloseACP() {}

// ACPPermissionHandler is the removed broker's permission callback.
type ACPPermissionHandler func(peerID proto.PeerID, params json.RawMessage) map[string]any

// NewACPPermissionHandler returns nil: the ACP broker is removed.
func NewACPPermissionHandler(*AskTracker, func(string, map[string]any)) ACPPermissionHandler {
	return nil
}

// SetACPPermissionHandler is a no-op: the ACP broker is removed.
func (t *WebSocketTransport) SetACPPermissionHandler(ACPPermissionHandler) {}

// ReconcileACPInflight recovers nothing: the ACP broker is removed, and no
// ACP ask is in flight to recover.
func ReconcileACPInflight(context.Context, *state.Store, float64, int) int { return 0 }
