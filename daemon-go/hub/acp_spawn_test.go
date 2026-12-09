package hub

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/internal/acptest"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

type acpStack struct {
	h     *Hub
	reg   *peer.Registry
	store *state.Store
	plug  *service.ACPPeers
	root  string
}

// newACPStack wires an ACP-capable daemon as main does: delivery on the
// hub's routed transport, the plug on spawn and delivery, and an antigravity
// spawn command that starts this test binary as the fake agent.
func newACPStack(t *testing.T) *acpStack {
	t.Helper()
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	dir := t.TempDir()
	store := statetest.NewStore(t, filepath.Join(dir, "state.db"))
	transport := service.NewWebSocketTransport()
	reg, err := peer.NewRegistry(context.Background(), memStore{}, deadLive{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHubWithTransport(reg, transport, "")
	asks := service.NewAskTracker(0)
	delivery := service.NewPeerDelivery(reg, h.Router(), h.DeliveryTransport(), asks, store)
	h.WithMessaging(delivery, store).WithAskLifecycle(asks, delivery, reg)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	svc := service.NewSpawnService(&fakeTmux{}, service.NewFileOwnership("test-host", (&fakeTmux{}).Probe),
		map[proto.AgentType]string{proto.AgentAntigravity: service.ShellQuote(exe)}, []string{root}).
		WithRuntimeConfig(nil, map[string]string{acptest.Env: "plain"})
	h.WithSpawn(svc, reg, asks, "test-host", proto.CircleBoundarySession)
	plug := service.NewACPPeers(reg, store, asks, h.BlockingQuestions(), h.RecordChatTurn, "/usr/bin/true")
	h.WithACPPeers(plug)
	// After the store's TempDir, so HOME's removal runs first and the
	// store's dir check sees only its own leftovers.
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(func() {
		plug.Close(context.Background())
		h.CloseBackground()
		delivery.Close()
		reg.Close()
		_ = store.Close()
	})
	return &acpStack{h: h, reg: reg, store: store, plug: plug, root: root}
}

func (s *acpStack) chatTurns(t *testing.T, peerID proto.PeerID, n int) []string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var turns []string
		for _, e := range s.reg.GetEvents() {
			if e["type"] != "chat_turn" {
				continue
			}
			if e["peer_id"] == string(peerID) {
				turns = append(turns, fmt.Sprint(e["role"], ": ", e["text"]))
			}
		}
		if len(turns) >= n {
			return turns
		}
		if time.Now().After(deadline) {
			t.Fatalf("chat turns %q, want %d", turns, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// An agy spawn runs no pane: the daemon starts the agent over ACP, the peer
// is on the mesh at once, and the opening message is its first prompt,
// delivered through the same notify path as any message.
func TestSpawningAgyRunsItOverACPAndDeliversTheOpeningMessage(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	backend, message := proto.AgentAntigravity, "write the tests"
	resp, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", Message: &message, FromPeer: "orchestrator"})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if !resp.OK || resp.PeerID == nil || resp.RegistrationState != "registered" || resp.SeedState != "delivered" || resp.TmuxSession != "" {
		t.Fatalf("spawn answered %+v", resp)
	}
	id := proto.PeerID(*resp.PeerID)
	turns := s.chatTurns(t, id, 2)
	if !strings.HasPrefix(turns[0], "user: ") || !strings.Contains(turns[0], message) || !strings.Contains(turns[0], "orchestrator") {
		t.Fatalf("first prompt %q, want the opening message from its sender", turns[0])
	}
	if !strings.HasPrefix(turns[1], "assistant: ") || !strings.Contains(turns[1], message) {
		t.Fatalf("reply %q", turns[1])
	}

	// No socket, yet reachable: repair leaves it on the mesh and the peer
	// view says it can be reached.
	s.reg.LazyRepair(ctx)
	p, ok := s.reg.GetPeer(id)
	if !ok || p.Status == proto.StatusOffline || p.PaneID != nil {
		t.Fatalf("after repair: %+v", p)
	}
	if info := s.h.peerToInfoWithHealth(ctx, p, nil); !info.WSConnected {
		t.Fatalf("peer view %+v: an ACP peer is reachable", info)
	}

	// Restart is pane-only and refuses before touching anything.
	_, result := s.h.prepareRestart(ctx, p, RestartPeerRequest{DryRun: true})
	if result.Failed == nil || result.Failed.Reason != "unsupported_backend" || !strings.Contains(result.Failed.Hint, "ACP") {
		t.Fatalf("restart plan %+v", result.Failed)
	}

	// Kill goes through the plug.
	kind, err := s.h.stopOwnedPeer(ctx, p)
	if err != nil || kind != "acp" {
		t.Fatalf("stop: %q, %v", kind, err)
	}
	if s.plug.Owns(p) || s.h.DeliveryTransport().IsConnected(id) {
		t.Fatal("a stopped ACP peer is still carried")
	}
}

// Without the plug an agy spawn fails loudly rather than open a pane.
func TestSpawningAgyWithoutACPFailsLoudly(t *testing.T) {
	s := newACPStack(t)
	s.h.acp = nil
	backend := proto.AgentAntigravity
	_, err := s.h.spawnPeer(context.Background(), SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev"})
	spawnErr, ok := err.(*service.SpawnError)
	if !ok || spawnErr.Status != 503 {
		t.Fatalf("spawn: %v", err)
	}
}

// An ACP spawn gets the checks a pane spawn gets.
func TestSpawningAgyOutsideTheAllowedPathsIsRefused(t *testing.T) {
	s := newACPStack(t)
	backend := proto.AgentAntigravity
	_, err := s.h.spawnPeer(context.Background(), SpawnRequest{Path: t.TempDir(), Backend: &backend, Circle: "dev"})
	spawnErr, ok := err.(*service.SpawnError)
	if !ok || spawnErr.Status != 403 {
		t.Fatalf("spawn: %v", err)
	}
	if peers := s.reg.GetAllPeers(); len(peers) != 0 {
		t.Fatalf("a refused spawn registered %v", peers)
	}
}

// A seed the transport could not take is reported, not called delivered: an
// ACP peer never connects a socket, so nothing would replay a queued one.
func TestAnAgySeedThatCouldNotBeDeliveredIsReported(t *testing.T) {
	s := newACPStack(t)
	// A plug the delivery path does not carry: the seed finds no transport.
	stray := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	t.Cleanup(func() { stray.Close(context.Background()) })
	s.h.acp = stray
	backend, message := proto.AgentAntigravity, "write the tests"
	resp, err := s.h.spawnPeer(context.Background(), SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", Message: &message})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if resp.SeedState != "undeliverable" || len(resp.Warnings) != 1 || !strings.Contains(resp.Warnings[0], "queued") {
		t.Fatalf("spawn answered %+v, want the seed reported undeliverable", resp)
	}
}
