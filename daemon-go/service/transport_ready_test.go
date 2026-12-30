package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
)

// handshake does what the hub does once a socket is in the transport: it
// writes the connected frame straight to the socket, then marks it ready.
func handshake(t *testing.T, tr *WebSocketTransport, id proto.PeerID, p *ackPeer) {
	t.Helper()
	if err := wsjson.Write(context.Background(), p.server, map[string]any{"type": "connected", "session_id": string(id)}); err != nil {
		t.Fatal(err)
	}
	tr.Ready(id, p.server)
}

// sendAsync sends v to id on its own goroutine, with no deadline of its own.
func sendAsync(tr *WebSocketTransport, id proto.PeerID, v any) chan error {
	out := make(chan error, 1)
	go func() { out <- tr.Send(context.Background(), id, v) }()
	return out
}

func noFrame(t *testing.T, p *ackPeer, why string) {
	t.Helper()
	select {
	case f := <-p.frames:
		t.Fatalf("%s: frame %v arrived", why, f)
	case <-time.After(150 * time.Millisecond):
	}
}

func done(t *testing.T, ch chan error, why string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(3 * time.Second):
		t.Fatalf("%s: still waiting", why)
		return nil
	}
}

// No frame reaches a socket ahead of its connected frame, whoever sends it:
// a notify, or a ping from the liveness sweep (a CI flake once read a ping
// where its connect answer belonged). Both go out once the handshake is done.
func TestNoFrameReachesASocketBeforeItsHandshake(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	p := connectAckPeerReady(t, tr, id, false, true)
	sent := sendAsync(tr, id, map[string]any{"type": "notify", "text": "hello"})
	pinged := make(chan error, 1)
	go func() {
		_, err := tr.Ping(context.Background(), id, 200*time.Millisecond)
		pinged <- err
	}()
	noFrame(t, p, "before the handshake")
	handshake(t, tr, id, p)
	if f := p.next(t); f["type"] != "connected" {
		t.Fatalf("the first frame is %v, want connected", f)
	}
	got := map[any]bool{}
	for range 2 {
		got[p.next(t)["type"]] = true
	}
	if !got["notify"] || !got["ping"] {
		t.Fatalf("after the handshake: %v, want the notify and the ping", got)
	}
	if err := done(t, sent, "send"); err != nil {
		t.Fatalf("send: %v", err)
	}
	<-pinged // no pong from this client: the ping's own timeout ends it
}

// A send waiting for one socket's handshake holds no lock: other sockets
// connect, become ready and take frames, and its own socket can be replaced,
// all while it waits.
func TestASendWaitingForAHandshakeHoldsUpNothingElse(t *testing.T) {
	tr := NewWebSocketTransport()
	a, b := proto.PeerID("peer-a"), proto.PeerID("peer-b")
	pa := connectAckPeerReady(t, tr, a, false, true)
	waiting := sendAsync(tr, a, map[string]any{"type": "notify", "text": "for a"})
	noFrame(t, pa, "a before its handshake")

	pb := connectAckPeerReady(t, tr, b, false, true) // Connect while a send waits
	handshake(t, tr, b, pb)                          // Ready while a send waits
	if f := pb.next(t); f["type"] != "connected" {
		t.Fatalf("b's first frame %v", f)
	}
	if err := done(t, sendAsync(tr, b, map[string]any{"type": "notify", "text": "for b"}), "send to b"); err != nil {
		t.Fatalf("send to b: %v", err)
	}
	if f := pb.next(t); f["text"] != "for b" {
		t.Fatalf("b got %v", f)
	}

	// a's socket is replaced before its handshake: the waiting send was that
	// socket's, so it fails rather than jump to the new one.
	fresh := connectAckPeerReady(t, tr, a, false, true)
	if err := done(t, waiting, "the send to a's replaced socket"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("send to a replaced, never-ready socket = %v, want ErrNotConnected", err)
	}
	handshake(t, tr, a, fresh)
	if f := fresh.next(t); f["type"] != "connected" {
		t.Fatalf("the replacement's first frame %v", f)
	}
}

// A socket that ends before its handshake fails the sends waiting on it, even
// a send with no deadline: the wait ends with the socket.
func TestASocketThatEndsBeforeItsHandshakeFailsItsWaitingSends(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	p := connectAckPeerReady(t, tr, id, false, true)
	waiting := sendAsync(tr, id, map[string]any{"type": "notify", "text": "hello"})
	noFrame(t, p, "before the handshake")
	if !tr.Disconnect(context.Background(), id, p.server) {
		t.Fatal("disconnect")
	}
	if err := done(t, waiting, "a send to an ended socket"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("send = %v, want ErrNotConnected", err)
	}
}
