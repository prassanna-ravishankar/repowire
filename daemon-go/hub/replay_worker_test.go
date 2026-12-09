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
// and counts those replays. Install it before any client connects.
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
func TestABlockedReplayNeverStallsTheReadLoop(t *testing.T) {
	s := newMailStack(t)
	s.h.replayWait = 100 * time.Millisecond
	ctx := context.Background()
	arm, release, _ := blockReplays(s.h)
	oc := s.runtime(t, "oc-opencode", "opencode", "")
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
