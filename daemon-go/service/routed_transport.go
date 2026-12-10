package service

import (
	"context"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// PeerTransport carries the peers it owns outright: a plug that runs their
// execution and delivers to it by its own protocol (an ACP session, say)
// rather than over the peer's WebSocket.
type PeerTransport interface {
	Transport
	// Owns reports whether this plug carries id.
	Owns(id proto.PeerID) bool
}

// RoutedTransport is the one place delivery learns that more than one
// transport exists. Each call goes to the plug that owns the peer, else to
// the WebSocket transport, so the router, PeerDelivery and the inbox stay
// transport-blind. With no plugs it is the WebSocket transport.
type RoutedTransport struct {
	ws    Transport
	plugs []PeerTransport
}

var _ Transport = (*RoutedTransport)(nil)

// NewRoutedTransport routes to plugs first, in order, then to ws.
func NewRoutedTransport(ws Transport, plugs ...PeerTransport) *RoutedTransport {
	return &RoutedTransport{ws: ws, plugs: plugs}
}

// Plug adds a peer-owning transport. Wiring time only, before the daemon
// serves.
func (t *RoutedTransport) Plug(p PeerTransport) { t.plugs = append(t.plugs, p) }

func (t *RoutedTransport) For(id proto.PeerID) Transport {
	for _, p := range t.plugs {
		if p.Owns(id) {
			return p
		}
	}
	return t.ws
}

func (t *RoutedTransport) Send(ctx context.Context, id proto.PeerID, v any) error {
	return t.For(id).Send(ctx, id, v)
}

func (t *RoutedTransport) SendAndWaitDeliveryAck(ctx context.Context, id proto.PeerID, v any, timeout time.Duration) (map[string]any, error) {
	return t.For(id).SendAndWaitDeliveryAck(ctx, id, v, timeout)
}

func (t *RoutedTransport) IsConnected(id proto.PeerID) bool { return t.For(id).IsConnected(id) }

func (t *RoutedTransport) ConnectionPaneID(id proto.PeerID) (string, bool) {
	return t.For(id).ConnectionPaneID(id)
}

func (t *RoutedTransport) Ping(ctx context.Context, id proto.PeerID, timeout time.Duration) (map[string]any, error) {
	return t.For(id).Ping(ctx, id, timeout)
}

// GetAllSessions lists every peer any transport carries.
func (t *RoutedTransport) GetAllSessions() []proto.PeerID {
	out := t.ws.GetAllSessions()
	for _, p := range t.plugs {
		out = append(out, p.GetAllSessions()...)
	}
	return out
}
