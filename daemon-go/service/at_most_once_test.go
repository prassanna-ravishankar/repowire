package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// A cross-machine frame read by its first socket, which then ends with a
// replacement already there, is not sent again: the send is a lost receipt
// (uncertain), never a second copy (#1369).
func TestAnAtMostOnceFrameThatMayHaveLandedIsNotReSent(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	first := connectAckPeer(t, tr, id, false) // takes the frame, never acks
	got := make(chan ackResult, 1)
	go func() {
		receipt, err := tr.SendAndWaitDeliveryAck(AtMostOnce(context.Background()), id, map[string]any{"type": "notify", "delivery_id": "d-once", "text": "hi"}, 3*time.Second)
		got <- ackResult{receipt, err}
	}()
	select {
	case <-first.frames:
	case <-time.After(3 * time.Second):
		t.Fatal("the first socket never got the frame")
	}
	second := connectAckPeer(t, tr, id, true) // replaces first, and would ack
	select {
	case r := <-got:
		if !errors.Is(r.err, ErrReceiptLost) || r.receipt != nil {
			t.Fatalf("receipt %v, err = %v; want a lost receipt", r.receipt, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the send never returned")
	}
	select {
	case f := <-second.frames:
		t.Fatalf("an at-most-once frame was sent again: %v", f)
	case <-time.After(300 * time.Millisecond):
	}
}

// A frame that never left (its socket was never ready, so nothing was
// written) still moves to the replacement: it cannot land twice.
func TestAnAtMostOnceFrameThatNeverLeftMovesToTheReplacement(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	first := connectAckPeerReady(t, tr, id, false, true) // never ready: nothing is written to it
	got := make(chan ackResult, 1)
	go func() {
		receipt, err := tr.SendAndWaitDeliveryAck(AtMostOnce(context.Background()), id, map[string]any{"type": "notify", "delivery_id": "d-moved", "text": "hi"}, 3*time.Second)
		got <- ackResult{receipt, err}
	}()
	time.Sleep(100 * time.Millisecond) // the send is waiting on first's handshake
	second := connectAckPeer(t, tr, id, true)
	select {
	case r := <-got:
		if r.err != nil || r.receipt["status"] != "accepted" {
			t.Fatalf("receipt %v, err = %v; want the replacement's receipt", r.receipt, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the send never returned")
	}
	select {
	case f := <-first.frames:
		t.Fatalf("the never-ready socket got a frame: %v", f)
	default:
	}
	if f := <-second.frames; f["delivery_id"] != "d-moved" {
		t.Fatalf("replacement frame = %v", f)
	}
}
