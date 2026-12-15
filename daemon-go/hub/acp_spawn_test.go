package hub

import (
	"context"
	"errors"
	"fmt"
	"github.com/repowire/repowire/daemon-go/config"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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
	exe   string
	// commands is the spawn service's daemon.spawn.commands; a test edits
	// it between steps as a user edits the config.
	commands map[proto.AgentType]string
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
	h.store = store // as WithReadDeps threads it in main
	asks := service.NewAskTracker(0)
	messages := service.NewMessages(store) // as main: deliveries carry a message_id
	delivery := service.NewPeerDelivery(reg, h.Router(), h.DeliveryTransport(), asks, store).WithMessages(messages)
	h.WithMessaging(delivery, store).WithAskLifecycle(asks, delivery, reg)
	h.WithMessages(messages)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	commands := map[proto.AgentType]string{proto.AgentAntigravity: service.ShellQuote(exe)}
	svc := service.NewSpawnService(&fakeTmux{}, service.NewFileOwnership("test-host", (&fakeTmux{}).Probe),
		commands, []string{root}).
		WithRuntimeConfig(map[proto.AgentType]map[string][]string{proto.AgentAntigravity: {"fast": {"--fast"}}}, map[string]string{acptest.Env: "plain"})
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
	return &acpStack{h: h, reg: reg, store: store, plug: plug, root: root, exe: service.ShellQuote(exe), commands: commands}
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
	if !resp.OK || resp.PeerID == nil || resp.RegistrationState != "registered" || resp.SeedState != "queued" || resp.TmuxSession != "" {
		t.Fatalf("spawn answered %+v", resp)
	}
	id := proto.PeerID(*resp.PeerID)
	// Accepted into its inbox, the task is its description, as a delivered
	// seed's is (#1433 review).
	if p, _ := s.reg.GetPeer(id); p == nil || p.Description != taskLine(message) {
		t.Fatalf("description %+v, want the task", p)
	}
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

// A seed the live transport could not take still lands in the peer's
// inbox, its queue, which its worker reads (#1433): reported queued, never
// delivered, and waiting there.
func TestAnAgySeedTheTransportMissedWaitsInItsInbox(t *testing.T) {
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
	if resp.SeedState != "queued" || len(resp.Warnings) != 0 {
		t.Fatalf("spawn answered %+v, want the seed reported queued", resp)
	}
	rows, _ := s.store.ListDeliveries(context.Background(), string(*resp.PeerID), 5, time.Time{})
	if len(rows) != 1 || rows[0].Text != message {
		t.Fatalf("inbox %+v, want the seed waiting", rows)
	}
}

func (s *acpStack) spawnAgy(t *testing.T) proto.PeerID {
	t.Helper()
	backend := proto.AgentAntigravity
	resp, err := s.h.spawnPeer(context.Background(), SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev"})
	if err != nil || resp.PeerID == nil {
		t.Fatalf("spawn: %+v %v", resp, err)
	}
	return proto.PeerID(*resp.PeerID)
}

func (s *acpStack) prompt(t *testing.T, id proto.PeerID, text string) {
	t.Helper()
	res, err := s.h.ask.delivery.Notify(context.Background(), service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: text, BypassCircle: true})
	// Accepted into the agent's inbox: queued, not yet delivered (#1433).
	if err != nil || res.Status != "queued" || res.DeliveryState != "queued" || res.Reason != "transport_queued" {
		t.Fatalf("notify %s: %+v %v", id, res, err)
	}
}

// Restart takes the session back in a new agent under the same peer_id: the
// conversation goes on, and the peer is on the mesh before restart answers.
func TestRestartingAnAgyPeerLoadsItsSessionInANewAgent(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.prompt(t, id, "PELICAN-7319")
	s.chatTurns(t, id, 2)
	before, _ := s.reg.GetPeer(id)
	oldPID := *before.AgentPID

	dry, err := s.h.restartPeer(ctx, string(before.DisplayName), RestartPeerRequest{DryRun: true})
	if err != nil || dry.Outcome != restartOutcomePlanned || dry.ResumeMode != "resumed" || dry.RuntimeSessionID == "" {
		t.Fatalf("dry run %+v %v", dry, err)
	}
	result, err := s.h.restartPeer(ctx, string(before.DisplayName), RestartPeerRequest{})
	if err != nil || result.Outcome != restartOutcomeRestarted || result.NewPeerID != string(id) || result.Failed != nil {
		t.Fatalf("restart %+v %v", result, err)
	}
	after, ok := s.reg.GetPeer(id)
	if !ok || after.Status == proto.StatusOffline || after.AgentPID == nil || *after.AgentPID == oldPID || runtimeSessionIDFromMetadata(after.Metadata) == nil || *runtimeSessionIDFromMetadata(after.Metadata) != dry.RuntimeSessionID {
		t.Fatalf("after restart %+v: online, a new pid, the same session", after)
	}
	if last, _ := s.h.lastRestart(string(after.DisplayName), nil); last == nil || last.RestartID != result.RestartID {
		t.Fatalf("last restart %+v", last)
	}
	s.prompt(t, id, "recall")
	if turns := s.chatTurns(t, id, 4); !strings.Contains(turns[3], "PELICAN-7319") {
		t.Fatalf("turns %q: the restarted agent remembers", turns)
	}
}

// A daemon restart takes an agy peer back under its peer_id, loads its
// session, and hands it the mail queued while it was down.
func TestADaemonRestartTakesAgyPeersBackWithTheirMail(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.prompt(t, id, "PELICAN-7319")
	s.chatTurns(t, id, 2)
	s.plug.Close(ctx) // the daemon stops
	if p, _ := s.reg.GetPeer(id); p.Status != proto.StatusOffline {
		t.Fatalf("after shutdown: %s", p.Status)
	}
	queued, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "while you were away", BypassCircle: true})
	if err != nil || queued.DeliveryState != "queued" {
		t.Fatalf("notify to a stopped agy peer: %+v %v", queued, err)
	}

	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	s.h.WithACPPeers(next)
	t.Cleanup(func() { next.Close(context.Background()) })
	s.h.AdoptACPPeers(ctx)
	p, ok := s.reg.GetPeer(id)
	if !ok || p.Status == proto.StatusOffline || !next.Owns(p) {
		t.Fatalf("after adoption %+v: back on the mesh, run by the new daemon", p)
	}
	turns := s.chatTurns(t, id, 4)
	if !strings.Contains(turns[2], "while you were away") {
		t.Fatalf("turns %q: the queued mail is its next prompt", turns)
	}
	if left, _ := s.store.ListDeliveries(ctx, string(id), 10, time.Time{}); len(left) != 0 {
		t.Fatalf("queue %v after replay, want empty", left)
	}
	s.prompt(t, id, "recall")
	if turns := s.chatTurns(t, id, 6); !strings.Contains(turns[5], "PELICAN-7319") {
		t.Fatalf("turns %q: the loaded session remembers", turns)
	}
	adopted := false
	for _, e := range s.reg.GetEvents() {
		adopted = adopted || (e["type"] == "acp_peer_adopted" && e["peer_id"] == string(id))
	}
	if !adopted {
		t.Fatal("no acp_peer_adopted event")
	}
}

