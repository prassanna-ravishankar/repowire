package hub

import (
	"context"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// recordingPlug owns one peer and records what reaches it.
type recordingPlug struct {
	peer proto.PeerID
	got  []proto.PeerID
}

func (p *recordingPlug) Owns(id proto.PeerID) bool { return id == p.peer }
func (p *recordingPlug) Send(_ context.Context, id proto.PeerID, _ any) error {
	p.got = append(p.got, id)
	return nil
}
func (p *recordingPlug) SendAndWaitDeliveryAck(_ context.Context, id proto.PeerID, _ any, _ time.Duration) (map[string]any, error) {
	p.got = append(p.got, id)
	return map[string]any{"status": "accepted"}, nil
}
func (p *recordingPlug) IsConnected(id proto.PeerID) bool             { return id == p.peer }
func (p *recordingPlug) GetAllSessions() []proto.PeerID               { return []proto.PeerID{p.peer} }
func (p *recordingPlug) ConnectionPaneID(proto.PeerID) (string, bool) { return "", false }
func (p *recordingPlug) Ping(context.Context, proto.PeerID, time.Duration) (map[string]any, error) {
	return nil, nil
}

// The hub's router sends through its delivery transport, so a plug added at
// wiring time carries its peer's deliveries.
func TestTheHubsRouterDeliversThroughPluggedTransports(t *testing.T) {
	s := newInboxStack(t)
	plug := &recordingPlug{peer: "repow-default-acp00001"}
	s.h.DeliveryTransport().Plug(plug)
	hook, err := s.h.Router().SendNotification(context.Background(), service.Sender{Name: "alpha"}, plug.peer, "agy", "agy", "hi", nil, "", service.MessageRef{}, "")
	if err != nil || hook["status"] != "accepted" || len(plug.got) != 1 {
		t.Fatalf("hook %v err %v plug saw %v", hook, err, plug.got)
	}
}
