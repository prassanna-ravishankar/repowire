package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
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

// TestScheduledFireOfAnUnreadableFrameToAnOfflinePeerIsNotQueued: the size is
// checked before the offline fallback, so the fire fails visibly.
func TestScheduledFireOfAnUnreadableFrameToAnOfflinePeerIsNotQueued(t *testing.T) {
	target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOffline)
	from := peerWith("repow-default-aaaa", "alpha", "default", proto.StatusOnline)
	reg := &fakeRegistry{peers: []*proto.Peer{from, target}}
	f := &fakeTransport{ackErr: ErrNotConnected}
	q := &fakeQueue{}
	d := NewPeerDelivery(reg, newRouterWithFake(f), f, NewAskTracker(0), q)
	store := newFakeScheduleStore()
	sched, _ := store.CreateSchedule(context.Background(), state.ScheduleEnd{Name: "alpha"}, state.ScheduleEnd{Name: "beta"}, strings.Repeat("<", 3<<20), time.Now().Add(-time.Second), "notify", nil, nil)
	NewScheduler(store, d).fire(context.Background(), sched)
	// Nothing for beta was queued; what was queued is the scheduler's report
	// of the failure to the sender (offline here too), naming the reason.
	for _, row := range q.enqueued {
		if row.PeerID == string(target.PeerID) {
			t.Fatalf("the unreadable fire was queued for beta (%d bytes)", len(row.Text))
		}
	}
	if len(q.enqueued) != 1 || q.enqueued[0].PeerID != string(from.PeerID) || !strings.Contains(q.enqueued[0].Text, "a peer reads at most") {
		t.Fatalf("report to the sender = %+v", q.enqueued)
	}
}

// TestJobAskOfAnUnreadableFrameToABusyPeerFails: a busy recipient would defer
// the ask (and the job would record it delivered); the size check comes
// first, so the dispatch fails with frame_too_large and the ask is closed.
func TestJobAskOfAnUnreadableFrameToABusyPeerFails(t *testing.T) {
	target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusBusy)
	reg := &fakeRegistry{peers: []*proto.Peer{target}}
	f := &fakeTransport{ackFrame: map[string]any{"status": "accepted"}}
	asks := NewAskTracker(0)
	d := NewPeerDelivery(reg, newRouterWithFake(f), f, asks, nil)
	cid, err := d.OpenScheduledAsk(context.Background(), "jobs", "beta", strings.Repeat("<", 3<<20), nil, "pull")
	if askDeliveryFailure(err) != "frame_too_large" || cid != "" || f.lastFrame != nil {
		t.Fatalf("cid %q, err %v, frame sent %v", cid, err, f.lastFrame != nil)
	}
	if open := asks.OpenAsks(); len(open) != 0 {
		t.Fatalf("the ask stayed open: %v", open)
	}
}