// A session whose path today's spawn config refuses (here, it is gone) is
// not taken back: it is marked lost and journaled, and nothing starts.
func TestAnAgySessionTodaysSpawnConfigRefusesIsNotTakenBack(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.plug.Close(ctx)
	adoptable, _ := s.plug.Adoptable(ctx, "test-host")
	if len(adoptable) != 1 {
		t.Fatalf("adoptable %v", adoptable)
	}
	if err := os.RemoveAll(s.root); err != nil { // the project is gone
		t.Fatal(err)
	}
	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	s.h.WithACPPeers(next)
	t.Cleanup(func() { next.Close(context.Background()) })
	if _, err := s.h.adoptACP(ctx, adoptable[0]); err == nil {
		t.Fatal("adopted a session whose path is gone")
	}
	if p, _ := s.reg.GetPeer(id); p.Status != proto.StatusOffline || next.Owns(p) {
		t.Fatalf("peer %+v started", p)
	}
	if again, _ := next.Adoptable(ctx, "test-host"); len(again) != 0 {
		t.Fatalf("adoptable %v after a refusal, want none", again)
	}
	failed := false
	for _, e := range s.reg.GetEvents() {
		failed = failed || (e["type"] == "acp_adopt_failed" && e["peer_id"] == string(id))
	}
	if !failed {
		t.Fatal("no acp_adopt_failed event")
	}
}

