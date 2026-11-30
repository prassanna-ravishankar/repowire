package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// TestTransportRefusesAFrameNoPeerCouldRead: an oversized frame never reaches
// the socket, and the error says so rather than reporting the peer gone.
func TestTransportRefusesAFrameNoPeerCouldRead(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	p := connectAckPeer(t, tr, id, true)
	huge := map[string]any{"type": "notify", "delivery_id": "d-huge", "text": strings.Repeat("<", 3<<20)}
	_, err := tr.SendAndWaitDeliveryAck(context.Background(), id, huge, time.Second)
	var tooBig *proto.FrameTooLargeError
	if !errors.As(err, &tooBig) || errors.Is(err, ErrTransportUnavailable) || errors.Is(err, ErrNotConnected) {
		t.Fatalf("err = %v", err)
	}
	// The socket is untouched: the next frame goes through.
	if _, err := tr.SendAndWaitDeliveryAck(context.Background(), id, map[string]any{"type": "notify", "delivery_id": "d-ok", "text": "hi"}, time.Second); err != nil {
		t.Fatal(err)
	}
	if frame := p.next(t); frame["delivery_id"] != "d-ok" {
		t.Fatalf("first frame on the wire = %v", frame["delivery_id"])
	}
}

// TestNotifyOfAnUnreadableFrameFailsWithoutQueueing: a retry can never
// succeed, so the notify fails visibly (a schedule reports it) and the peer
// is not marked offline.
func TestNotifyOfAnUnreadableFrameFailsWithoutQueueing(t *testing.T) {
	target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline)
	reg := &fakeRegistry{peers: []*proto.Peer{target}}
	f := &fakeTransport{ackErr: &proto.FrameTooLargeError{Size: 20 << 20}}
	q := &fakeQueue{}
	d := NewPeerDelivery(reg, newRouterWithFake(f), f, nil, q)
	_, err := d.Notify(context.Background(), NotifyParams{FromPeer: "alpha", ToPeer: "beta", Text: "x"})
	var tooBig *proto.FrameTooLargeError
	if !errors.As(err, &tooBig) || len(q.enqueued) != 0 || len(reg.offlined) != 0 {
		t.Fatalf("err %v, queued %d, offlined %v", err, len(q.enqueued), reg.offlined)
	}
}

func TestAskDeliveryFailureNamesAnUnreadableFrame(t *testing.T) {
	if got := askDeliveryFailure(&proto.FrameTooLargeError{Size: 1}); got != "frame_too_large" {
		t.Fatalf("got %q", got)
	}
	if got := askDeliveryFailure(errors.New("down")); got != "ask_delivery_failed" {
		t.Fatalf("got %q", got)
	}
}
