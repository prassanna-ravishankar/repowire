package service

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// ownerPlug is a peer-owning transport that carries only the peers it names.
type ownerPlug struct {
	fakeTransport
	owns map[proto.PeerID]bool
}

func (p *ownerPlug) Owns(id proto.PeerID) bool { return p.owns[id] }

func (p *ownerPlug) Ping(context.Context, proto.PeerID, time.Duration) (map[string]any, error) {
	return map[string]any{"from": "plug"}, nil
}

func TestWithNoPlugsEveryCallGoesToTheWebSocket(t *testing.T) {
	ws := &fakeTransport{connected: map[proto.PeerID]bool{"a": true}, sessions: []proto.PeerID{"a"}, paneIDs: map[proto.PeerID]string{"a": "%1"}}
	rt := NewRoutedTransport(ws)
	if rt.For("a") != Transport(ws) || rt.For("zz") != Transport(ws) {
		t.Fatal("a peer went past the WebSocket transport")
	}
	if !rt.IsConnected("a") || rt.IsConnected("b") {
		t.Fatal("IsConnected")
	}
	if pane, ok := rt.ConnectionPaneID("a"); !ok || pane != "%1" {
		t.Fatalf("pane %q %v", pane, ok)
	}
	if got := rt.GetAllSessions(); !reflect.DeepEqual(got, []proto.PeerID{"a"}) {
		t.Fatalf("sessions %v", got)
	}
}

// A plugged peer's delivery reaches its plug through the real router, and
// every other peer's still reaches the WebSocket.
func TestAPluggedPeersDeliveryGoesToItsPlug(t *testing.T) {
	ws := &fakeTransport{sessions: []proto.PeerID{"ws-peer"}}
	plug := &ownerPlug{
		fakeTransport: fakeTransport{connected: map[proto.PeerID]bool{"acp-peer": true}, sessions: []proto.PeerID{"acp-peer"}, ackFrame: map[string]any{"status": "accepted"}},
		owns:          map[proto.PeerID]bool{"acp-peer": true},
	}
	rt := NewRoutedTransport(ws)
	rt.Plug(plug)
	router := NewMessageRouter(rt, nil)

	hook, err := router.SendNotification(context.Background(), Sender{Name: "alpha"}, "acp-peer", "agy", "agy", "hi", nil, "", MessageRef{}, "")
	if err != nil || hook["status"] != "accepted" || plug.lastTarget != "acp-peer" || ws.lastTarget != "" {
		t.Fatalf("plugged: hook %v err %v plug %q ws %q", hook, err, plug.lastTarget, ws.lastTarget)
	}
	if _, err := router.SendNotification(context.Background(), Sender{Name: "alpha"}, "ws-peer", "beta", "beta", "hi", nil, "", MessageRef{}, ""); err != nil || ws.lastTarget != "ws-peer" {
		t.Fatalf("websocket: err %v ws %q", err, ws.lastTarget)
	}
	ws.lastTarget, plug.lastTarget = "", ""
	if err := rt.Send(context.Background(), "acp-peer", map[string]any{}); err != nil || plug.lastTarget != "acp-peer" || ws.lastTarget != "" {
		t.Fatalf("Send: plug %q ws %q", plug.lastTarget, ws.lastTarget)
	}
	plug.paneIDs = map[proto.PeerID]string{"acp-peer": "none"}
	if pane, ok := rt.ConnectionPaneID("acp-peer"); !ok || pane != "none" {
		t.Fatalf("ConnectionPaneID %q %v", pane, ok)
	}
	if pong, _ := rt.Ping(context.Background(), "acp-peer", time.Second); pong["from"] != "plug" {
		t.Fatalf("Ping %v", pong)
	}
	if !rt.IsConnected("acp-peer") || rt.IsConnected("ws-peer") {
		t.Fatal("IsConnected must ask the owner")
	}
	if got := rt.GetAllSessions(); !reflect.DeepEqual(got, []proto.PeerID{"ws-peer", "acp-peer"}) {
		t.Fatalf("sessions %v", got)
	}
}