// A session started under the bypass template is not taken back, nor
// restarted, once the user has configured plain agy: the older, broader
// command never runs again. It is marked lost and journaled.
func TestAnAgySessionUnderAnOlderCommandIsNotTakenBack(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	s.commands[proto.AgentAntigravity] = s.exe + " --dangerously-skip-permissions"
	id := s.spawnAgy(t)
	s.commands[proto.AgentAntigravity] = s.exe // the user switched to plain agy

	p, _ := s.reg.GetPeer(id)
	result, err := s.h.restartPeer(ctx, string(p.DisplayName), RestartPeerRequest{})
	if err != nil || result.Failed == nil || result.Failed.Reason != "spawn_command_changed" {
		t.Fatalf("restart %+v %v: refused before anything stops", result, err)
	}
	if !s.plug.Owns(p) {
		t.Fatal("a refused restart stopped the peer")
	}

	s.plug.Close(ctx)
	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	s.h.WithACPPeers(next)
	t.Cleanup(func() { next.Close(context.Background()) })
	s.h.AdoptACPPeers(ctx)
	if p, _ := s.reg.GetPeer(id); p.Status != proto.StatusOffline || next.Owns(p) {
		t.Fatalf("peer %+v was taken back under the older command", p)
	}
	bindings, _ := s.store.ListBindingsByPeer(ctx, string(id))
	if len(bindings) != 1 || bindings[0].Status != state.BindingLost || bindings[0].Metadata["ended"] != "spawn_command_changed" {
		t.Fatalf("bindings %+v, want one lost with spawn_command_changed", bindings)
	}
	journaled := false
	for _, e := range s.reg.GetEvents() {
		detail, _ := e["detail"].(string)
		journaled = journaled || (e["type"] == "acp_adopt_failed" && e["peer_id"] == string(id) && strings.Contains(detail, "spawn_command_changed"))
	}
	if !journaled {
		t.Fatal("no acp_adopt_failed naming spawn_command_changed")
	}
}

// The same command under today's config is taken back.
func TestAnAgySessionUnderTodaysCommandIsTakenBack(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	s.commands[proto.AgentAntigravity] = s.exe + " --dangerously-skip-permissions"
	id := s.spawnAgy(t)
	s.plug.Close(ctx)
	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	s.h.WithACPPeers(next)
	t.Cleanup(func() { next.Close(context.Background()) })
	s.h.AdoptACPPeers(ctx)
	if p, _ := s.reg.GetPeer(id); !next.Owns(p) {
		t.Fatalf("peer %+v not taken back", p)
	}
}

// A session spawned with a profile is taken back while the profile still
// resolves to the command it ran.
func TestAnAgySessionWithAProfileIsTakenBack(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	backend, profile := proto.AgentAntigravity, "fast"
	resp, err := s.h.spawnPeer(ctx, SpawnRequest{Path: s.root, Backend: &backend, Circle: "dev", Profile: &profile})
	if err != nil || resp.PeerID == nil {
		t.Fatalf("spawn: %+v %v", resp, err)
	}
	id := proto.PeerID(*resp.PeerID)
	if spec, _, _ := s.plug.Spec(id); !strings.HasSuffix(spec.Command, " --fast") || spec.Profile != "fast" {
		t.Fatalf("spec %+v", spec)
	}
	s.plug.Close(ctx)
	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	s.h.WithACPPeers(next)
	t.Cleanup(func() { next.Close(context.Background()) })
	s.h.AdoptACPPeers(ctx)
	if p, _ := s.reg.GetPeer(id); !next.Owns(p) {
		t.Fatalf("profiled peer %+v not taken back", p)
	}
}

