package hub

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"

	"github.com/repowire/repowire/daemon-go/proto"
)

// blockReplays installs a gate that, once armed, makes every replay of the
// hub stop until release is closed, as a write to a blocked socket would,
// and counts those replays. Install it before any client connects, and arm
// it after settle.
func blockReplays(h *Hub) (arm func(), release chan struct{}, runs *atomic.Int32) {
	release, runs = make(chan struct{}), &atomic.Int32{}
	var armed atomic.Bool
	h.replayGateOverride = func(context.Context, proto.PeerID, string) bool {
		if armed.Load() {
			runs.Add(1)
			<-release
		}
		return false
	}
	return func() { armed.Store(true) }, release, runs
}

// A turn-ending report whose replay is stuck on a blocked socket waits only
// replayWait before the peer reads idle, and the peer's read loop goes on:
// a later frame on the same socket is applied while the replay still waits
// (#1010).
// settle returns once c's connect-time replay has run. Connect returns when
// the transport is ready, which can be before that replay is requested; the
// read loop starts after the request, so a frame it applies proves the
// request made, and the worker runs replays in order, so a run requested
// after it ends after the connect-time one. A busy report triggers no
// replay.
func settle(t *testing.T, s *inboxStack, c *wsClient) {
	t.Helper()
	if err := wsjson.Write(context.Background(), c.conn, map[string]any{"type": "status", "status": "busy", "turn_state": "working"}); err != nil {
		t.Fatal(err)
	}
	until(t, "the read loop runs", func() bool {
		p, _ := s.h.reg.GetPeer(c.id)
		return p.Status == proto.StatusBusy
	})
	<-s.h.requestReplay(c.id)
}

// The connect-time replay runs on the replay worker, so a connection whose
// replay is stuck on a blocked socket still reads its frames at once (#1095).
func TestABlockedConnectReplayNeverHoldsTheReadLoop(t *testing.T) {
	s := newMailStack(t)
	arm, release, runs := blockReplays(s.h)
	defer close(release)
	arm()
	oc := s.runtime(t, "oc-opencode", "opencode", "")
	until(t, "the connect-time replay starts", func() bool { return runs.Load() == 1 })
	if err := wsjson.Write(context.Background(), oc.conn, map[string]any{"type": "status", "status": "busy", "turn_state": "working"}); err != nil {
		t.Fatal(err)
	}
	until(t, "a frame is read while the connect-time replay is stuck", func() bool {
		p, _ := s.h.reg.GetPeer(oc.id)
		return p.Status == proto.StatusBusy
	})
}

func TestABlockedReplayNeverStallsTheReadLoop(t *testing.T) {
	s := newMailStack(t)
	s.h.replayWait = 100 * time.Millisecond
	ctx := context.Background()
	arm, release, _ := blockReplays(s.h)
	oc := s.runtime(t, "oc-opencode", "opencode", "")
	settle(t, s, oc)
	arm()
	defer close(release)

	if err := wsjson.Write(ctx, oc.conn, map[string]any{"type": "status", "status": "online", "turn_state": "idle"}); err != nil {
		t.Fatal(err)
	}
	until(t, "the idle report applies while its replay is stuck", func() bool {
		p, _ := s.h.reg.GetPeer(oc.id)
		return p.Status == proto.StatusOnline && p.TurnState == proto.TurnIdle
	})
	if err := wsjson.Write(ctx, oc.conn, map[string]any{"type": "status", "status": "busy", "turn_state": "working"}); err != nil {
		t.Fatal(err)
	}
	until(t, "a later frame is read while the replay is stuck", func() bool {
		p, _ := s.h.reg.GetPeer(oc.id)
		return p.Status == proto.StatusBusy
	})
}

// Replays requested while one runs coalesce into a single run after it, and
// each request's channel closes only after a run that began after it.
func TestReplayRequestsCoalesce(t *testing.T) {
	s := newMailStack(t)
	arm, release, runs := blockReplays(s.h)
	oc := s.runtime(t, "oc-opencode", "opencode", "")
	settle(t, s, oc)
	arm()

	first := s.h.requestReplay(oc.id)
	until(t, "the first replay starts", func() bool { return runs.Load() == 1 })
	var later []<-chan struct{}
	for range 5 {
		later = append(later, s.h.requestReplay(oc.id))
	}
	close(release)
	<-first
	for _, done := range later {
		<-done
	}
	if n := runs.Load(); n != 2 {
		t.Fatalf("replays = %d, want 2 (one running, one for the five requests made meanwhile)", n)
	}
}