// An agy peer's inbox is its durable queue, one order for everything
// (#1433). A stop leaves every row for the next process, in order; mail
// queued while it was away joins behind them; an ask settled while it
// waited is dropped when its turn comes, never raised; and a restart's
// opening message runs after the backlog.
func TestAgyInboxKeepsOneOrderAcrossStopsAndRestarts(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	send := func(frame map[string]any) {
		t.Helper()
		if ack, err := s.plug.Transport().SendAndWaitDeliveryAck(ctx, id, frame, time.Second); err != nil || ack["detail"] != "queued in the agent's inbox" {
			t.Fatalf("send %v: %v %v", frame, ack, err)
		}
	}
	send(map[string]any{"type": "notify", "from_peer": "orchestrator", "text": "hang"}) // holds the worker
	inbox := func() []string {
		rows, _ := s.store.ListDeliveries(ctx, string(id), 20, time.Time{})
		var texts []string
		for _, r := range rows {
			texts = append(texts, r.Text)
		}
		return texts
	}
	eventually(t, func() bool { return len(inbox()) == 0 })
	send(map[string]any{"type": "notify", "from_peer": "orchestrator", "text": "first"})
	cid, err := s.h.ask.asks.Register(ctx, service.RegisterAskParams{FromPeerName: "orchestrator", ToPeerID: id, Text: "settled"})
	if err != nil {
		t.Fatal(err)
	}
	send(map[string]any{"type": "ask", "from_peer": "orchestrator", "text": "settled", "correlation_id": cid})
	send(map[string]any{"type": "notify", "from_peer": "orchestrator", "text": "second"})
	if _, ok := s.h.ask.asks.Close(ctx, cid, "cancelled"); !ok {
		t.Fatal("close the ask")
	}

	s.plug.Close(ctx) // the daemon stops mid-turn
	if got := inbox(); strings.Join(got, ",") != "first,settled,second" {
		t.Fatalf("inbox after the stop %q, want every row kept in order", got)
	}
	if res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "while away", BypassCircle: true}); err != nil || res.DeliveryState != "queued" {
		t.Fatalf("notify while away: %+v %v", res, err)
	}
	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	s.h.WithACPPeers(next)
	t.Cleanup(func() { next.Close(context.Background()) })
	s.h.AdoptACPPeers(ctx)
	turns := s.userTurns(t, id, 4)
	for i, want := range []string{"hang", "first", "second", "while away"} {
		if !strings.Contains(turns[i], want) || strings.Contains(turns[i], "settled") {
			t.Fatalf("prompts %q: want hang, first, second, while away, and never the settled ask", turns)
		}
	}

	// A restart's opening message joins behind the backlog.
	s.plug = next
	s.prompt(t, id, "hang")
	eventually(t, func() bool { return len(inbox()) == 0 })
	send(map[string]any{"type": "notify", "from_peer": "orchestrator", "text": "backlog"})
	p, _ := s.reg.GetPeer(id)
	opening := "opening"
	if res := s.h.restartACP(ctx, p, RestartPeerRequest{Message: &opening}); res.Outcome != restartOutcomeRestarted {
		t.Fatalf("restart: %+v", res)
	}
	turns = s.userTurns(t, id, 7)
	if !strings.Contains(turns[5], "backlog") || !strings.Contains(turns[6], "opening") {
		t.Fatalf("prompts %q: the backlog, then the opening message", turns)
	}
}

// userTurns is the prompts a peer's chat recorded, once there are n.
func (s *acpStack) userTurns(t *testing.T, id proto.PeerID, n int) []string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var turns []string
		for _, e := range s.reg.GetEvents() {
			if e["type"] == "chat_turn" && e["peer_id"] == string(id) && e["role"] == "user" {
				turns = append(turns, fmt.Sprint(e["text"]))
			}
		}
		if len(turns) >= n {
			return turns
		}
		if time.Now().After(deadline) {
			t.Fatalf("prompts %q, want %d", turns, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A row whose peer can no longer take input when its turn comes is never
// taken: the gate runs before the take, as before a replay, and drops the
// rows itself, so none reads as handed over (#1433 review).
func TestAgyInboxGatesAddressabilityBeforeTheTake(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.prompt(t, id, "hang")
	eventually(t, func() bool { rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{}); return len(rows) == 0 })
	s.prompt(t, id, "late")
	rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{})
	if len(rows) != 1 {
		t.Fatalf("inbox %+v", rows)
	}
	late := rows[0].DeliveryID
	var gated atomic.Bool
	s.h.replayGateOverride = func(ctx context.Context, id proto.PeerID, _ string) bool {
		_, _ = s.store.DeleteDeliveriesForPeer(ctx, string(id)) // as dropQueuedIfNotAddressable
		gated.Store(true)
		return true
	}
	p, _ := s.reg.GetPeer(id)
	if res := s.h.restartACP(ctx, p, RestartPeerRequest{}); res.Outcome != restartOutcomeRestarted {
		t.Fatalf("restart: %+v", res)
	}
	eventually(t, gated.Load)
	time.Sleep(200 * time.Millisecond)
	for _, turn := range s.userTurns(t, id, 1) {
		if strings.Contains(turn, "late") {
			t.Fatalf("a row for a peer that cannot take input ran: %q", turn)
		}
	}
	stages, _ := s.store.StagesFor(ctx, late)
	for _, st := range stages {
		if st.Stage == "dequeued" || st.Stage == "thread_input_accepted" {
			t.Fatalf("a gated row read as taken: %+v", stages)
		}
	}
}

// A message to an agy peer in pull mode arrives as a nudge, and stays
// unread until fetched: the inbox's handoff does not mark it read (#1433
// review).
func TestAgyPullNudgeLeavesItsMessageUnread(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	if _, err := s.h.setMessageDelivery(ctx, string(id), "pull"); err != nil {
		t.Fatal(err)
	}
	res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "the body", BypassCircle: true})
	if err != nil || res.MessageID == "" {
		t.Fatalf("notify: %+v %v", res, err)
	}
	turns := s.userTurns(t, id, 1)
	if !strings.Contains(turns[0], "read(") {
		t.Fatalf("pull mode prompt %q, want the nudge", turns[0])
	}
	time.Sleep(100 * time.Millisecond) // past the handoff
	if msg, err := s.store.PeerMessage(ctx, res.MessageID); err != nil || msg == nil || msg.ReadAt != "" {
		t.Fatalf("message after the nudge ran: %+v %v, want unread", msg, err)
	}
}

// An agy peer that is not running keeps its inbox's policy: a setting that
// disables queueing means the inbox default, the cap refuses rather than
// drops, and a row queued while it starts wakes it (#1433 review).
func TestAgyInboxPolicyHoldsWhileItIsDown(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.plug.Close(ctx) // down
	var woken []proto.PeerID
	s.h.ask.delivery.WithQueueConfig(0, 2).WithQueuedHook(func(id proto.PeerID) { woken = append(woken, id) })
	for _, text := range []string{"one", "two"} {
		if res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: text, BypassCircle: true}); err != nil || res.DeliveryState != "queued" {
			t.Fatalf("notify %s while down: %+v %v", text, res, err)
		}
	}
	_, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "three", BypassCircle: true})
	var refused *service.DeliveryInjectionError
	if !errors.As(err, &refused) || refused.Detail != "the agent's inbox is full" {
		t.Fatalf("past the cap: %v", err)
	}
	rows, _ := s.store.ListDeliveries(ctx, string(id), 10, time.Time{})
	// Each send wakes the worker, the refused one too (a stalled worker
	// resumes on it).
	if len(rows) != 2 || rows[0].Text != "one" || len(woken) != 3 || woken[0] != id {
		t.Fatalf("inbox %+v woken %v, want one and two kept and every send's wake", rows, woken)
	}
}

// A full push to an agy peer is queued in its inbox, not delivered: its
// message stays unread until its prompt is handed over, then reads
// (#1433 review).
func TestAgyPushIsReadOnlyWhenHandedOver(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.prompt(t, id, "hang")
	eventually(t, func() bool { rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{}); return len(rows) == 0 })
	res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "the body", BypassCircle: true})
	if err != nil || !res.Queued() || res.MessageID == "" {
		t.Fatalf("notify: %+v %v", res, err)
	}
	if msg, _ := s.store.PeerMessage(ctx, res.MessageID); msg == nil || msg.ReadAt != "" {
		t.Fatalf("queued behind a turn, read already: %+v", msg)
	}
	// A broadcast too: sent, and queued behind the same turn.
	if sent, failed := s.h.ask.delivery.Broadcast(ctx, "orchestrator", "to all", nil, true); len(sent) != 1 || len(failed) != 0 {
		t.Fatalf("broadcast: %v %v", sent, failed)
	}
	unread := func() int {
		msgs, _ := s.store.ListPeerMessages(ctx, state.PeerMessageFilter{PeerID: string(id), UnreadOnly: true, Limit: 10})
		return len(msgs)
	}
	if n := unread(); n != 2 {
		t.Fatalf("%d unread, want the notify and the broadcast both waiting", n)
	}
	p, _ := s.reg.GetPeer(id)
	if r := s.h.restartACP(ctx, p, RestartPeerRequest{}); r.Outcome != restartOutcomeRestarted {
		t.Fatalf("restart: %+v", r)
	}
	eventually(t, func() bool { return unread() == 0 })
}

// An agy peer's queue is its inbox, read only by its worker: a Stop-hook or
// CLI drain takes nothing from it, and an ask queued behind a turn answers
// deferred, not yet delivered (#1433 review).
func TestAgyInboxHasOneReaderAndQueuedAsksAreDeferred(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.prompt(t, id, "hang")
	eventually(t, func() bool { rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{}); return len(rows) == 0 })
	res, err := s.h.ask.delivery.DeliverAsk(ctx, service.DeliverAskParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "which port?", CorrelationID: "ask-deferred-1", BypassCircle: true})
	if err != nil || res.Transport != "deferred" {
		t.Fatalf("ask behind a turn: %+v %v, want deferred", res, err)
	}
	drained, err := s.h.drainReadable(ctx, id, 10)
	if err != nil || len(drained) != 0 {
		t.Fatalf("drain took %+v %v from an agy inbox", drained, err)
	}
	if rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{}); len(rows) != 1 {
		t.Fatalf("inbox %+v, want the ask still waiting", rows)
	}
}

// The human's notify to an idle agy peer is its conversation's sent item,
// read once agy takes it, however soon the inbox hands it over after the
// send (#1433 review).
func TestAHumansNotifyToAgyReadsWhenHandedOver(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	inbox := service.NewInbox(s.store, s.reg, s.h.DeliveryTransport(), s.h.ask.asks, config.HumanConfig{})
	humanID, humanName, err := service.RegisterHumanPeer(ctx, s.reg, "prass", "m")
	if err != nil {
		t.Fatal(err)
	}
	inbox.SetHuman(humanID, humanName)
	s.h.ask.delivery.WithInbox(inbox)
	s.h.WithInbox(inbox)
	s.h.registerConversationRoutes(http.NewServeMux()) // the read receipt hook, as main wires it
	id := s.spawnAgy(t)
	for i := 0; i < 5; i++ {
		res, err := s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "prass", ToPeer: string(id), Text: fmt.Sprintf("note %d", i), BypassCircle: true})
		if err != nil || !res.Queued() {
			t.Fatalf("notify: %+v %v", res, err)
		}
		eventually(t, func() bool {
			item, _ := s.store.OutboundItemByTrace(ctx, res.DeliveryID)
			return item != nil && item.ReadAt != ""
		})
	}
}

// An ask-many child queued in an agy peer's inbox is deferred, not
// delivered; and a full agy inbox answers 429, backpressure, never 403
// (#1433 review).
func TestAgyAskManyChildIsDeferredAndAFullInboxIs429(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	s.prompt(t, id, "hang")
	eventually(t, func() bool { rows, _ := s.store.ListDeliveries(ctx, string(id), 5, time.Time{}); return len(rows) == 0 })
	out, err := s.h.openAskMany(ctx, AskManyRequest{FromPeer: "orchestrator", ToPeers: []string{string(id)}, Text: "which port?", BypassCircle: true})
	if err != nil || len(out.Children) != 1 || out.Children[0].Delivered || !out.Children[0].Deferred {
		t.Fatalf("ask-many %+v %v, want the child deferred", out, err)
	}
	s.h.ask.delivery.WithQueueConfig(0, 1)
	s.plug.WithQueueConfig(0, 1)
	_, err = s.h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: "orchestrator", ToPeer: string(id), Text: "past the cap", BypassCircle: true})
	if !service.IsInboxFull(err) {
		t.Fatalf("notify past the cap: %v", err)
	}
	rec := httptest.NewRecorder()
	(&MessagingRoutes{}).writeNotifyError(rec, ctx, notifyRequest{}, "", err)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("full inbox answered %d %s", rec.Code, rec.Body.String())
	}
}

// An agy peer with no process here but a binding still active (a restart
// after a broken pipe that failed) is taken back by a restart by hand,
// not refused as not running (#1433 review).
func TestRestartTakesBackAnAgyWithNoProcess(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	t.Cleanup(func() { next.Close(context.Background()) })
	s.h.WithACPPeers(next) // this daemon's plug runs no process for it
	p, _ := s.reg.GetPeer(id)
	if r := s.h.restartACP(ctx, p, RestartPeerRequest{}); r.Outcome != restartOutcomeRestarted {
		t.Fatalf("restart: %+v", r.Failed)
	}
	if !next.Owns(p) {
		t.Fatal("the restart did not take the peer back")
	}
}

// A dry run of that restart checks the active binding as the real one
// does, answers planned, and neither launches nor records an attempt
// (#1433 review).
func TestADryRunRestartPreviewsAnAgyWithNoProcess(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	id := s.spawnAgy(t)
	next := service.NewACPPeers(s.reg, s.store, s.h.ask.asks, s.h.BlockingQuestions(), s.h.RecordChatTurn, "/usr/bin/true")
	t.Cleanup(func() { next.Close(context.Background()) })
	s.h.WithACPPeers(next)
	p, _ := s.reg.GetPeer(id)
	if r := s.h.restartACP(ctx, p, RestartPeerRequest{DryRun: true}); r.Outcome != restartOutcomePlanned {
		t.Fatalf("dry run: %+v %+v", r.Outcome, r.Failed)
	}
	if next.Running(p) || s.h.spawn.restarts.get(id) != nil {
		t.Fatal("a dry run launched or recorded a restart")
	}
	// A command changed since: the dry run says so, as the real one would.
	s.commands[proto.AgentAntigravity] = "other-agy"
	if r := s.h.restartACP(ctx, p, RestartPeerRequest{DryRun: true}); r.Outcome != restartOutcomeFailed || r.Failed == nil || r.Failed.Reason != "spawn_command_changed" {
		t.Fatalf("dry run under a changed command: %+v %+v", r.Outcome, r.Failed)
	}
}

// A send expecting replies from several recipients reports an agy child
// waiting in its inbox as deferred, as a one-recipient send does, never
// delivered (#1433 review).
func TestAMultiRecipientSendReportsAnAgyChildDeferred(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	a, b := s.spawnAgy(t), s.spawnAgy(t)
	for _, id := range []proto.PeerID{a, b} {
		s.prompt(t, id, "hang")
	}
	eventually(t, func() bool {
		ra, _ := s.store.ListDeliveries(ctx, string(a), 5, time.Time{})
		rb, _ := s.store.ListDeliveries(ctx, string(b), 5, time.Time{})
		return len(ra) == 0 && len(rb) == 0
	})
	pa, _ := s.reg.GetPeer(a)
	pb, _ := s.reg.GetPeer(b)
	res, err := s.h.sendMail(ctx, s.h.ask.delivery, SendRequest{FromPeer: "orchestrator", To: []any{string(pa.DisplayName), string(pb.DisplayName)}, Message: "which port?", ExpectReply: true})
	if err != nil || len(res.Recipients) != 2 {
		t.Fatalf("send: %+v %v", res, err)
	}
	for _, r := range res.Recipients {
		if r.State != "deferred" {
			t.Fatalf("recipient %+v, want deferred", r)
		}
	}
}
